#!/usr/bin/env bash
# No case reaches the network. Each case starts an HTTP origin of its own on 127.0.0.1 that serves
# `ports/<file>`, and `launchpad/<file>` as a 303 to `librarian/<file>`, as Launchpad answers, and
# writes every path it is asked for to a log.
#
# The curl first on the cases' PATH runs the real one with `--retry-max-time 1` after the
# installer's arguments, which curl reads as the last word on that option, so a source that does not
# serve costs a second rather than the pinned minute. It writes down each call's arguments first,
# and while a case's `curl-exit` file holds a code it exits with that code and fetches nothing.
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
curl_calls="$work/curl-calls"
curl_exit="$work/curl-exit"
real_curl=$(command -v curl)
cat > "$work/bin/curl" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$@" > "\$(mktemp "$curl_calls/call.XXXXXX")"
if [ -s "$curl_exit" ]; then exit "\$(cat "$curl_exit")"; fi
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
  rm -rf "$tmp" "$curl_calls"
  mkdir -p "$tmp" "$curl_calls"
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
# every_call <option> <value>: whether each fetch of the run handed curl that option with that
# value, and the run made one.
every_call() {
  local call calls=0
  for call in "$curl_calls"/call.*; do
    [ -e "$call" ] || continue
    calls=$((calls + 1))
    grep -A1 -xF -- "$1" "$call" | tail -n +2 | grep -qxF -- "$2" || { echo false; return; }
  done
  [ "$calls" -gt 0 ] && echo true || echo false
}
calls() { find "$curl_calls" -name 'call.*' | wc -l; }

echo "case: the cache restored both packages: they are kept and no source is read"
origin cache-hit
dest="$work/dest/cache-hit"
mkdir -p "$dest"
cp "$work/payloads/$COMMON" "$work/payloads/$ZSH" "$dest/"
run "$dest"
check "exits 0" "$(is "$status" 0)"
check "prints both paths in pin order" "$(is "$out" "$dest/$COMMON"$'\n'"$dest/$ZSH")"
check "says it kept each restored file" \
  "$(is "$(grep -c "^install-zsh: .*: kept the restored file, sha256 " <<<"$err")" 2)"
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
check "each fetch keeps the shared ladder, with 20 s an attempt" \
  "$(is "$(every_call --retry 7)$(every_call --retry-max-time 60)$(every_call --max-time 20)" truetruetrue)"
check "and allows the source's own scheme alone, redirects included" \
  "$(is "$(every_call --proto =http)$(every_call --proto-redir =http)" truetrue)"
check "in each of its 2 fetches" "$(is "$(calls)" 2)"
check "and left no temporary file" "$(is "$(leftovers)" "")"

echo "case: ports does not serve: Launchpad serves both packages through its redirect"
origin ports-down
rm -- "$root/ports/$COMMON" "$root/ports/$ZSH"
dest="$work/dest/ports-down"
run "$dest"
check "exits 0" "$(is "$status" 0)"
check "prints both paths in pin order" "$(is "$out" "$dest/$COMMON"$'\n'"$dest/$ZSH")"
check "zsh-common holds its pinned bytes" "$(is "$(digest_of "$dest/$COMMON")" "$COMMON_DIGEST")"
check "zsh holds its pinned bytes" "$(is "$(digest_of "$dest/$ZSH")" "$ZSH_DIGEST")"
check "says ports did not serve zsh-common" \
  "$(contains "$err" "^install-zsh: $COMMON: $base/ports did not serve it (curl exit 22)$")"
check "names Launchpad as the source of zsh" \
  "$(contains "$err" "^install-zsh: $ZSH: $base/launchpad served it, sha256 $ZSH_DIGEST$")"
check "asked ports for zsh-common" "$(asked_for "/ports/$COMMON")"
check "and did not ask ports for zsh" "$(is "$(asked_for "/ports/$ZSH")" false)"
check "followed Launchpad's redirect for both" \
  "$(is "$(asked_for "/librarian/$COMMON")$(asked_for "/librarian/$ZSH")" truetrue)"
check "each of its 3 fetches keeps the ladder and the scheme rule" \
  "$(is "$(calls)$(every_call --max-time 20)$(every_call --proto =http)$(every_call --proto-redir =http)" 3truetruetrue)"
check "and left no temporary file" "$(is "$(leftovers)" "")"

echo "case: Launchpad served one package and does not serve the next: ports is read again"
origin launchpad-down-later
rm -- "$root/ports/$COMMON" "$root/librarian/$ZSH"
dest="$work/dest/launchpad-down-later"
run "$dest"
check "exits 0" "$(is "$status" 0)"
check "zsh-common holds its pinned bytes" "$(is "$(digest_of "$dest/$COMMON")" "$COMMON_DIGEST")"
check "zsh holds its pinned bytes" "$(is "$(digest_of "$dest/$ZSH")" "$ZSH_DIGEST")"
check "says Launchpad did not serve zsh" \
  "$(contains "$err" "^install-zsh: $ZSH: $base/launchpad did not serve it (curl exit 22)$")"
