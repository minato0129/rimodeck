import { useCallback, useEffect, useRef, useState } from 'react'
import { onWake, retryDelay } from './reconnect'
import { wsUrl } from './ws'

// Remote(スマホ)から Viewer(PC)へ送る操作
// (全画面・発表者モードの開始は PC 側で行う)
export type RemoteCommand = 'next' | 'prev' | 'first' | 'last' | 'blank'

// サーバーからのメッセージ(Go の ReturnMessage)
type ServerMessage = { type: string; status?: number; data?: string }

export type ConnectionState = 'missing-id' | 'connecting' | 'connected' | 'reconnecting' | 'closed' | 'error'

// Remote 画面の WebSocket 接続。viewerId は URL の ?id=...(PC 側の QR コードに入っている)。
// 現行版と同じく /ws にはパラメータなしで接続し、ID は操作メッセージの中で指定する。
export function useRemote(viewerId: string | null, onServerError: (text: string) => void) {
  const wsRef = useRef<WebSocket | null>(null)
  const [connState, setConnState] = useState<ConnectionState>('connecting')

  // 最新のコールバックを ref に持つ(接続をつなぎ直さずに差し替えられるようにする)
  const errorHandler = useRef(onServerError)
  useEffect(() => {
    errorHandler.current = onServerError
  }, [onServerError])

  useEffect(() => {
    if (!viewerId) return
    let everConnected = false
    let attempt = 0
    let timer = 0
    let stopped = false

    // 切れたら、自動でつなぎ直す。スマホは、画面が消えると接続が止まる
    function connect() {
      const ws = new WebSocket(wsUrl('/ws'))
      wsRef.current = ws

      ws.onopen = () => {
        everConnected = true
        attempt = 0
        setConnState('connected')
      }
      ws.onmessage = (evt) => {
        // 接続直後にサーバーが ID を生の文字列で送ってくる。JSON でないものは無視する。
        let message: ServerMessage
        try {
          message = JSON.parse(evt.data)
        } catch {
          return
        }
        if (message.type === 'error' && message.data) errorHandler.current(message.data)
      }
      ws.onerror = () => setConnState('error')
      // 繋がる前のエラーは、続く close で上書きせずエラー表示のままにする(つなぎ直しは続ける)
      ws.onclose = () => {
        if (stopped || wsRef.current !== ws) return
        setConnState((s) => (s === 'error' && !everConnected ? 'error' : 'reconnecting'))
        timer = window.setTimeout(connect, retryDelay(attempt++))
      }
    }

    // 古い接続を捨てて、すぐつなぎ直す
    function reconnectNow() {
      window.clearTimeout(timer)
      const old = wsRef.current
      if (old) {
        old.onopen = old.onmessage = old.onerror = old.onclose = null
        old.close()
      }
      attempt = 0
      setConnState('reconnecting')
      connect()
    }

    connect()

    // 画面が戻ったとき: 切れていればすぐ、つながって見えても数秒以上隠れていたなら、つなぎ直す
    // (寝ている間に止まった接続は、つながったままのように見えることがあるため)
    const stopWake = onWake((hiddenMs) => {
      const ws = wsRef.current
      const open = ws !== null && ws.readyState === WebSocket.OPEN
      if (stopped || (ws && ws.readyState === WebSocket.CONNECTING)) return
      if (!open || hiddenMs >= 5000) reconnectNow()
    })

    return () => {
      stopped = true
      window.clearTimeout(timer)
      stopWake()
      const ws = wsRef.current
      if (ws) {
        ws.onopen = ws.onmessage = ws.onerror = ws.onclose = null
        ws.close()
      }
      wsRef.current = null
    }
  }, [viewerId])

  // 送信できたら true
  const send = useCallback(
    (command: RemoteCommand): boolean => {
      const ws = wsRef.current
      if (!ws || ws.readyState !== WebSocket.OPEN || !viewerId) return false
      // Go の Message 型に合わせる
      ws.send(JSON.stringify({ type: 'user_message', id: viewerId, data: command }))
      return true
    },
    [viewerId],
  )

  return { state: viewerId ? connState : ('missing-id' as const), send }
}
