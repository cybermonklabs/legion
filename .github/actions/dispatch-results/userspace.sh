#!/usr/bin/env bash
set -euo pipefail

# Match the pinned host action's default version. The browser image is Linux amd64.
archive=tailscale_1.104.2_amd64
sha256=512f613ed7d04fc7282f7dc5bd76aa105aae28168fbb9357eb749ebcbc29f0ae
proxy=127.0.0.1:1055
work='' daemon='' socket=''

cleanup() {
  if [[ -n $daemon ]]; then
    if [[ -S $socket ]]; then
      timeout --kill-after=1s 5s "$work/tailscale" --socket="$socket" logout >/dev/null 2>&1 || true
    fi
    kill "$daemon" 2>/dev/null || true
    wait "$daemon" 2>/dev/null || true
  fi
  if [[ -n $work ]]; then rm -rf -- "$work"; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

join() {
  local oidc_host api_host answer token attempt
  failure='the userspace join needs a Linux x64 runner and the event identity'
  [[ ${RUNNER_ARCH:-} == X64 && -n ${TAILNET_CLIENT_ID:-} && -n ${TAILNET_AUDIENCE:-} ]] || return 1
  failure='the GitHub token endpoint or API URL is missing or invalid'
  [[ ${ACTIONS_ID_TOKEN_REQUEST_URL:-} =~ ^https://([[:alnum:].-]+)([:/?]|$) && -n ${ACTIONS_ID_TOKEN_REQUEST_TOKEN:-} ]] || return 1
  oidc_host=${BASH_REMATCH[1]}
  [[ ${GITHUB_API_URL:-https://api.github.com} =~ ^https://([[:alnum:].-]+)([:/?]|$) ]] || return 1
  api_host=${BASH_REMATCH[1]}

  failure='the pinned Tailscale tarball could not be downloaded or verified'
  work=$(mktemp -d "$RUNNER_TEMP/dispatch-tailnet.XXXXXX") || return 1
  curl -q -fsSL --max-time 15 -o "$work/tailscale.tgz" "https://pkgs.tailscale.com/stable/$archive.tgz" || return 1
  printf '%s  %s\n' "$sha256" "$work/tailscale.tgz" | sha256sum --check --status || return 1
  tar -xzf "$work/tailscale.tgz" -C "$work" --strip-components=1 "$archive/tailscale" "$archive/tailscaled" || return 1

  failure='GitHub did not issue the Tailscale identity token'
  answer=$(curl -q -fsS --max-time 8 --noproxy "$oidc_host" --header @- --get \
    --data-urlencode "audience=$TAILNET_AUDIENCE" "$ACTIONS_ID_TOKEN_REQUEST_URL" \
    <<<"Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN") || return 1
  token=$(jq -er '.value | strings | select(length > 0)' <<<"$answer") || return 1
  printf '::add-mask::%s\n' "$token"
  # tailscale up can read the token from a file, so it need not appear in the process arguments.
  printf '%s' "$token" > "$work/id-token" || return 1

  failure='the userspace Tailscale daemon did not start'
  socket=$work/tailscaled.sock
  "$work/tailscaled" --tun=userspace-networking --state=mem: --statedir="$work" \
    --socket="$socket" --outbound-http-proxy-listen="$proxy" >/dev/null 2>&1 &
  daemon=$!
  for ((attempt=0; attempt<40; attempt++)); do
    [[ ! -S $socket ]] || break
    kill -0 "$daemon" 2>/dev/null || return 1
    sleep 0.1
  done
  [[ -S $socket ]] || return 1

  failure='tailscale up failed twice'
  for attempt in 1 2; do
    if timeout --kill-after=1s 20s "$work/tailscale" --socket="$socket" up --timeout=20s \
      --advertise-tags=tag:dispatch-results --hostname="github-${HOSTNAME:-container}" --accept-routes \
      --client-id="$TAILNET_CLIENT_ID?preauthorized=true&ephemeral=true" \
      --id-token="file:$work/id-token" >/dev/null 2>&1; then
      rm -f "$work/id-token"
      # Go checks uppercase first; Bun and curl check lowercase first. ci-report can renew its
      # GitHub token while it writes, so the GitHub endpoints must stay outside the proxy.
      export NO_PROXY="$oidc_host,$api_host" no_proxy="$oidc_host,$api_host"
      export HTTPS_PROXY="http://$proxy" https_proxy="http://$proxy"
      return 0
    fi
    [[ $attempt == 2 ]] || sleep 2
  done
  rm -f "$work/id-token"
  return 1
}

started=$SECONDS
if join; then
  printf 'Dispatch userspace tailnet join: %s s\n' "$((SECONDS - started))"
else
  printf '::notice title=Dispatch tailnet join failed::%s; still reporting results to the configured url\n' "$failure"
fi
"$@"
