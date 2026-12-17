#!/bin/sh
# Run the real launcher from source without building or publishing an image. This uses an
# isolated user/mount namespace and a private /opt and /legion on TMPDIR; it touches no installed
# launcher or live pod cache. It downloads the real pinned Google archive twice (normal install
# and deliberately wrong digest), never a fake server or a test-only production override.
# Requires Linux user/mount namespaces, mount, curl, unzip, flock, setsid and Chrome's libraries.
# This is not the uid-1000 built-image acceptance proof: inside the user namespace it runs as 0.
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
version=$(sed -n 's/^ARG CHROMIUM_VERSION=//p' "$here/../worker.Dockerfile")
case $(uname -m) in
x86_64) platform=linux64 sha256=$(sed -n 's/^ARG CHROMIUM_SHA256=//p' "$here/../worker.Dockerfile") ;;
aarch64) platform=linux-arm64 sha256=$(sed -n 's/^ARG CHROMIUM_ARM64_SHA256=//p' "$here/../worker.Dockerfile") ;;
*)
	echo "chromium-smoke: the worker image pins Chrome for Testing for x86_64 and aarch64, not $(uname -m)" >&2
	exit 1
	;;
esac
work=$(mktemp -d "${TMPDIR:?}/legion-chromium-smoke.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
trap 'exit 1' HUP INT TERM
mkdir -p "$work/opt/chromium-launcher/bin" "$work/pod/scratch/tmp"
cp "$here/chromium" "$here/chromium-install" "$work/opt/chromium-launcher/bin/"
printf 'CHROMIUM_VERSION=%s\nCHROMIUM_PLATFORM=%s\nCHROMIUM_SHA256=%s\n' "$version" "$platform" "$sha256" > "$work/opt/chromium-launcher/pin"

# shellcheck disable=SC2016 # This script is expanded only inside the isolated shell.
unshare --user --map-root-user --mount --pid --fork --mount-proc sh -eu -c '
work=$1
version=$2
platform=$3
sha256=$4
mount --make-rprivate /
mount --bind "$work/opt" /opt
mount --bind "$work/pod" /legion
cd /
export TMPDIR=/legion/scratch/tmp
export HOME="$TMPDIR/home" XDG_CONFIG_HOME="$TMPDIR/config" XDG_DATA_HOME="$TMPDIR/data" XDG_STATE_HOME="$TMPDIR/state"
mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_STATE_HOME"
launcher=/opt/chromium-launcher/bin/chromium
cache=/legion/scratch/cache/ms-playwright/legion-chrome-for-testing
install=$cache/$version-$sha256

# Version must not create even the cache home.
"$launcher" --version
[ ! -e /legion/scratch/cache ]
echo "chromium-smoke: version downloaded nothing"

printf "<!doctype html><title>Chromium launcher smoke</title><p>ok</p>\n" > "$TMPDIR/page.html"
launch() {
    profile=$1
    shift
    "$launcher" --headless=new --no-sandbox --disable-dev-shm-usage --disable-gpu \
      --user-data-dir="$TMPDIR/$profile" --dump-dom "file://$TMPDIR/page.html" "$@"
}
# Two roles with different XDG overrides install one shared, complete browser tree.
XDG_CACHE_HOME="$TMPDIR/role-a" launch profile-a > "$TMPDIR/a.html" 2> "$TMPDIR/a.log" &
a=$!
XDG_CACHE_HOME="$TMPDIR/role-b" launch profile-b > "$TMPDIR/b.html" 2> "$TMPDIR/b.log" &
b=$!
wait "$a"
wait "$b"
grep -q "<title>Chromium launcher smoke</title>" "$TMPDIR/a.html"
grep -q "<title>Chromium launcher smoke</title>" "$TMPDIR/b.html"
[ -x "$install/chrome" ]
[ -z "$(find "$install" -iname "*widevine*" -print)" ]
[ ! -e "$TMPDIR/role-a/ms-playwright/legion-chrome-for-testing" ]
[ ! -e "$TMPDIR/role-b/ms-playwright/legion-chrome-for-testing" ]
[ -z "$(find "$cache" -mindepth 1 -maxdepth 1 -name ".install.*" -print)" ]
before=$(stat -c "%d:%i:%Y" "$install/chrome")
echo "chromium-smoke: concurrent launches shared a verified install without Widevine and left no staging"

# A later call must use that tree even with downloads unreachable and another XDG home.
HTTPS_PROXY=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9 ALL_PROXY=http://127.0.0.1:9 \
  XDG_CACHE_HOME="$TMPDIR/role-c" launch profile-c > "$TMPDIR/c.html" 2> "$TMPDIR/c.log"
grep -q "<title>Chromium launcher smoke</title>" "$TMPDIR/c.html"
[ "$before" = "$(stat -c "%d:%i:%Y" "$install/chrome")" ]
echo "chromium-smoke: later call reused the same binary"

# Change only the private fixture pin, not production code, environment handling or the URL.
bad=$(printf "%064d" 0)
printf "CHROMIUM_VERSION=%s\nCHROMIUM_PLATFORM=%s\nCHROMIUM_SHA256=%s\n" "$version" "$platform" "$bad" > /opt/chromium-launcher/pin
# A killed installer left this staging; the verified install of the good pin stands beside it.
mkdir "$cache/.install.killed"
printf "partial" > "$cache/.install.killed/chrome.zip"
if launch profile-bad > "$TMPDIR/bad.html" 2> "$TMPDIR/bad.log"; then
    echo "chromium-smoke: a wrong hash unexpectedly launched Chrome" >&2
    exit 1
fi
cat "$TMPDIR/bad.log"
grep -q "SHA-256 mismatch" "$TMPDIR/bad.log"
[ ! -e "$cache/$version-$bad" ]
[ ! -s "$TMPDIR/bad.html" ]
[ ! -e "$cache/.install.killed" ]
[ -x "$install/chrome" ]
[ -z "$(find "$cache" -mindepth 1 -maxdepth 1 -name "install.*.log" -print)" ]
echo "chromium-smoke: hash mismatch unpacked and ran nothing; the next installer removed killed staging only, and no launch left an install log"
' chromium-smoke "$work" "$version" "$platform" "$sha256"
