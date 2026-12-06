package main

import (
	"time"

	"github.com/gorilla/websocket"
)

const (
	// 通信が無い間も、この間隔で ping を送る。途中の中継(nginx やトンネルなど)が
	// 「しばらく何も流れない接続」を切るのを防ぐ
	wsPingInterval = 30 * time.Second
	// これだけ待っても pong(ping への自動の返事)が無ければ、相手は居ないものとして切る。
	// スマホが寝た・電波が切れたなど、閉じる合図が届かなかった接続を片付けるため
	wsPongWait = 75 * time.Second
	// ping の送信にかけてよい時間
	wsPingWriteWait = 10 * time.Second
)

// ws に ping を定期的に送り、pong が来なければ読み取りを失敗させる(ReadMessage がエラーを返す)。
// 戻り値の stop は、接続の後始末のときに呼ぶ(ping の送信を止める)。
// ping は WriteControl で送るので、他の書き込みと同時に呼んでも安全。
func keepAlive(ws *websocket.Conn) (stop func()) {
	_ = ws.SetReadDeadline(time.Now().Add(wsPongWait))
	ws.SetPongHandler(func(string) error {
		return ws.SetReadDeadline(time.Now().Add(wsPongWait))
	})

	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(wsPingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsPingWriteWait)); err != nil {
					return
				}
			}
		}
	}()
	return func() { close(done) }
}
