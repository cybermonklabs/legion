#!/usr/bin/env bash
# c-mise's readings of the mise pin on a fresh ubuntu-24.04 runner at H, after install-mise of H
# with `tools: none` put mise 2026.12.4 alone on PATH:
#
#   - the mise rows of .github/ci-tools.yaml and the ARG pair of worker.Dockerfile, held to the
#     release's SHASUMS256.txt as `gpg --decrypt SHASUMS256.asc` gives it, with a good signature
#     from 24853EC9F655CE80B48E6C3A8B81C9D17413A06D, the key's fingerprint checked;
#   - `MISE_LOG_HTTP=1 mise install --locked` in empty mise directories, and each host it asked,
#     with a stand-in `go` first on PATH that records any call: no tool is built from a Go module,
#     so nothing asks proxy.golang.org or sum.golang.org;
#   - one checksum of a copy of mise.lock changed, installed under install-mise's
#     MISE_URL_REPLACEMENTS, then the unchanged lock under the same setting;
#   - `--at`, `--at-setup`, `--continue-on-error`, `--report-file` and `--affected` in a scratch
#     repository of two commits.
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/proof-pr7766/lib.sh
. "$here/lib.sh"

H=${PROOF_H:?}
proof_init mise-host
[ "$(git rev-parse HEAD)" = "$H" ] || { echo "::error::the checkout is not H"; exit 1; }
# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
VERSION=2026.12.4
FINGERPRINT=24853EC9F655CE80B48E6C3A8B81C9D17413A06D
record "mise --version" "$(mise --version)"

# fresh <name>: empty mise directories of their own, as variables.
fresh() {
  local dir=$RUNNER_TEMP/fresh-$1
  rm -rf "$dir"
  mkdir -p "$dir/data" "$dir/state" "$dir/cache" "$dir/config"
  printf 'MISE_DATA_DIR=%s MISE_STATE_DIR=%s MISE_CACHE_DIR=%s MISE_CONFIG_DIR=%s' \
    "$dir/data" "$dir/state" "$dir/cache" "$dir/config"
}

# The setting install-mise of H gives every mise call: api.github.com sent to a closed port.
REPLACEMENTS='{"regex:^https://api\\.github\\.com/": "http://127.0.0.1:9/"}'
grep -F -q 'replacements = {"regex:^https://api\\.github\\.com/": "http://127.0.0.1:9/"}' .github/actions/install-mise/action.yml

# --- the pin, its rows and the signed checksums --------------------------------------------
case_begin mise-rows c-mise "the mise rows and the Dockerfile's ARG pair: one version at or after 2026.11.3, one digest"
observe -- bash -c '
  . .github/scripts/ci-tools.sh
  for row in mise mise-aarch64; do printf "%s version=%s digest=%s\n" "$row" "$(ci_tools_field "$row" version)" "$(ci_tools_digest "$row")"; done
  grep -E "^ARG MISE_(VERSION|SHA256)=" packages/daemon/docker/worker.Dockerfile'
expect_exit 0
expect_line "mise version=$VERSION digest=$(ci_tools_digest mise)"
expect_line "mise-aarch64 version=$VERSION digest=$(ci_tools_digest mise-aarch64)"
expect_line "ARG MISE_VERSION=v$VERSION"
expect_line "ARG MISE_SHA256=$(ci_tools_digest mise)"
expect_true "$VERSION is at or after 2026.11.3" bash -c '[ "$(printf "2026.11.3\n%s\n" "$1" | sort -V | head -n 1)" = 2026.11.3 ]' sh "$VERSION"
case_end

gnupg=$RUNNER_TEMP/pr7766-gnupg
rm -rf "$gnupg"
mkdir -m 700 "$gnupg"
curl -fsSL --retry 5 --retry-all-errors -o "$gnupg/gpg-key.pub" https://mise.jdx.dev/gpg-key.pub
curl -fsSL --retry 5 --retry-all-errors -o "$gnupg/SHASUMS256.asc" "https://github.com/jdx/mise/releases/download/v$VERSION/SHASUMS256.asc"
gpg --homedir "$gnupg" --batch --quiet --import "$gnupg/gpg-key.pub"
case_begin gpg-fingerprint c-mise "the imported release key is 24853EC9F655CE80B48E6C3A8B81C9D17413A06D"
observe -- gpg --homedir "$gnupg" --batch --with-colons --fingerprint
expect_exit 0
expect_regex "^fpr:+$FINGERPRINT:"
case_end
case_begin gpg-decrypt c-mise "gpg --decrypt SHASUMS256.asc: a good signature from the release key, and the signed text's digests"
observe -- bash -c 'gpg --homedir "$1" --batch --status-fd 1 --output "$1/SHASUMS256.txt" --decrypt "$1/SHASUMS256.asc"; status=$?; echo "--- the signed text:"; cat "$1/SHASUMS256.txt"; exit "$status"' sh "$gnupg"
expect_exit 0
expect_regex "^\\[GNUPG:\\] GOODSIG "
expect_regex "^\\[GNUPG:\\] VALIDSIG .*$FINGERPRINT"
for pair in "linux-x64 $(ci_tools_digest mise)" "linux-arm64 $(ci_tools_digest mise-aarch64)" \
  "macos-arm64 ${MISE_MACOS_ARM64_SHA256:?}" "macos-x64 ${MISE_MACOS_X64_SHA256:?}"; do
  set -- $pair
  expect_regex "^$2 +(\\./)?mise-v$VERSION-$1\$"
