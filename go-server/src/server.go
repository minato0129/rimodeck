package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	// NOTE: utils.Genid() は、一意のIDを生成する関数として仮定します。
	"rimodeck/utils"
	"rimodeck/controllers"
	"rimodeck/repositories"

	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

var (
	upgrader = websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return true
		},
	}
	db *gorm.DB
	mu sync.RWMutex
)

// アクティブなWebSocket接続をViewer ID (文字列) にマップします
// 1つのViewer IDに対して複数の接続（メイン画面と発表者モード画面など）を許可します
var wsMap = make(map[string]map[*websocket.Conn]bool)

// 各Viewer IDに対応するRemoteの接続リストを管理します
var remoteMap = make(map[string]map[*websocket.Conn]bool)

// クライアント(Remote)から受信するJSONメッセージの構造
type Message struct {
	Type string `json:"type"` // "user_message" または "viewer_update"
	Id   string `json:"id"`   // ターゲットのViewer ID (RemoteからViewerへ送る場合)
	Data string `json:"data"` // コマンド ('next', 'prev', 'fullscreen') または JSONデータ
}

// クライアント(Viewer/Remote)へ送信するJSONメッセージの構造
type ReturnMessage struct {
	Type   string `json:"type"`   // "remote_control", "viewer_status", または "error"
	Status int    `json:"status"` // HTTPステータスコードを模倣 (200, 404など)
	Data   string `json:"data"`   // コマンド ('next', 'prev', 'fullscreen') または JSONデータ
}

