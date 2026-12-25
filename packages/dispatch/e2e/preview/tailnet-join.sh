# shellcheck shell=bash

tailnet_join() (
  local token=${PREVIEW_TAILNET_TOKEN:?} payload worker client bound=${PREVIEW_TAILSCALE_UP_TIMEOUT:-120} started
  : "${PREVIEW_DISPATCH_ISSUER:?}" "${PREVIEW_CENTRAL_ISSUER:?}"
  if [[ $PREVIEW_DISPATCH_ISSUER == "$PREVIEW_CENTRAL_ISSUER" ]]; then
    echo "PREVIEW-TAILSCALE-JOIN step=issuer: the two configured worker issuers must differ"
    return 1
  fi
  if [ ! -s "$token" ]; then
    echo "PREVIEW-TAILSCALE-JOIN step=token: no ServiceAccount token at $token"
    return 1
  fi
  payload=$(cut -d. -f2 < "$token" | tr '_-' '/+')
  while ((${#payload} % 4)); do payload+='='; done
  worker=$(base64 -d <<< "$payload" 2> /dev/null | jq -rs \
    --arg dispatch "$PREVIEW_DISPATCH_ISSUER" --arg central "$PREVIEW_CENTRAL_ISSUER" '
      if length != 1 then empty
      elif .[0].iss == $dispatch then "dispatch"
      elif .[0].iss == $central then "central"
      else empty end
    ' 2> /dev/null) || worker=''
  case $worker in
    dispatch) client=${PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH:-} ;;
    central) client=${PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL:-} ;;
    *)
      echo "PREVIEW-TAILSCALE-JOIN step=issuer: the token's issuer is not configured"
      return 1
      ;;
  esac
  if [[ ! $client =~ ^[A-Za-z0-9_-]+$ ]]; then
    echo "PREVIEW-TAILSCALE-JOIN step=client-id: no client ID for the $worker worker"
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
