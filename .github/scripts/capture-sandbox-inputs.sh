#!/usr/bin/env bash
# One-shot native-runner capture, never a pod build or production image job.
# Inputs: <amd64|arm64> <empty output directory>. The checkout containing this
# script supplies all *.request files in packages/{envoy,daemon}/docker/apt/.
# The host needs Docker, buildx, jq and the standard GitHub Ubuntu runner tools.
# The job sets up the repository's pinned builder before invoking this script.
# Each request runs in its own platform-pinned base with /src read-only and only
# the output directory writable. Earlier locks are generated recursively first.
# Command failures retain their true status and output; one failed request does
# not prevent capture of independent requests or the host's environment.
set -uo pipefail
[ "$#" -eq 2 ] || { printf 'usage: capture-sandbox-inputs.sh <amd64|arm64> <empty out directory>\n' >&2; exit 2; }
architecture=$1
case $architecture in amd64|arm64) ;; *) printf 'unsupported native architecture: %s\n' "$architecture" >&2; exit 2 ;; esac
root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd) || exit
out=$2
mkdir -p "$out" || exit
out=$(CDPATH='' cd -- "$out" && pwd) || exit
# Do not replace artifacts of an earlier capture or mistake them for this run.
if [[ -n $(find "$out" -mindepth 1 -maxdepth 1 -print -quit) ]]; then
  printf 'capture output directory is not empty: %s\n' "$out" >&2
  exit 2
fi
# shellcheck source=scripts/apt-lock-lib.sh
. "$root/scripts/apt-lock-lib.sh"
host=$out/host
mkdir "$host" "$out/requests" || exit

fixture() {
  local label=$1 status=0
  shift
  # These commands observe capabilities. An absent optional tool is evidence,
  # not a fabricated output or a reason to omit the rest of the host capture.
  apt_capture "$host" "$label" "$@" || status=$?
  printf '%s %s\n' "$label" "$status" >> "$host/statuses"
}
fixture docker-version docker version --format '{{json .}}'
fixture docker-info docker info --format '{{json .}}'
fixture buildx-version docker buildx version
fixture buildx-inspect docker buildx inspect --bootstrap
fixture compose-version docker compose version
fixture skopeo-version skopeo --version
fixture iptables-save sudo -n iptables-save
fixture ip6tables-save sudo -n ip6tables-save
fixture self-cgroup cat /proc/self/cgroup
fixture docker-control-group systemctl show docker -p ControlGroup
fixture resolv-conf cat /etc/resolv.conf
fixture resolvectl-status resolvectl status
fixture locale-a locale -a

declare -A states=()

capture_request() {
  local request=$1 relative stem metadata architectures base image index platform earlier
  relative=${request#"$root/"}
  stem=${request##*/}
  stem=${stem%.request}
  case ${states[$stem]:-} in
    done) return 0 ;;
    skipped) return 0 ;;
    failed) return 1 ;;
    visiting) printf 'cyclic after relationship: %s\n' "$request" >&2; return 1 ;;
  esac
  states[$stem]=visiting
  metadata=$out/requests/$stem.metadata
  if ! apt_metadata request "$request" > "$metadata"; then states[$stem]=failed; return 1; fi
  architectures=$(apt_field "$metadata" architectures) || return
  case " $architectures " in
    *" $architecture "*) ;;
    *) states[$stem]=skipped; return 0 ;;
  esac
  earlier=$(apt_field "$metadata" after) || return
  for earlier in $earlier; do
    if ! capture_request "${request%/*}/$earlier.request"; then
      states[$stem]=failed
      return 1
    fi
  done
  base=$(apt_field "$metadata" base) || return
  image=${base%@*}
  index=${base##*@}
  if ! apt_capture "$out/requests" "$stem-index" docker buildx imagetools inspect --raw "$base"; then
    states[$stem]=failed
    return 1
  fi
  # Ignore attestations and every other platform, and refuse zero/multiple native
  # manifests. jq is a host tool only; the slim-image scripts use POSIX sh/awk.
  if ! platform=$(apt_capture "$out/requests" "$stem-platform" jq -er --arg arch "$architecture" '
    [.manifests[] | select(.platform.os == "linux" and .platform.architecture == $arch) | .digest]
    | if length == 1 and (.[0] | test("^sha256:[0-9a-f]{64}$")) then .[0]
      else error("expected exactly one native linux/" + $arch + " platform digest") end
  ' "$out/requests/$stem-index.stdout"); then
    states[$stem]=failed
    return 1
  fi
  if ! apt_capture "$out/requests" "$stem-run" docker run --rm --cpus 2 --memory 2g --platform "linux/$architecture" \
    -v "$root:/src:ro" -v "$out:/out" "$image@$platform" \
    sh /src/scripts/apt-lock.sh "/src/$relative" "$architecture" "$index" "$platform" /out; then
    states[$stem]=failed
    return 1
  fi
  # Inspect the real locally loaded platform image too, not an invented image ID.
  fixture "$stem-image-inspect" docker image inspect "$image@$platform"
  states[$stem]='done'
}

status=0
for request in "$root"/packages/envoy/docker/apt/*.request "$root"/packages/daemon/docker/apt/*.request; do
  if ! capture_request "$request"; then status=1; fi
done
printf '%s\n' "$status" > "$out/capture.status"
exit "$status"