// WebSocketハンドラ
func hello(c echo.Context) error {
	ws, err := upgrader.Upgrade(c.Response(), c.Request(), nil)
	if err != nil {
		return err
	}

	// 一定間隔で ping を送り、pong が来ない(閉じる合図の届かなかった)接続は切る
	stopKeepAlive := keepAlive(ws)
	defer stopKeepAlive()

	// クエリパラメータからViewer IDを取得、なければ新規生成
	uid := c.QueryParam("id")
	isNew := false
	if uid == "" {
		uid, err = utils.Genid()
		if err != nil {
			c.Logger().Error("Failed to generate ID: ", err)
			ws.Close()
			return err
		}
		isNew = true
	}
	
	// マップに接続を格納 (Viewer IDがキー)
	mu.Lock()
	if _, ok := wsMap[uid]; !ok {
		wsMap[uid] = make(map[*websocket.Conn]bool)
	}
	wsMap[uid][ws] = true
	mu.Unlock()
	// ログイン中の PC なら、この ID の持ち主を記録する(スマホの配置の保存先を引くため)
	recordViewerOwner(c, uid)
	log.Printf("New connection established for UID: %s. Total viewers for this UID: %d\n", uid, len(wsMap[uid]))


	if isNew {
		// 接続時に一意のID (Viewer ID) をクライアントに送信 (Viewer側がRemote URLを生成するために使用)
		err = ws.WriteMessage(websocket.TextMessage, []byte(uid))
		if err != nil {
			c.Logger().Error("Failed to send UID: ", err)
		}
	}

	defer func() {
		// defer関数で接続が終了したらマップから削除し、WebSocketを閉じる
		mu.Lock()
		if viewers, ok := wsMap[uid]; ok {
			delete(viewers, ws)
			if len(viewers) == 0 {
				delete(wsMap, uid)
				delete(viewerOwners, uid)
				// 全てのViewerが切断された場合のみ、remoteMapも掃除することを検討しても良いが、
				// Remoteが先に接続している可能性もあるので、ここではuidキーごと削除するのは慎重にする
				// とりあえず、Viewerが0ならUID自体を消す
				delete(remoteMap, uid)
			}
		}
		
		// 他のViewerのremoteリストに含まれている可能性もあるので掃除
		for _, remotes := range remoteMap {
			delete(remotes, ws)
		}
		mu.Unlock()
		ws.Close()
		log.Printf("A connection for UID %s disconnected.\n", uid)
	}()

	for {
		// Read
		_, msg, err := ws.ReadMessage()
		if err != nil {
			// 接続切断などのエラーは無視してループを抜ける
			break 
		}

		var receivedMsg Message

		// JSON形式のメッセージをパース
		if err := json.Unmarshal(msg, &receivedMsg); err != nil {
			// JSONパースエラーの場合、メッセージをスキップしループを続行
			c.Logger().Warn("JSON Unmarshal failed, ignoring non-JSON or malformed message: ", string(msg))
			continue 
		}

		log.Println("Received Message -> Type:", receivedMsg.Type, "Id:", receivedMsg.Id, "Data:", receivedMsg.Data)

		// Remoteからの操作メッセージ ("user_message") を処理
		if receivedMsg.Type == "user_message" && receivedMsg.Id != "" {
			// この接続をこのViewer IDのRemoteとして登録
			mu.Lock()
			if _, ok := remoteMap[receivedMsg.Id]; !ok {
				remoteMap[receivedMsg.Id] = make(map[*websocket.Conn]bool)
			}
			remoteMap[receivedMsg.Id][ws] = true

			if viewers, ok := wsMap[receivedMsg.Id]; ok && len(viewers) > 0 {
				// ターゲットの全てのViewerにメッセージを転送 (Remote Control Commandとして)
				responseMessage := ReturnMessage{
					Type:   "remote_control", 
					Status: 200,
					Data:   receivedMsg.Data, 
				}

				responseJSON, err := json.Marshal(responseMessage)
				if err != nil {
					c.Logger().Error("JSON Marshal failed for response: ", err)
					mu.Unlock()
					continue
				} 
				
				for viewerWs := range viewers {
					err = viewerWs.WriteMessage(websocket.TextMessage, []byte(responseJSON))
					if err != nil {
						c.Logger().Error("Write to Viewer failed: ", err)
						delete(viewers, viewerWs)
					}
				}
				mu.Unlock()
			} else {
				mu.Unlock()
				// ターゲットのViewerが見つからない場合、Remoteへエラーを返す
				responseMessage := ReturnMessage{
					Type:   "error",
					Status: 404,
					Data: "接続先が見つかりません。\n QRコードを生成し読み取ってください。",
				}
				responseJSON, err := json.Marshal(responseMessage)
				if err != nil {
					c.Logger().Error("JSON Marshal failed for error response: ", err)
					continue
				}
				if err := ws.WriteMessage(websocket.TextMessage, []byte(responseJSON)); err != nil {
					c.Logger().Error("Write error response to Remote failed: ", err)
				}
			}
		} else if receivedMsg.Type == "viewer_update" {
			// 共有中なら、聞き手にもページを知らせる
			var viewerState struct {
				PageIndex int `json:"page_index"`
			}
			if json.Unmarshal([]byte(receivedMsg.Data), &viewerState) == nil {
				updateSharePage(uid, viewerState.PageIndex)
			}
			// Viewer自身の状態更新を、登録されているすべてのRemoteにブロードキャスト
			mu.RLock()
			if remotes, ok := remoteMap[uid]; ok {
				responseMessage := ReturnMessage{
					Type:   "viewer_status",
					Status: 200,
					Data:   receivedMsg.Data,
				}
				responseJSON, _ := json.Marshal(responseMessage)
				for remoteWs := range remotes {
					err := remoteWs.WriteMessage(websocket.TextMessage, responseJSON)
					if err != nil {
						c.Logger().Error("Failed to broadcast to remote: ", err)
						// delete(remotes, remoteWs) // RLock中なので削除できない。後ほど検討。
					}
				}
			}
			mu.RUnlock()
		}
	}
	return nil
}

// ユーザーのSlidepass（UUIDフォルダ名）を取得するヘルパー
func getUserSlidepass(c echo.Context) (string, error) {
	// ログイン中のユーザーを確かめる(Cookie の token を検証)
	user, err := controllers.Authenticate(c)
	if err != nil {
		return "", err
	}
	if user.Slidepass == "" {
		return "", fmt.Errorf("slidepass not set for user")
	}
	return user.Slidepass, nil
}

