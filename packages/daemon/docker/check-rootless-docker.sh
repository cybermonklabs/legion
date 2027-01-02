#!/bin/sh
set -eu

# The checks of agent-infra's session image (sessions/image/check-rootless-docker.sh at
# d1d28b87dd446ad7d116e113a878ed8e99ee6dff), for the worker image's Docker layers. The launcher
# gives dockerd its data root on the command line (launcher/docker.go), so daemon.json must name
# none: dockerd refuses a directive set both ways.

check_idmap_helper() {
  helper="$1"
  [ "$(stat -Lc '%u:%g:%a' "$helper")" = 0:0:4755 ] || {
    echo "$helper must be setuid root (0:0, mode 4755)" >&2
    return 1
  }
  /usr/bin/python3 -c '
import os, sys
path = sys.argv[1]
if "security.capability" in os.listxattr(path):
    sys.exit(f"{path} must not have file capabilities")
' "$helper" || return 1
  LC_ALL=C grep -aqF 'Could not set caps' "$helper" || {
    echo "$helper lacks shadow's capability code" >&2
    return 1
  }
}

check_hardened() {
  for elf in "$@"; do
    readelf -hW "$elf" | grep -Eq 'Type:[[:space:]]+DYN' || { echo "$elf is not position-independent" >&2; return 1; }
    readelf -lW "$elf" | grep -q 'GNU_RELRO' || { echo "$elf has no RELRO segment" >&2; return 1; }
    readelf -dW "$elf" | grep -Eq 'BIND_NOW|FLAGS_1.*NOW' || { echo "$elf binds lazily, so its RELRO is partial" >&2; return 1; }
    readelf --dyn-syms -W "$elf" | grep -q '__stack_chk_fail' || { echo "$elf has no stack protector" >&2; return 1; }
    readelf --dyn-syms -W "$elf" | grep -Eq ' __[a-z0-9_]+_chk@' || { echo "$elf has no _FORTIFY_SOURCE checks" >&2; return 1; }
  done
}

if [ "${1:-}" = --hardened ]; then
  shift
  check_hardened "$@"
  exit
fi

if [ "${1:-}" = --idmap-control ]; then
  for name in newuidmap newgidmap; do
    helper="/usr/bin/$name"
    if output="$(check_idmap_helper "$helper" 2>&1)"; then
      echo "Debian uidmap control did not fail: $helper" >&2
      exit 1
    fi
    printf '%s\n' "$output"
    [ "$output" = "$helper lacks shadow's capability code" ]
  done
  exit
fi

for name in newuidmap newgidmap; do
  helper="$(command -v "$name")"
  check_idmap_helper "$helper"
  status=0
  usage="$("$helper" 2>&1)" || status=$?
  case "$status:$usage" in
    "1:usage: $name "*) ;;
    *) printf '%s exited %s without its expected usage: %s\n' "$helper" "$status" "$usage" >&2; exit 1 ;;
  esac
  case "$usage" in
    *fd:*) echo "$helper offers fd:<pidfd>, the map-file write of CVE-2026-135901" >&2; exit 1 ;;
  esac
  stat -Lc '%n %u:%g %a' "$helper"
done
for map in /etc/subuid /etc/subgid; do
  awk -F : -v user="$(id -un)" \
    '$1 == user && $2 > 0 && $3 >= 65536 { found = 1 } END { exit !found }' "$map" || {
    echo "$map has no range of 65536 subordinate IDs for $(id -un)" >&2
    exit 1
  }
done
command -v iptables
command -v sysctl
config="${XDG_CONFIG_HOME:-$HOME/.config}/docker/daemon.json"
dockerd --validate --config-file "$config" --data-root /legion/.docker
docker --version
dockerd --version
XDG_RUNTIME_DIR="$(mktemp -d)"
trap 'rmdir "$XDG_RUNTIME_DIR"' EXIT
XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR" DOCKERD_ROOTLESS_ROOTLESSKIT_FLAGS=--version dockerd-rootless.sh --version
fuse-overlayfs --version
slirp4netns --version
