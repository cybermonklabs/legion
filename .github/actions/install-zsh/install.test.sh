#!/usr/bin/env bash
# Tests for install.sh: a restored file is held to its pin and read from no source; a missing one
# comes from ports.ubuntu.com, or from Launchpad where ports does not serve it; other bytes from the
# cache or either source fail the run and leave nothing behind; and --pins answers for packages.txt.
#
# No case reaches the network. Each case starts an HTTP origin of its own on 127.0.0.1 that serves
# `ports/<file>`, and `launchpad/<file>` as a 303 to `librarian/<file>`, as Launchpad answers, and
# writes every path it is asked for to a log.
#
# The curl first on the cases' PATH runs the real one with `--retry-max-time 1` after the
# installer's arguments, which curl reads as the last word on that option, so a source that does not
# serve costs a second rather than the pinned minute. It writes down the arguments of its last call.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
installer="$script_dir/install.sh"
work=$(mktemp -d)
servers=()
trap 'for server in ${servers[@]+"${servers[@]}"}; do kill "$server" 2>/dev/null || true; done; rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../../scripts/test-lib.sh"

digest_of() {
  local sum
  sum=$(sha256sum < "$1")
  printf '%s\n' "${sum%% *}"
}

mkdir -p "$work/bin" "$work/payloads" "$work/dest"
curl_arguments="$work/curl-arguments"
real_curl=$(command -v curl)
cat > "$work/bin/curl" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$@" > "$curl_arguments"
exec "$real_curl" "\$@" --retry-max-time 1
SH
chmod 0755 "$work/bin/curl"

COMMON=zsh-common_9.9-1fixture_all.deb
ZSH=zsh_9.9-1fixture_arm64.deb
printf 'the zsh-common fixture\n' > "$work/payloads/$COMMON"
printf 'the zsh fixture\n' > "$work/payloads/$ZSH"
printf 'other bytes under the zsh-common name\n' > "$work/payloads/other"
COMMON_DIGEST=$(digest_of "$work/payloads/$COMMON")
ZSH_DIGEST=$(digest_of "$work/payloads/$ZSH")
OTHER_DIGEST=$(digest_of "$work/payloads/other")
fixture_pins="$work/packages.txt"
printf '# fixture pins\n%s %s\n%s %s\n' "$COMMON" "$COMMON_DIGEST" "$ZSH" "$ZSH_DIGEST" > "$fixture_pins"

cat > "$work/origin.py" <<'PY'
import http.server
import os
import socketserver
import sys

root, portfile, logfile = sys.argv[1:4]


class Handler(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *args, **kwargs):
        super().__init__(*args, directory=root, **kwargs)

    def do_GET(self):
        with open(logfile, "a") as log:
            log.write(self.path + "\n")
        redirect = self.translate_path(self.path) + ".redirect"
        if not os.path.isfile(redirect):
            super().do_GET()
            return
        with open(redirect) as handle:
            status, location = handle.read().split()
        self.send_response(int(status))
        self.send_header("Location", location)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, *args):
        pass


socketserver.TCPServer.allow_reuse_address = True
with socketserver.TCPServer(("127.0.0.1", 0), Handler) as server:
    with open(portfile, "w") as handle:
        handle.write(str(server.server_address[1]))
    server.serve_forever()
PY

# origin <name>: this case's origin, serving both fixture packages from ports and from Launchpad,
# with its server running. Sets `root`, `log` and `base`. A repeated name is refused, since two
# cases sharing a directory would see each other's edits.
origin() {
  local name=$1 waited=0 file
  root="$work/origins/$name/root"
  log="$work/origins/$name/requests.log"
  if [ -e "$work/origins/$name" ]; then
    echo "  FAIL: the origin name '$name' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/ports" "$root/launchpad" "$root/librarian"
  : > "$log"
  for file in "$COMMON" "$ZSH"; do
    cp "$work/payloads/$file" "$root/ports/$file"
    cp "$work/payloads/$file" "$root/librarian/$file"
  done
  python3 "$work/origin.py" "$root" "$work/origins/$name/port" "$log" &
  servers+=("$!")
  while [ ! -s "$work/origins/$name/port" ]; do
    if [ "$waited" -gt 100 ]; then
      echo "  FAIL: the origin '$name' did not write its port" >&2
      return 1
    fi
    sleep 0.1
    waited=$((waited + 1))
  done
  base="http://127.0.0.1:$(cat "$work/origins/$name/port")"
  for file in "$COMMON" "$ZSH"; do
    printf '303 %s\n' "$base/librarian/$file" > "$root/launchpad/$file.redirect"
  done
}