// アップロード処理を行うハンドラ
func handleUpload(c echo.Context) error {
	user, err := controllers.Authenticate(c)
	if err != nil {
		return c.String(http.StatusUnauthorized, "Unauthorized")
	}
	slideFolder := user.Slidepass
	if slideFolder == "" {
		return c.String(http.StatusUnauthorized, "Unauthorized")
	}

    // 1. ファイルを受け取る
    file, err := c.FormFile("pdf_file") // start.htmlで定義するフィールド名
    if err != nil {
        return c.String(http.StatusBadRequest, fmt.Sprintf("ファイル取得エラー: %v", err))
    }

    // 2. 拡張子のチェック (簡易的なセキュリティ)
    if filepath.Ext(file.Filename) != ".pdf" && filepath.Ext(file.Filename) != ".PDF" {
        return c.String(http.StatusBadRequest, "PDFファイルのみアップロード可能です。")
    }
    
    // 3. ファイルサイズの制限 (例: 50MB)
    // Echoのデフォルトは32MBですが、ここで明示的に制限することも可能です
    const maxFileSize = 50 * 1024 * 1024 // 50MB
    if file.Size > maxFileSize {
        return c.String(http.StatusRequestEntityTooLarge, "ファイルサイズが50MBを超えています。")
    }

    // 4. ファイルを開く
    src, err := file.Open()
    if err != nil {
        return c.String(http.StatusInternalServerError, fmt.Sprintf("ファイルオープンエラー: %v", err))
    }
    defer src.Close()

    // 5. 保存先のパスを決定し、ファイルを保存する
    // 保存先のフォルダがassets/Slidepass/{UUID}であることを確認
    dstPath := filepath.Join("assets", "Slidepass", slideFolder, file.Filename)

    // 同じ名前のファイルがあるときは、上書きしてよいと言われた(overwrite=true)ときだけ上書きする
    _, statErr := os.Stat(dstPath)
    exists := statErr == nil
    if exists && c.FormValue("overwrite") != "true" {
        return c.String(http.StatusConflict, "同じ名前のファイルがすでにあります。")
    }

    dst, err := os.Create(dstPath)
    if err != nil {
        return c.String(http.StatusInternalServerError, fmt.Sprintf("ファイル作成エラー: %v", err))
    }
    defer dst.Close()

    // 6. データをコピー
    if _, err = io.Copy(dst, src); err != nil {
        return c.String(http.StatusInternalServerError, fmt.Sprintf("データコピーエラー: %v", err))
    }

    // 上書きしたときは中身が別のファイルなので、前のファイルに付いた質問・動画・メモを消す
    if exists {
        deletePdfRefs(user.UserID, slideFolder, file.Filename)
    }

    // 成功レスポンス
    log.Printf("Successfully uploaded file: %s to %s", file.Filename, slideFolder)
    return c.String(http.StatusOK, "アップロードが完了しました。")
}


// PDFファイルをスキャンしてリストを返す関数
func getPdfList(c echo.Context) error {
	slideFolder, err := getUserSlidepass(c)
	if err != nil {
		return c.String(http.StatusUnauthorized, "Unauthorized")
	}

	dir := filepath.Join("assets", "Slidepass", slideFolder)
	files, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("Error reading Slidepass directory: %v", err)
		return c.String(http.StatusInternalServerError, "Failed to read PDF directory")
	}

	// PDF がなくても、JSON は null ではなく [] になるよう、空のスライスで初期化する
	pdfFiles := []string{}
	for _, file := range files {
		if !file.IsDir() && filepath.Ext(file.Name()) == ".pdf" {
			// パスをクライアント向けに /assets/filename.pdf の形式で返す
			// フロントエンド側で /assets/ 以下のルーティングが動くように調整
			pdfFiles = append(pdfFiles, "/assets/" + file.Name())
		}
	}

	// JSON形式でクライアントに返す
	return c.JSON(http.StatusOK, pdfFiles)
}

