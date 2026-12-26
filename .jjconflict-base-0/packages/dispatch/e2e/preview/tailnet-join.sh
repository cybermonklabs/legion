# shellcheck shell=bash

PREVIEW_DISPATCH_ISSUER=https://container.googleapis.com/v1/projects/theorem-agent-infra/locations/us-west1/clusters/dispatch
PREVIEW_CENTRAL_ISSUER=https://container.googleapis.com/v1/projects/theorem-agent-infra/locations/us-central1/clusters/theorem-us-central1

tailnet_join() (
  local token=${PREVIEW_TAILNET_TOKEN:?} payload issuer client bound=${PREVIEW_TAILSCALE_UP_TIMEOUT:-120} started
  if [ ! -s "$token" ]; then
    echo "PREVIEW-TAILSCALE-JOIN step=token: no ServiceAccount token at $token"
    return 1
  fi
  payload=$(cut -d. -f2 < "$token" | tr '_-' '/+')
  while ((${#payload} % 4)); do payload+='='; done
  issuer=$(base64 -d <<< "$payload" 2> /dev/null | jq -r '.iss // empty' 2> /dev/null) || issuer=''
  case $issuer in
    "$PREVIEW_DISPATCH_ISSUER") client=${PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH:-} ;;
    "$PREVIEW_CENTRAL_ISSUER") client=${PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL:-} ;;
    *)
      echo "PREVIEW-TAILSCALE-JOIN step=issuer: the token's issuer '${issuer}' is no build worker's"
      return 1
      ;;
  esac
  if [[ ! $client =~ ^[A-Za-z0-9_-]+$ ]]; then
    echo "PREVIEW-TAILSCALE-JOIN step=client-id: no client id for the issuer $issuer"
    return 1
  fi
  started=$SECONDS
  if ! tailscale --socket="${TAILSCALE_SOCKET:?}" up --timeout="${bound}s" \
    --client-id="$client?ephemeral=true&preauthorized=true" --id-token="file:$token" \
    --advertise-tags=tag:dispatch-preview --hostname="${PREVIEW_HOSTNAME:?}" --accept-dns=false \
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
