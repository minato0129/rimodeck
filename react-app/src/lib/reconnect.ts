// WebSocket の再接続で共通に使う部品

// 切れたあと、つなぎ直すまでの待ち時間(ミリ秒)。1 秒から始めて倍々に増やし、10 秒で頭打ち
export function retryDelay(attempt: number): number {
  return Math.min(1000 * 2 ** attempt, 10_000)
}

// 画面が前面に戻った・ネットワークが戻った・ページが復元されたときに callback を呼ぶ。
// スマホは、画面を消したり別のアプリを開いたりすると接続を止めるので、戻ったときにすぐつなぎ直すために使う。
// callback には、画面が隠れていた時間(ミリ秒)を渡す(隠れていなければ 0)。戻り値は、登録を外す関数。
export function onWake(callback: (hiddenMs: number) => void): () => void {
  let hiddenAt: number | null = null
  const wake = () => {
    const hiddenMs = hiddenAt === null ? 0 : Date.now() - hiddenAt
    hiddenAt = null
    callback(hiddenMs)
  }
  const onVisibility = () => {
    if (document.visibilityState === 'hidden') hiddenAt = Date.now()
    else wake()
  }
  document.addEventListener('visibilitychange', onVisibility)
  window.addEventListener('online', wake)
  window.addEventListener('pageshow', wake)
  return () => {
    document.removeEventListener('visibilitychange', onVisibility)
    window.removeEventListener('online', wake)
    window.removeEventListener('pageshow', wake)
  }
}