# run <argument>: the installer against this case's origin and `pins`, with stdout in `out`, stderr
# in `err` and the exit in `status`. Its temporary directory is a fresh `tmp`, which `leftovers`
# reads afterwards.
pins=$fixture_pins
run() {
  tmp="$work/tmp"
  rm -rf "$tmp"
  mkdir -p "$tmp"
  set +e
  out=$(env INSTALL_ZSH_PINS="$pins" INSTALL_ZSH_PORTS="$base/ports" \
    INSTALL_ZSH_LAUNCHPAD="$base/launchpad" PATH="$work/bin:$PATH" TMPDIR="$tmp" \
    bash "$installer" "$@" 2> "$work/stderr")
  status=$?
  set -e
  err=$(cat "$work/stderr")
}

asked_for() { grep -qxF -- "$1" "$log" && echo true || echo false; }
asked_nothing() { [ -s "$log" ] && echo false || echo true; }
leftovers() { find "$tmp" -mindepth 1 | sort; }
nothing_at() { [ -e "$1" ] && echo false || echo true; }

echo "case: the cache restored both packages: they are kept and no source is read"
origin cache-hit
dest="$work/dest/cache-hit"
mkdir -p "$dest"
cp "$work/payloads/$COMMON" "$work/payloads/$ZSH" "$dest/"
run "$dest"
check "exits 0" "$(is "$status" 0)"
check "prints both paths in pin order" "$(is "$out" "$dest/$COMMON"$'\n'"$dest/$ZSH")"
check "says it kept each restored file" \
  "$(contains "$err" "^install-zsh: $ZSH: kept the restored file, sha256 $ZSH_DIGEST$")"
check "asked the origin nothing" "$(asked_nothing)"

echo "case: the entry is missing: ports serves both packages"
origin ports-serves
dest="$work/dest/ports-serves"
run "$dest"
check "exits 0" "$(is "$status" 0)"
check "prints both paths in pin order" "$(is "$out" "$dest/$COMMON"$'\n'"$dest/$ZSH")"
check "zsh-common holds its pinned bytes" "$(is "$(digest_of "$dest/$COMMON")" "$COMMON_DIGEST")"
check "zsh holds its pinned bytes" "$(is "$(digest_of "$dest/$ZSH")" "$ZSH_DIGEST")"
check "names ports as the source" \
  "$(contains "$err" "^install-zsh: $COMMON: $base/ports served it, sha256 $COMMON_DIGEST$")"
check "read both from ports" "$(is "$(asked_for "/ports/$COMMON")$(asked_for "/ports/$ZSH")" truetrue)"
check "and read nothing from Launchpad" "$(is "$(contains "$(cat "$log")" '^/launchpad/')" false)"
check "each fetch allows the source's own scheme alone, redirects included" \
  "$(contains "$(cat "$curl_arguments")" '^--proto-redir$')"
check "which for this origin is http" \
  "$(is "$(grep -cx -- '=http' "$curl_arguments")" 2)"
check "and left no temporary file" "$(is "$(leftovers)" "")"

echo "case: ports does not serve: Launchpad serves both packages through its redirect"
origin ports-down
rm -- "$root/ports/$COMMON" "$root/ports/$ZSH"
dest="$work/dest/ports-down"
run "$dest"
check "exits 0" "$(is "$status" 0)"
check "zsh-common holds its pinned bytes" "$(is "$(digest_of "$dest/$COMMON")" "$COMMON_DIGEST")"
check "zsh holds its pinned bytes" "$(is "$(digest_of "$dest/$ZSH")" "$ZSH_DIGEST")"
check "says ports did not serve zsh-common and Launchpad is read from there on" \
  "$(contains "$err" "^install-zsh: $COMMON: $base/ports did not serve it (curl exit 22); reading $base/launchpad from here on$")"
check "names Launchpad as the source of zsh" \
  "$(contains "$err" "^install-zsh: $ZSH: $base/launchpad served it, sha256 $ZSH_DIGEST$")"
check "asked ports for zsh-common" "$(asked_for "/ports/$COMMON")"
check "and not again for zsh" "$(is "$(asked_for "/ports/$ZSH")" false)"
check "followed Launchpad's redirect for both" \
  "$(is "$(asked_for "/librarian/$COMMON")$(asked_for "/librarian/$ZSH")" truetrue)"
check "and left no temporary file" "$(is "$(leftovers)" "")"

echo "case: ports serves other bytes: the run fails and Launchpad is not read"
origin ports-other
cp "$work/payloads/other" "$root/ports/$COMMON"
dest="$work/dest/ports-other"
run "$dest"
check "exits 1" "$(is "$status" 1)"
check "names the source, what it served and the pin" \
  "$(contains "$err" "^::error::install-zsh: $COMMON: $base/ports served sha256 $OTHER_DIGEST, not the pinned $COMMON_DIGEST$")"
check "read nothing from Launchpad" "$(is "$(contains "$(cat "$log")" '^/launchpad/')" false)"
check "prints no path" "$(is "$out" "")"
check "leaves nothing at the destination" "$(nothing_at "$dest/$COMMON")"
check "and left no temporary file" "$(is "$(leftovers)" "")"