// PDFファイルを削除するハンドラ
func deletePdfHandler(c echo.Context) error {
	user, err := controllers.Authenticate(c)
	if err != nil {
		return c.String(http.StatusUnauthorized, "Unauthorized")
	}
	slideFolder := user.Slidepass

    // クライアントから送信されるJSONの構造
    type DeleteRequest struct {
        PdfPath string `json:"pdf_path"` // 例: /assets/my_presentation.pdf
    }

    reqData := new(DeleteRequest)
    // 1. JSONボディをパース
    if err := c.Bind(reqData); err != nil {
        return c.JSON(http.StatusBadRequest, map[string]string{"error": "無効なリクエストフォーマットです。"})
    }

    pdfPath := reqData.PdfPath

    if pdfPath == "" {
        return c.JSON(http.StatusBadRequest, map[string]string{"error": "PDFパスが指定されていません。"})
    }

    // 2. セキュリティ対策: パスからファイル名のみを抽出し、ユーザー専用フォルダ内のパスを構築する
    fileName := filepath.Base(pdfPath)
    fullPath := filepath.Join("assets", "Slidepass", slideFolder, fileName)
    
    // 3. ファイルの存在確認
    if _, err := os.Stat(fullPath); os.IsNotExist(err) {
        log.Printf("Deletion attempt failed: File not found at %s", fullPath)
        return c.JSON(http.StatusNotFound, map[string]string{"error": "削除対象のファイルが見つかりません。"})
    }

    // 4. ファイルを削除
    if err := os.Remove(fullPath); err != nil {
        log.Printf("Failed to delete file %s: %v", fullPath, err)
        return c.JSON(http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("ファイルの削除に失敗しました: %v", err)})
    }

    // この PDF に付いた質問・動画・メモも消す(失敗しても、ファイルは削除済みなので続行)
    deletePdfRefs(user.UserID, slideFolder, fileName)

    log.Printf("Successfully deleted file: %s", fullPath)
    return c.JSON(http.StatusOK, map[string]string{"message": "ファイルは正常に削除されました。"})
}

// deletePdfRefs は、PDF に付いた質問・動画・メモを消す。
// PDF を削除したときと、同じ名前で上書きしたとき(中身が別のファイルになる)に使う。
// 失敗してもログに残すだけにする(ファイルの削除・上書きはすでに終わっているため)。
func deletePdfRefs(userID, folder, pdfName string) {
	if err := repositories.DeleteQuestionsByPdf(userID, pdfName); err != nil {
		log.Printf("Failed to delete questions for %s: %v", pdfName, err)
	}
	deleteVideosOfPdf(userID, folder, pdfName)
	if err := repositories.DeleteNotesByPdf(userID, pdfName); err != nil {
		log.Printf("Failed to delete notes for %s: %v", pdfName, err)
	}
}

// setNoCache は、ブラウザに「使う前に毎回サーバーに確かめる」よう指示する。
// 同じ名前で上書きした PDF を、ブラウザが古いまま表示しないようにするため。
// 中身が変わっていなければ 304 (本文なし) が返るので、通信量はほとんど増えない。
func setNoCache(c echo.Context) {
	c.Response().Header().Set("Cache-Control", "no-cache")
}

func Dbconn() {
	// データベースを開く
	dbconn, err := gorm.Open(postgres.Open(os.Getenv("DB_URL")), &gorm.Config{})
	if err != nil {
		log.Fatal("failed to connect database")
	}

	// グローバル変数に格納
	db = dbconn
}

