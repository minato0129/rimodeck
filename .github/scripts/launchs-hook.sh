#!/bin/sh
# launchs の webhook を呼んで、公開中のアプリを新しいイメージに差し替える。
#
# 必要な環境変数:
#   LAUNCHS_URL    launchs の URL(例: https://www.launchs.org)
#   LAUNCHS_TOKEN  その deploy 専用の webhook トークン(「イメージの更新だけ」の権限)
#   TAG            新しいイメージのタグ(コミットの ID)
#   NAME           ログに出す名前(go-server / web など)
#
# 反映中(HTTP 409)のときは、少し待って、やり直す。
# トークンは画面にも GitHub のログにも出さない。

set -eu

# Secrets に値を貼り付けるとき、末尾に改行や空白が混ざることがある。
# 混ざったままだと curl が URL を正しく読めず、「Port number was not a decimal number」
# のような分かりにくい失敗になるため、先に取り除く。
# (URL・トークン・タグは、いずれも空白を含まない値)
trim_spaces() {
    printf '%s' "$1" | tr -d '[:space:]'
}

LAUNCHS_URL="$(trim_spaces "${LAUNCHS_URL-}")"
LAUNCHS_TOKEN="$(trim_spaces "${LAUNCHS_TOKEN-}")"
TAG="$(trim_spaces "${TAG-}")"

: "${LAUNCHS_URL:?LAUNCHS_URL が設定されていません(GitHub の Secrets に登録してください)}"
: "${LAUNCHS_TOKEN:?LAUNCHS_TOKEN が設定されていません(GitHub の Secrets に登録してください)}"
: "${TAG:?TAG が設定されていません}"
NAME="${NAME:-deploy}"

# URL の形も、ここで確かめる(間違いに早く気づけるようにする)
case "$LAUNCHS_URL" in
    http://* | https://*) ;;
    *)
        echo "LAUNCHS_URL が http:// または https:// で始まっていません。GitHub の Secrets を確認してください。"
        exit 1
        ;;
esac

# 末尾の / を取り除いてから、webhook のパスを足す
url="${LAUNCHS_URL%/}/hooks/deploy"
body="{\"tag\":\"${TAG}\"}"
resp="$(mktemp)"

attempt=1
max=20

while [ "$attempt" -le "$max" ]; do
    code="$(
        curl -sS -o "$resp" -w '%{http_code}' \
            -X POST "$url" \
            -H "X-Launchs-Token: ${LAUNCHS_TOKEN}" \
            -H "Content-Type: application/json" \
            --data "$body"
    )" || code="000"

    case "$code" in
        2*)
            echo "[${NAME}] 反映を受け付けました (HTTP ${code}): $(cat "$resp")"
            exit 0
            ;;
        409)
            echo "[${NAME}] ほかの反映が進行中です。15 秒待ってやり直します (${attempt}/${max})"
            sleep 15
            ;;
        401 | 403)
            echo "[${NAME}] トークンが使えません (HTTP ${code})。launchs の画面で、この deploy の webhook トークンを作り直して、GitHub の Secrets を更新してください。"
            cat "$resp"
            exit 1
            ;;
        *)
            echo "[${NAME}] 失敗しました (HTTP ${code})"
            cat "$resp"
            exit 1
            ;;
    esac
    attempt=$((attempt + 1))
done

echo "[${NAME}] ${max} 回試しましたが、反映できませんでした。launchs の画面で状態を確認してください。"
exit 1