check "names ports as the source of zsh" \
  "$(contains "$err" "^install-zsh: $ZSH: $base/ports served it, sha256 $ZSH_DIGEST$")"
check "asked Launchpad, then ports, for zsh" \
  "$(is "$(grep -nxF -e "/launchpad/$ZSH" -e "/ports/$ZSH" "$log" | cut -d: -f2 | uniq | paste -sd' ')" "/launchpad/$ZSH /ports/$ZSH")"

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
check "leaves the destination empty" "$(is "$(ls -A "$dest")" "")"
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
check "prints no path" "$(is "$out" "")"
check "leaves the destination empty" "$(is "$(ls -A "$dest")" "")"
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
check "names both sources and what each did" \
  "$(contains "$err" "^::error::install-zsh: $COMMON: no source served it; $base/ports: curl exit 22; $base/launchpad: curl exit 22$")"
check "leaves the destination empty" "$(is "$(ls -A "$dest")" "")"
check "and left no temporary file" "$(is "$(leftovers)" "")"

echo "case: curl cannot write the file it was given: the run fails and no other source is read"
origin write-error
dest="$work/dest/write-error"
printf '23\n' > "$curl_exit"
run "$dest"
rm -f -- "$curl_exit"
check "exits 1" "$(is "$status" 1)"
check "says this run could not write the file" \
  "$(contains "$err" "^::error::install-zsh: $COMMON: this run could not write .*/$COMMON (curl exit 23)$")"
check "and says no source did not serve it" "$(is "$(contains "$err" 'did not serve')" false)"
check "made one fetch" "$(is "$(calls)" 1)"
check "leaves the destination empty" "$(is "$(ls -A "$dest")" "")"
check "and left no temporary file" "$(is "$(leftovers)" "")"

echo "case: a pin row that is not <file> <sha256> is refused before any fetch"
origin bad-row
pins="$work/bad-row.txt"
for row in "../$COMMON $COMMON_DIGEST" "$COMMON ${COMMON_DIGEST:0:63}" "$COMMON ${COMMON_DIGEST^^}" \
  "$COMMON $COMMON_DIGEST extra" "$COMMON" "${COMMON%.deb}.tar $COMMON_DIGEST" "$COMMON $COMMON_DIGEST"$'\r'; do
  printf '%s\n' "$row" > "$pins"
  run "$work/dest/bad-row"
  check "refuses '${row%$'\r'}', exiting 1" "$(is "$status" 1)"
  check "naming the row" "$(contains "$err" "not a <file> <sha256> row: ")"
done
check "and asked the origin nothing" "$(asked_nothing)"

echo "case: a malformed row after a good one is refused before any fetch"
origin bad-later-row
pins="$work/bad-later-row.txt"
printf '%s %s\nnot a row\n' "$COMMON" "$COMMON_DIGEST" > "$pins"
run "$work/dest/bad-later-row"
check "exits 1" "$(is "$status" 1)"
check "names the row" "$(contains "$err" "^::error::install-zsh: $pins: not a <file> <sha256> row: not a row$")"
check "asked the origin nothing" "$(asked_nothing)"
check "and made no destination" "$(nothing_at "$work/dest/bad-later-row")"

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
check "another pins file exits 0" "$(is "$status" 0)"
check "and prints its own digest" "$(is "$out" "pins=$(digest_of "$pins")")"
check "which is another key" "$(is "$(is "$out" "$fixture_key")" false)"

echo "case: the repository's own packages.txt"
set +e
out=$(env -u INSTALL_ZSH_PINS bash "$installer" --pins 2>&1)
status=$?
set -e
check "--pins exits 0" "$(is "$status" 0)"
check "and prints that file's digest" "$(is "$out" "pins=$(digest_of "$script_dir/packages.txt")")"
origin repository-pins
rm -- "$root/ports/"* "$root/librarian/"*
rows=0
while read -r -u 3 name digest; do
  [[ -n $name && $name != '#'* ]] || continue
  rows=$((rows + 1))
  pins="$work/repository-row-$rows.txt"
  printf '%s %s\n' "$name" "$digest" > "$pins"
  run "$work/dest/repository-row-$rows"
  check "row $rows ($name) is a <file> <sha256> row" \
    "$(is "$(contains "$err" 'not a <file> <sha256> row')" false)"
  check "and a fetch of it asks ports, then Launchpad, for that file" \
    "$(is "$(asked_for "/ports/$name")$(asked_for "/launchpad/$name")" truetrue)"
done 3< "$script_dir/packages.txt"
check "it pins two packages" "$(is "$rows" 2)"

summary "install-zsh's install.sh"
