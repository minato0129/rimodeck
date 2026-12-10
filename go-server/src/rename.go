package main

import (
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"rimodeck/controllers"
	"rimodeck/repositories"

	"github.com/labstack/echo/v4"
)

// ファイル名の長さの上限(DB の列が varchar(255) のため)
const maxPdfNameLength = 200

// normalizePdfName は、入力された新しい名前を、保存に使えるファイル名(末尾 .pdf)に整える。
// 「.pdf」は付けても付けなくてもよい。フォルダの区切りなど、使えない文字があればエラーにする。
func normalizePdfName(input string) (string, error) {
	name := strings.TrimSpace(input)
	if len(name) >= 4 && strings.EqualFold(name[len(name)-4:], ".pdf") {
		name = strings.TrimSpace(name[:len(name)-4])
	}
	if name == "" {
		return "", errors.New("ファイル名を入力してください。")
	}
	if name == "." || name == ".." {
		return "", errors.New("このファイル名は使えません。")
	}
	// # と % は、画面が PDF を読み込む URL の中で特別な意味を持ち、ファイルを開けなくなるため使わせない
	if strings.ContainsAny(name, `/\:*?"<>|#%`) {
		return "", errors.New(`ファイル名に次の文字は使えません: / \ : * ? " < > | # %`)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", errors.New("ファイル名に使えない文字が含まれています。")
		}
	}
	if utf8.RuneCountInString(name) > maxPdfNameLength {
		return "", errors.New("ファイル名が長すぎます。")
	}
	return name + ".pdf", nil
}

// renameRequest は POST /rename-pdf のリクエスト
type renameRequest struct {
	PdfPath string `json:"pdf_path"` // 例: /assets/my_presentation.pdf
	NewName string `json:"new_name"` // 例: 新しい名前 (.pdf は省略可)
}

// POST /rename-pdf (ログイン必須): PDF の名前を変える。質問・動画・ノート・共有中の状態も付け替える。
func renamePdfHandler(c echo.Context) error {
	user, err := controllers.Authenticate(c)
	if err != nil {
		return c.String(http.StatusUnauthorized, "Unauthorized")
	}
	folder := user.Slidepass

	req := new(renameRequest)
	if err := c.Bind(req); err != nil || req.PdfPath == "" {
		return c.String(http.StatusBadRequest, "無効なリクエストです。")
	}

	oldName, oldFull, ok := sharePdfFile(folder, req.PdfPath)
	if !ok {
		return c.String(http.StatusNotFound, "名前を変えるファイルが見つかりません。")
	}
	newName, err := normalizePdfName(req.NewName)
	if err != nil {
		return c.String(http.StatusBadRequest, err.Error())
	}
	if newName == oldName {
		return c.JSON(http.StatusOK, map[string]string{"pdf_path": "/assets/" + newName})
	}
	newFull := filepath.Join("assets", "Slidepass", folder, newName)

	// 同じ名前のファイルがあれば上書きしない(大文字・小文字だけの変更は、同じファイルなので許す)
	if !strings.EqualFold(newName, oldName) {
		if _, err := os.Stat(newFull); err == nil {
			return c.String(http.StatusConflict, "同じ名前のファイルがすでにあります。")
		}
	}

	if err := os.Rename(oldFull, newFull); err != nil {
		log.Printf("Failed to rename %s to %s: %v", oldFull, newFull, err)
		return c.String(http.StatusInternalServerError, "名前の変更に失敗しました。")
	}

	// 紐付いたデータを付け替える。失敗したらファイル名も元に戻す。
	if err := repositories.RenamePdfRefs(user.UserID, oldName, newName); err != nil {
		log.Printf("Failed to rename refs %s -> %s: %v", oldName, newName, err)
		if rbErr := os.Rename(newFull, oldFull); rbErr != nil {
			log.Printf("Failed to roll back rename %s -> %s: %v", newFull, oldFull, rbErr)
		}
		return c.String(http.StatusInternalServerError, "名前の変更に失敗しました。")
	}

	// 共有中なら、聞き手が新しい名前のファイルを受け取れるようにする
	shareMu.Lock()
	if s, ok := sharesByFolder[folder]; ok && s.PdfName == oldName {
		s.PdfName = newName
	}
	shareMu.Unlock()

	log.Printf("Renamed %s to %s in %s", oldName, newName, folder)
	return c.JSON(http.StatusOK, map[string]string{"pdf_path": "/assets/" + newName})
}