done
case_end
cp "$gnupg/SHASUMS256.txt" "$PROOF_OUT/SHASUMS256.txt" 2>/dev/null || true

# --- the install's hosts ---------------------------------------------------------------------
hosts() { grep -o -E '^(GET|HEAD|POST|PUT) https?://[^/ ]+' "$1" | awk '{print $2}' | sort -u | tr '\n' ' ' || true; }

hosts_env=$(fresh hosts)
no_go=$RUNNER_TEMP/no-go
mkdir -p "$no_go"
: >"$no_go/calls"
printf '#!/bin/sh\necho "go $*" >> %s/calls\nexit 1\n' "$no_go" >"$no_go/go"
chmod +x "$no_go/go"
case_begin install-hosts c-mise "MISE_LOG_HTTP=1 mise install --locked in empty mise directories asks no api.github.com and builds nothing with Go"
# shellcheck disable=SC2086 # the fresh directories, one variable each
observe -- env $hosts_env PATH="$no_go:$PATH" MISE_LOG_HTTP=1 mise install --locked
expect_exit 0
expect_regex '^GET https://github\.com/golangci/golangci-lint/releases/download/v2\.15\.0/'
expect_regex '^GET https://github\.com/koalaman/shellcheck/releases/download/v0\.11\.0/'
expect_regex '^GET https://github\.com/rhysd/actionlint/releases/download/v1\.7\.12/actionlint_1\.7\.12_linux_amd64\.tar\.gz'
expect_regex '^GET https://github\.com/open-policy-agent/conftest/releases/download/v0\.71\.1/'
expect_absent '^(GET|HEAD|POST|PUT) https://api\.github\.com/'
expect_absent '^(GET|HEAD|POST|PUT) https://(proxy|sum)\.golang\.org/'
expect_true "no go command ran, so nothing asked proxy.golang.org or sum.golang.org" test ! -s "$no_go/calls"
record "hosts of mise install --locked" "$(hosts "$CASE_LOG")"
case_end
case_begin install-hosts-versions c-pins "on linux-x64 each tool of that install prints its pinned version, and mise.lock is unchanged"
# shellcheck disable=SC2086
observe -- env $hosts_env bash -c '
  mise x aqua:golangci/golangci-lint@2.15.0 -- golangci-lint version &&
  mise x aqua:koalaman/shellcheck@0.11.0 -- shellcheck --version &&
  mise x aqua:rhysd/actionlint@1.7.12 -- actionlint -version &&
  mise x aqua:open-policy-agent/conftest@0.71.1 -- conftest --version &&
  git status --porcelain -- mise.lock'
expect_exit 0
expect_regex 'golangci-lint has version 2\.15\.0 '
expect_line 'version: 0.11.0'
expect_regex '^v?1\.7\.12'
expect_regex '^Conftest: 0\.71\.1'
expect_absent 'mise\.lock$'
case_end

# --- a changed checksum, then the unchanged lock, under install-mise's setting ---------------
real=$(ci_tools_digest golangci-lint)
changed=${real%?}$(printf '%s' "${real: -1}" | tr '0-9a-f' '1-9a-f0')
python3 - "$real" "$changed" <<'PY'
import sys
real, changed = sys.argv[1:]
text = open("mise.lock").read()
old = f'checksum = "sha256:{real}"'
assert text.count(old) == 1, text.count(old)
open("mise.lock", "w").write(text.replace(old, f'checksum = "sha256:{changed}"'))
PY
case_begin changed-checksum c-mise "a copy of mise.lock with golangci-lint's checksum changed fails with mise's own Checksum mismatch, reaching no api.github.com"
# shellcheck disable=SC2046
observe -- env $(fresh changed) MISE_LOG_HTTP=1 MISE_URL_REPLACEMENTS="$REPLACEMENTS" mise install --locked
expect_exit 1
expect_line 'Checksum mismatch for file'
expect_line 'golangci-lint-2.15.0-linux-amd64.tar.gz'
expect_line_all 'Expected:' "$changed"
expect_line_all 'Actual:' "$real"
expect_absent '^(GET|HEAD|POST|PUT) https://api\.github\.com/[^ ]* [0-9]{3}'
record "where the release lookup went" "$(grep -E 'mise-versions\.jdx\.dev|127\.0\.0\.1:9|api\.github\.com' "$CASE_LOG" | tr '\n' ';')"
case_end
git checkout -q -- mise.lock
case_begin unchanged-checksum c-mise "the same install with the unchanged mise.lock passes under the same setting"
# shellcheck disable=SC2046
observe -- env $(fresh unchanged) MISE_LOG_HTTP=1 MISE_URL_REPLACEMENTS="$REPLACEMENTS" mise install --locked
expect_exit 0
expect_absent '^(GET|HEAD|POST|PUT) https://api\.github\.com/[^ ]* [0-9]{3}'
case_end