// メインウェブサーバー設定
func web_main() {
	// assets/Slidepassディレクトリを作成
	if err := os.MkdirAll(filepath.Join("assets", "Slidepass"), 0755); err != nil {
		log.Fatalf("Failed to create Slidepass directory: %v", err)
	}

	e := echo.New()
	e.Use(middleware.Logger())
	e.Use(middleware.Recover())

	// Init()

	// 画面(HTML/CSS/JS)は React 版(react-app)が配信する。ここでは API・WebSocket・PDF だけを提供する。

	// PDFファイルを /assets パスで提供 (PDFのみに制限)
	
	// PDFファイルを /assets パスで提供 (PDFのみに制限、ユーザー専用フォルダから提供)
	e.GET("/assets/*", func(c echo.Context) error {
		slideFolder, err := getUserSlidepass(c)
		if err != nil {
			return c.String(http.StatusUnauthorized, "Unauthorized")
		}

		// c.Param("*") は、URL に ( ) などが含まれると %エンコードされたままになり
		// ファイルが見つからず 404 になるため、デコード済みの URL.Path から取り出す
		fullPath, status, msg := resolveAssetPath(c.Request().URL.Path, slideFolder)
		if status != http.StatusOK {
			return c.String(status, msg)
		}
		// ユーザー専用フォルダ内のファイルを取得
		setNoCache(c)
		return c.File(fullPath)
	})
	
	//PDF一覧を取得するための新しいエンドポイント
    e.GET("/pdfs", getPdfList)

	//PDFアップロードのエンドポイント
    e.POST("/upload", handleUpload)

	//PDF削除のエンドポイントを追加
    e.POST("/delete-pdf", deletePdfHandler)

	//PDFの名前を変えるエンドポイント
	e.POST("/rename-pdf", renamePdfHandler)

	// ページに紐付ける動画 (アップロード・一覧・削除・配信)
	e.POST("/video", uploadVideoHandler)
	e.GET("/videos", listVideosHandler)
	e.POST("/video/delete", deleteVideoHandler)
	e.GET("/video/:id", serveVideoHandler)

	// 認証エンドポイント
	e.POST("/signup", controllers.SignUp)
	e.POST("/login", controllers.Login)
	e.POST("/logout", controllers.Logout)

	// ノート管理のエンドポイントを登録
    e.Match([]string{http.MethodGet, http.MethodPost}, "/note", controllers.HandleNote)

	e.GET("/ws", hello)

	// 聞き手への共有 (共有の開始・停止はログイン必須、聞き手の閲覧はログイン不要)
	e.GET("/share", currentShareHandler)
	e.POST("/share", startShareHandler)
	e.POST("/share/stop", stopShareHandler)
	e.GET("/shared/:token/pdf", sharedPdfHandler)
	e.GET("/shared/:token/videos", sharedVideosHandler)
	e.GET("/shared/:token/video/:id", sharedVideoHandler)
	e.GET("/ws/watch", watchWsHandler)

	// 聞き手からの質問 (送信はログイン不要・共有トークンが鍵、閲覧と管理はログイン必須)
	e.POST("/shared/:token/question", sharedQuestionHandler)
	e.GET("/remote-layout", getRemoteLayoutHandler)
	e.PUT("/remote-layout", saveRemoteLayoutHandler)
	e.DELETE("/remote-layout", resetRemoteLayoutHandler)
	e.GET("/questions", listQuestionsHandler)
	e.POST("/question/answered", answerQuestionHandler)
	e.POST("/question/delete", deleteQuestionHandler)
	e.Logger.Fatal(e.Start("0.0.0.0:1434"))
}

// resolveAssetPath は /assets/ 以下のリクエストパス (デコード済み) を、
// ユーザー専用フォルダ内の実ファイルパスに変換します。
// 失敗した場合は HTTP ステータスとメッセージを返します。
func resolveAssetPath(urlPath, slideFolder string) (string, int, string) {
	name := strings.TrimPrefix(urlPath, "/assets/")
	if !strings.HasSuffix(strings.ToLower(name), ".pdf") {
		return "", http.StatusForbidden, "Only PDF files are accessible"
	}
	// パストラバーサル対策: ユーザー専用フォルダの外に出るパスは拒否
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		if part == ".." {
			return "", http.StatusForbidden, "Invalid path"
		}
	}
	return filepath.Join("assets", "Slidepass", slideFolder, name), http.StatusOK, ""
}