echo "case: ports does not serve and Launchpad serves other bytes: the run fails"
origin launchpad-other
rm -- "$root/ports/$COMMON"
cp "$work/payloads/other" "$root/librarian/$COMMON"
dest="$work/dest/launchpad-other"
run "$dest"
check "exits 1" "$(is "$status" 1)"
check "names Launchpad, what it served and the pin" \
  "$(contains "$err" "^::error::install-zsh: $COMMON: $base/launchpad served sha256 $OTHER_DIGEST, not the pinned $COMMON_DIGEST$")"
check "leaves nothing at the destination" "$(nothing_at "$dest/$COMMON")"
check "and left no temporary file" "$(is "$(leftovers)" "")"

echo "case: the cache restored other bytes: the run fails and no source is read"
origin cache-other
dest="$work/dest/cache-other"
mkdir -p "$dest"
cp "$work/payloads/other" "$dest/$COMMON"
run "$dest"
check "exits 1" "$(is "$status" 1)"
check "names the file, what it holds and the pin" \
  "$(contains "$err" "^::error::install-zsh: $dest/$COMMON holds sha256 $OTHER_DIGEST, not the pinned $COMMON_DIGEST$")"
check "prints no path" "$(is "$out" "")"
check "asked the origin nothing" "$(asked_nothing)"

echo "case: neither source serves: the run fails naming both"
origin none-serves
rm -- "$root/ports/$COMMON" "$root/librarian/$COMMON"
dest="$work/dest/none-serves"
run "$dest"
check "exits 1" "$(is "$status" 1)"
check "names both sources" \
  "$(contains "$err" "^::error::install-zsh: $COMMON: no source served it: $base/ports did not, and $base/launchpad gave curl exit 22$")"
check "leaves nothing at the destination" "$(nothing_at "$dest/$COMMON")"
check "and left no temporary file" "$(is "$(leftovers)" "")"

echo "case: a pin row that is not <file> <sha256> is refused before any fetch"
origin bad-row
pins="$work/bad-row.txt"
printf '../%s %s\n' "$COMMON" "$COMMON_DIGEST" > "$pins"
run "$work/dest/bad-row"
check "exits 1" "$(is "$status" 1)"
check "names the row" "$(contains "$err" "not a <file> <sha256> row: \.\./$COMMON $COMMON_DIGEST$")"
check "asked the origin nothing" "$(asked_nothing)"

echo "case: a pins file that pins no package is refused"
origin no-rows
pins="$work/no-rows.txt"
printf '# nothing pinned\n' > "$pins"
run "$work/dest/no-rows"
check "exits 1" "$(is "$status" 1)"
check "says it pins no package" "$(contains "$err" "^::error::install-zsh: $pins pins no package$")"

echo "case: --pins is the SHA-256 of the pins file, so a new pin is a new cache key"
pins=$fixture_pins
run --pins
check "exits 0" "$(is "$status" 0)"
check "prints the fixture file's digest" "$(is "$out" "pins=$(digest_of "$fixture_pins")")"
fixture_key=$out
pins="$work/dest/moved-pins.txt"
printf '%s %s\n' "$COMMON" "$COMMON_DIGEST" > "$pins"
run --pins
check "another pins file gives another key" "$(is "$([ "$out" != "$fixture_key" ] && echo moved)" moved)"

echo "case: the repository's own packages.txt"
set +e
out=$(env -u INSTALL_ZSH_PINS bash "$installer" --pins 2>&1)
status=$?
set -e
check "--pins exits 0" "$(is "$status" 0)"
check "and prints that file's digest" "$(is "$out" "pins=$(digest_of "$script_dir/packages.txt")")"
# Each source fails, so the run stops at the first row, having read it and asked for its file.
origin repository-pins
rm -- "$root/ports/"* "$root/librarian/"*
set +e
out=$(env -u INSTALL_ZSH_PINS INSTALL_ZSH_PORTS="$base/ports" INSTALL_ZSH_LAUNCHPAD="$base/launchpad" \
  PATH="$work/bin:$PATH" bash "$installer" "$work/dest/repository-pins" 2>&1)
status=$?
set -e
while read -r first _; do
  [[ -z $first || $first == '#'* ]] || break
done < "$script_dir/packages.txt"
check "its first row names a .deb" "$(contains "$first" '\.deb$')"
check "a fetch of it asks ports for that file" "$(asked_for "/ports/$first")"
check "and then Launchpad" "$(asked_for "/launchpad/$first")"
check "and fails naming no row as malformed" "$(is "$(contains "$out" 'not a <file> <sha256> row')" false)"
check "exits 1, no source holding it" "$(is "$status" 1)"

summary "install-zsh's install.sh"