# --- the mise features, in a scratch repository of two commits ------------------------------
mini=$RUNNER_TEMP/mise-mini
rm -rf "$mini"
mkdir -p "$mini"
cat >"$mini/mise.toml" <<'TOML'
[tasks.t-fails]
run = "if test -f fails-here; then exit 1; fi; echo t-fails-passed"
[tasks.t-content]
depends = ["t-fails"]
run = "cat content.txt"
[tasks.t-prepared]
depends = ["t-content"]
run = "test -f prepared && echo t-prepared-found-prepared"
[tasks.t-src-a]
run = "echo t-src-a-ran"
sources = ["a.txt"]
outputs = []
[tasks.t-src-b]
run = "echo t-src-b-ran"
sources = ["b.txt"]
outputs = []
TOML
(
  cd "$mini"
  git init -q -b main
  echo earlier >content.txt
  touch fails-here
  echo a1 >a.txt
  echo b1 >b.txt
  printf 'prepared\nat.json\n' >.gitignore
  git add -A
  gcommit -m "the earlier commit: t-fails fails here"
  git rm -q fails-here
  echo later >content.txt
  git add -A
  gcommit -m "the later commit"
)
mini_mise() { (cd "$mini" && env MISE_TRUSTED_CONFIG_PATHS="$mini" MISE_YES=1 mise "$@"); }

case_begin at-setup-coe c-mise "mise run --at HEAD~1 --at-setup 'touch prepared' --continue-on-error t-prepared runs the three tasks in order at the earlier commit"
observe -- mini_mise run --at HEAD~1 --at-setup 'touch prepared' --continue-on-error t-prepared
expect_exit 1
expect_line 'mise running at HEAD~1'
expect_true "t-fails, then t-content, then t-prepared started, in that order" awk '
  /^\[t-fails\] \$ / && !a {a = NR} /^\[t-content\] \$ / && !b {b = NR} /^\[t-prepared\] \$ / && !c {c = NR}
  END {exit !(a && b && c && a < b && b < c)}' "$CASE_LOG"
expect_regex '^earlier$'
expect_absent '^later$'
expect_line 't-prepared-found-prepared'
expect_line 'ERROR 1 task(s) failed:'
expect_line '[t-fails] exited with status 1'
case_end
case_begin at-no-setup c-mise "the same run without --at-setup fails t-prepared"
observe -- mini_mise run --at HEAD~1 --continue-on-error t-prepared
expect_exit 1
expect_line 'ERROR 2 task(s) failed:'
expect_line '[t-fails] exited with status 1'
expect_line '[t-prepared] exited with status 1'
case_end
case_begin at-no-coe c-mise "the same run without --continue-on-error runs neither t-content nor t-prepared"
observe -- mini_mise run --at HEAD~1 --at-setup 'touch prepared' t-prepared
expect_exit 1
expect_task_ran t-fails
expect_absent '^\[t-content\] \$ '
expect_absent '^\[t-prepared\] \$ '
case_end
case_begin at-report-file c-mise "the --at run with --report-file at.json, whose document is recorded as it is"
observe -- mini_mise run --at HEAD~1 --at-setup 'touch prepared' --continue-on-error --report-file at.json t-prepared
expect_exit 1
cp "$mini/at.json" "$CASE_DIR/at.json" 2>/dev/null || echo "at.json was not written" >"$CASE_DIR/at.json"
record "at.json" "$(cat "$CASE_DIR/at.json")"
expect_line '[t-fails] exited with status 1'
case_end
(cd "$mini" && echo a2 >a.txt && git add -A && gcommit -m "a.txt changed")
case_begin affected c-mise "--affected selects only the t-src task whose source changed"
# mise's ci_head (src/task/workspace/git.rs) uses GITHUB_SHA under GITHUB_ACTIONS; a contributor
# selects from the miniature repository's HEAD instead of the workflow's merge commit.
observe --cwd "$mini" -- env -u GITHUB_ACTIONS MISE_TRUSTED_CONFIG_PATHS="$mini" MISE_YES=1 mise \
  run --affected --affected-explain --dry-run 't-src-*'
expect_exit 0
expect_line 'changed source: a.txt'
expect_true "t-src-a is affected and t-src-b is not" awk '
  /^Affected tasks/ {s = "a"; next} /^Unaffected tasks:/ {s = "u"; next}
  s == "a" && $1 == "t-src-a" {a = 1} s == "a" && $1 == "t-src-b" {bad = 1} s == "u" && $1 == "t-src-b" {b = 1}
  END {exit !(a && b && !bad)}' "$CASE_LOG"
case_end

proof_finish
