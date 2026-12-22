# shellcheck shell=bash
# tailnet_join, which serve-pod.sh sources: the serving pod joins the tailnet as
# tag:dispatch-preview with its own ServiceAccount token. serve-job.yaml projects that token, of
# audience theorem.dev/tailnet/dispatch-preview-serve, at PREVIEW_TAILNET_TOKEN. theorem-labs/
# agent-infra's root/dispatchpreviewtailnet.go declares one Tailscale identity for each build
# worker's token issuer, each trusting builds/dispatch-preview-serve's token of that audience alone
# and minting tag:dispatch-preview alone; serve.sh puts each identity's client id in the Job.
#
# tailnet_join reads the issuer from the token's payload, takes that issuer's client id, and runs
# `tailscale up` with the token as a file, so the token is in no argument and no log. tailscale's
# output goes to $LOGS/tailscale-up.log, and it waits at most PREVIEW_TAILSCALE_UP_TIMEOUT seconds
# (120 when unset) for the node to run. Each failure prints one line that names its step,
# PREVIEW-TAILSCALE-JOIN step=<step>, and returns 1: token (no token at PREVIEW_TAILNET_TOKEN),
# issuer (the token names no build worker's issuer), client-id (that issuer's client id is missing
# or is no client id), tailscale-up-timeout (tailscale up ran to its timeout) or tailscale-up
# (tailscale up refused, followed by its log). There is no auth-key or interactive fallback.

# The token issuers of the two build workers, to which the MultiKueue manager sends the Job.
PREVIEW_DISPATCH_ISSUER=https://container.googleapis.com/v1/projects/theorem-agent-infra/locations/us-west1/clusters/dispatch
PREVIEW_CENTRAL_ISSUER=https://container.googleapis.com/v1/projects/theorem-agent-infra/locations/us-central1/clusters/theorem-us-central1

tailnet_join() (
  local token=${PREVIEW_TAILNET_TOKEN:?} payload issuer client bound=${PREVIEW_TAILSCALE_UP_TIMEOUT:-120} started
  if [ ! -s "$token" ]; then
    echo "PREVIEW-TAILSCALE-JOIN step=token: no ServiceAccount token at $token"
    return 1
  fi
  # The payload is the JWT's second part, in base64url without padding.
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
