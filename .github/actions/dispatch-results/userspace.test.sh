#!/usr/bin/env bash
set -euo pipefail

script=${1:-$(dirname "$0")/userspace.sh}
fixture=$(mktemp -d /tmp/results-door.XXXXXX)
trap 'rm -rf "$fixture"' EXIT
export FIXTURE="$fixture" EVENTS="$fixture/events" RUNNER_TEMP="$fixture"
export RUNNER_ARCH=X64
export ACTIONS_ID_TOKEN_REQUEST_URL='https://token.example.test/_apis/idtoken?api-version=2.0'
export ACTIONS_ID_TOKEN_REQUEST_TOKEN=fixture-bearer GITHUB_API_URL=https://api.github.com
export TAILNET_CLIENT_ID=fixture-client TAILNET_AUDIENCE=fixture-audience
unset HTTPS_PROXY https_proxy NO_PROXY no_proxy HTTP_PROXY http_proxy ALL_PROXY all_proxy
mkdir "$fixture/bin" "$fixture/tailscale_1.104.2_amd64"
export PATH="$fixture/bin:$PATH"

cat > "$fixture/bin/curl" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
if [[ " $* " == *' https://pkgs.tailscale.com/stable/tailscale_1.104.2_amd64.tgz '* ]]; then
  while [[ $1 != -o ]]; do shift; done
  cp "$FIXTURE/tailscale.tgz" "$2"
  exit
fi
[[ " $* " == *" $ACTIONS_ID_TOKEN_REQUEST_URL "* && " $* " == *' audience=fixture-audience '* ]]
[[ $(cat) == 'Authorization: Bearer fixture-bearer' ]]
[[ -z ${HTTPS_PROXY:-} ]]
printf 'token-direct\n' >> "$EVENTS"
printf '{"value":"fixture-oidc"}\n'
BASH
cat > "$fixture/bin/sha256sum" <<'BASH'
#!/usr/bin/env bash
# The download fixture has different bytes from the published archive.
[[ $* == '--check --status' ]] || exit 1
read -r sha file
[[ $sha == 512f613ed7d04fc7282f7dc5bd76aa105aae28168fbb9357eb749ebcbc29f0ae && -s $file ]]
BASH
cat > "$fixture/tailscale_1.104.2_amd64/tailscaled" <<'PYTHON'
#!/usr/bin/env python3
import os, signal, socket, sys

args = dict(arg[2:].split("=", 1) for arg in sys.argv[1:])
assert args["tun"] == "userspace-networking"
assert args["state"] == "mem:"
assert args["outbound-http-proxy-listen"] == "127.0.0.1:1055"
with open(os.environ["FIXTURE"] + "/pid", "w") as pid:
    pid.write(str(os.getpid()))
with socket.socket(socket.AF_UNIX) as sock:
    sock.bind(args["socket"])
    signal.pause()
PYTHON
cat > "$fixture/tailscale_1.104.2_amd64/tailscale" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == --socket=* && -S ${1#--socket=} ]]
case $2 in
  up)
    [[ " $* " == *' --advertise-tags=tag:dispatch-results '* ]]
    for arg in "$@"; do
      if [[ $arg == --id-token=file:* ]]; then
        [[ $(cat "${arg#--id-token=file:}") == fixture-oidc ]]
        token_seen=true
      fi
    done
    [[ ${token_seen:-} == true ]]
    [[ " $* " == *' --client-id=fixture-client?preauthorized=true&ephemeral=true '* ]]
    [[ " $* " == *' --accept-routes '* && " $* " == *' --timeout=20s '* ]]
    printf 'up\n' >> "$EVENTS"
    [[ $JOIN_FAIL == false ]]
    ;;
  logout) printf 'logout\n' >> "$EVENTS" ;;
  *) exit 1 ;;
esac
BASH
cat > "$fixture/bin/ci-report" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
if [[ $JOIN_FAIL == false ]]; then
  [[ ${HTTPS_PROXY:-} == http://127.0.0.1:1055 && ${https_proxy:-} == "$HTTPS_PROXY" ]] || {
    echo 'ci-report has no userspace proxy' >&2
    exit 91
  }
  # ci-report renews its token itself, with the same environment as the write.
  [[ ,${NO_PROXY:-}, == *,token.example.test,* && ,${NO_PROXY:-}, == *,api.github.com,* ]]
  [[ ${NO_PROXY:-} == "${no_proxy:-}" && ,${NO_PROXY:-}, != *,dispatch.example.test,* ]]
else
  [[ -z ${HTTPS_PROXY:-} && -z ${https_proxy:-} ]]
fi
printf 'ci-report\n' >> "$EVENTS"
bun packages/envoy-client/bin/dispatch.ts
BASH
cat > "$fixture/bin/bun" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == packages/envoy-client/bin/dispatch.ts ]]
if [[ $JOIN_FAIL == false ]]; then
  [[ ${HTTPS_PROXY:-} == http://127.0.0.1:1055 ]]
else
  [[ -z ${HTTPS_PROXY:-} ]]
fi
printf 'dispatch\n' >> "$EVENTS"
exit "$WRITE_EXIT"
BASH
chmod +x "$fixture/bin/"* "$fixture/tailscale_1.104.2_amd64/"*
tar -czf "$fixture/tailscale.tgz" -C "$fixture" tailscale_1.104.2_amd64

run_case() {
  local mode=$1 write_exit=$2 expected=$3 status=0
  : > "$EVENTS"
  JOIN_FAIL=$mode WRITE_EXIT=$write_exit bash "$script" ci-report > "$fixture/output" 2>&1 || status=$?
  if [[ $status != "$write_exit" || $(cat "$EVENTS") != "$expected" ]]; then
    cat "$fixture/output" "$EVENTS" >&2
    printf 'join_fail=%s: expected report status %s and ordered events:\n%s\n' "$mode" "$write_exit" "$expected" >&2
    return 1
  fi
  if kill -0 "$(cat "$fixture/pid")" 2>/dev/null; then
    echo 'tailscaled still running after report' >&2
    return 1
  fi
  if [[ $mode == true ]]; then
    grep -q '^::notice title=Dispatch tailnet join failed::' "$fixture/output"
  else
    ! grep -q '^::notice title=Dispatch tailnet join failed::' "$fixture/output"
  fi
}

run_case false 0 $'token-direct\nup\nci-report\ndispatch\nlogout'
run_case false 37 $'token-direct\nup\nci-report\ndispatch\nlogout'
run_case true 0 $'token-direct\nup\nup\nci-report\ndispatch\nlogout'
echo 'userspace reporting: successful join, failed write cleanup, and failed join fallback passed'
