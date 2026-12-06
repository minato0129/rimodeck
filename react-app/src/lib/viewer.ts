import { useCallback, useEffect, useRef, useState } from 'react'
import type { Question } from './questions'
import { onWake, retryDelay } from './reconnect'
import { wsUrl } from './ws'

// Viewer が Remote(スマホ)などに知らせる現在の状態(Go 側はこの JSON を文字列のまま中継する)
export type ViewerStatus = { page_index: number; pdf_path: string }

// QR コードのポップアップに出す接続の状態
export type SocketStatus = 'issuing' | 'issued' | 'reconnecting' | 'closed' | 'error'

type Api = { sendStatus: (status: ViewerStatus) => void }

type Handlers = {
  // Remote からの操作('next' / 'prev' / 'ping' など)
  onRemoteCommand: (command: string, api: Api) => void
  // 同じ ID の別の Viewer(発表者モードの別ウィンドウなど)からの状態
  onPeerStatus: (status: Partial<ViewerStatus>) => void
  // 聞き手への共有で、いま見ている人数
  onAudienceCount?: (count: number) => void
  // 聞き手から質問が届いた
  onQuestion?: (question: Question) => void
}

type ServerMessage = { type: string; status?: number; data?: string }

// Viewer の WebSocket 接続。
// - existingId なし: 接続すると、サーバーが新しい ID を「生の文字列」で最初に送ってくる
// - existingId あり: /ws?id=... で既存の ID に参加する(別ウィンドウ用)
// enabled=false(発表者モードのウィンドウ)のときは接続しない
export function useViewerSocket(existingId: string | null, handlers: Handlers, enabled = true) {
  const wsRef = useRef<WebSocket | null>(null)
  const handlersRef = useRef(handlers)
  useEffect(() => {
    handlersRef.current = handlers
  })

  const [viewerId, setViewerId] = useState<string | null>(existingId)
  const [status, setStatus] = useState<SocketStatus>('issuing')

  const sendStatus = useCallback((s: ViewerStatus) => {
    const ws = wsRef.current
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify({ type: 'viewer_update', data: JSON.stringify(s) }))
    }
  }, [])

  useEffect(() => {
    if (!enabled) return
    let id = existingId
    let everOpened = false
    let attempt = 0
    let timer = 0
    let stopped = false

    // 切れても、同じ ID(?id=)でつなぎ直す。サーバーは ID を覚えていなくても、同じ ID で受け付ける
    function connect() {
      const ws = new WebSocket(wsUrl(id ? `/ws?id=${encodeURIComponent(id)}` : '/ws'))
      wsRef.current = ws

      ws.onopen = () => {
        everOpened = true
        attempt = 0
        if (id) setStatus('issued')
      }

      ws.onmessage = (evt) => {
        const text = String(evt.data)

        // 1. 接続直後にサーバーが送る Viewer ID
        if (id === null && !text.startsWith('{"type":')) {
          id = text
          setViewerId(text)
          setStatus('issued')
          return
        }

        // 2. JSON のメッセージ
        let message: ServerMessage
        try {
          message = JSON.parse(text)
        } catch (e) {
          console.error('Received unexpected message or error:', e, text)
          return
        }

        if (message.type === 'remote_control' && message.status === 200) {
          handlersRef.current.onRemoteCommand(message.data ?? '', { sendStatus })
        } else if (message.type === 'viewer_status' && message.status === 200) {
          try {
            handlersRef.current.onPeerStatus(JSON.parse(message.data ?? '{}'))
          } catch (e) {
            console.error('Failed to parse viewer_status data:', e)
          }
        } else if (message.type === 'audience_count' && message.status === 200) {
          handlersRef.current.onAudienceCount?.(Number(message.data) || 0)
        } else if (message.type === 'question_new' && message.status === 200) {
          try {
            handlersRef.current.onQuestion?.(JSON.parse(message.data ?? '{}'))
          } catch (e) {
            console.error('Failed to parse question_new data:', e)
          }
        } else if (message.type === 'error') {
          console.error('WebSocket Error:', message.data)
        }
      }

      // 繋がる前のエラーは、続く close で上書きせずエラー表示のままにする(つなぎ直しは続ける)
      ws.onerror = () => setStatus('error')
      ws.onclose = () => {
        if (stopped || wsRef.current !== ws) return
        setStatus((s) => (s === 'error' && !everOpened ? 'error' : 'reconnecting'))
        timer = window.setTimeout(connect, retryDelay(attempt++))
      }
    }
    connect()

    // 画面が戻ったとき、接続が切れたままなら、待たずにすぐつなぎ直す
    const stopWake = onWake(() => {
      const ws = wsRef.current
      if (stopped || (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING))) return
      window.clearTimeout(timer)
      attempt = 0
      connect()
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
  }, [existingId, sendStatus, enabled])

  return { viewerId, status, sendStatus }
}
