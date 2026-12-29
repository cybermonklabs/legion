# shellcheck shell=bash

preview_tailscale_clients() {
  jq -cse '
    select(length == 1) | .[0] |
    select(type == "object" and length > 0 and all(to_entries[];
      (.key | length > 0) and (.value | type == "string" and test("\\A[A-Za-z0-9_-]+\\z"))))
  ' <<< "${PREVIEW_TAILSCALE_CLIENT_IDS:-}"
}

tailnet_join() (
  local tag=${PREVIEW_TAILSCALE_TAG:?set PREVIEW_TAILSCALE_TAG to the tag allowed by the Tailscale workload identity}
  local token=${PREVIEW_TAILNET_TOKEN:?} payload issuer clients client bound=${PREVIEW_TAILSCALE_UP_TIMEOUT:-120} started
  if [ ! -s "$token" ]; then
    echo "PREVIEW-TAILSCALE-JOIN step=token: no ServiceAccount token at $token"
    return 1
  fi
  payload=$(cut -d. -f2 < "$token" | tr '_-' '/+')
  while ((${#payload} % 4)); do payload+='='; done
  if ! issuer=$(base64 -d <<< "$payload" 2> /dev/null |
    jq -cse 'select(length == 1) | .[0].iss | strings | select(length > 0)' 2> /dev/null); then
    echo "PREVIEW-TAILSCALE-JOIN step=issuer: the token has no issuer"
    return 1
  fi
  if ! clients=$(preview_tailscale_clients 2> /dev/null); then
    echo "PREVIEW-TAILSCALE-JOIN step=client-id: set PREVIEW_TAILSCALE_CLIENT_IDS to a JSON map of issuers to client IDs"
    return 1
  fi
  client=$(jq -r --argjson issuer "$issuer" '.[$issuer] // empty' <<< "$clients")
  if [ -z "$client" ]; then
    echo "PREVIEW-TAILSCALE-JOIN step=issuer: the token's issuer $issuer is not configured"
    return 1
  fi
  started=$SECONDS
  if ! tailscale --socket="${TAILSCALE_SOCKET:?}" up --timeout="${bound}s" \
    --client-id="$client?ephemeral=true&preauthorized=true" --id-token="file:$token" \
    --advertise-tags="$tag" --hostname="${PREVIEW_HOSTNAME:?}" --accept-dns=false \
    --accept-routes=false > "${LOGS:?}/tailscale-up.log" 2>&1; then
    if ((SECONDS - started >= bound)); then
      echo "PREVIEW-TAILSCALE-JOIN step=tailscale-up-timeout: tailscale up did not bring the node up within ${bound} s; its log:"
    else
      echo "PREVIEW-TAILSCALE-JOIN step=tailscale-up: tailscale up refused the workload identity token; its log:"
    fi
    cat "$LOGS/tailscale-up.log"
    return 1
  fi
)
