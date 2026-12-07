#!/usr/bin/env bash
# c-mise's six fault cases of the lint job's mise install, each in a `mise-faults` job of its own
# on a fresh ubuntu-24.04 runner, with a HOME of its own (so its own mise data, state and trust
# store), no mise on PATH, and the tool-fallback jobs' shape around the REAL
# .github/actions/install-mise of H with `tools: locked`: the rig's stand-in curl
# (`ci-tools-proof.sh shorten-ladder`) and its fault in front of github.com
# (`ci-tools-proof.sh start-fault`, checked by `probe github.com`), with this case's own stand-in
# curl first on PATH ahead of the rig's, since jdx/mise-action downloads mise with the `curl` it
# finds on PATH. mise's own HTTP client reaches this proof's origin through the rig's seam:
# CI_TOOLS_GITHUB_BASE, which install-mise turns into MISE_URL_REPLACEMENTS.
#
#   mise-faults.sh precheck                  no mise on PATH, and mise's data directory, download
#                                            cache, state and config empty: at the job's start and
#                                            again as the step before the install
#   mise-faults.sh stage                     the real bytes, fetched and checked before the fault
#   mise-faults.sh standins <case>           this case's stand-in curl (and tar) and origin plan
#   mise-faults.sh unwritable                case unwritable: the action's bin directory read-only
#   mise-faults.sh judge <case> <outcome>    the case read from its logs and the state it left
#
# The cases (verification c-mise (1) to (6)):
#   refuse                (1) the stand-in refuses every connection to github.com, the seam unset
#   malformed             (2) the origin serves zero bytes of the right size for mise's archive and
#                             for the bare binary
#   unwritable            (3) the origin serves the pinned bytes; $HOME/.local/share/mise/bin is
#                             not writable
#   unpack                (4) the origin serves the pinned bytes; a stand-in tar refuses to unpack
#                             mise's archive (exit 2) and passes every other call to the real tar
#   tool-refused          (5) mise from its primary; golangci-lint's release asset gets no answer
#   (6) shellcheck-first-get: mise from its primary; ShellCheck's archive answers HEAD as
#                             normal, its first GET with the last byte changed and every later
#                             GET whole
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/proof-pr7766/lib.sh
. "$here/lib.sh"

: "${PROOF_H:?}"
origin_dir=$RUNNER_TEMP/pr7766-origin
payload=$origin_dir/payload
standin=$RUNNER_TEMP/pr7766-curl
tar_standin=$RUNNER_TEMP/pr7766-tar
rig_curl=$RUNNER_TEMP/ci-tools-proof/bin/curl
fault_log=$RUNNER_TEMP/ci-tools-proof/fault.log
VERSION=2026.12.4

machine_rows() {
  case $(uname -m) in
    x86_64) ROW=mise GL=golangci-lint SC=shellcheck AL=actionlint CF=conftest ARCH=x64 ;;
    *) echo "::error::the mise-faults cases run on x86_64 runners, where the tool-fallback job runs"; exit 1 ;;
  esac
}

asset_name() { # asset_name <row>: the file name of the row's primary
  local primary
  primary=$(ci_tools_field "$1" primary)
  printf '%s\n' "${primary##*/}"
}

asset_re() { # asset_re <row>: the row's file name as an ERE that ends a path, a space after it
  printf '/%s ' "$(asset_name "$1" | sed 's/\./\\./g')"
}

# tool_order: the x64 tool rows in the order H's install-mise installs them, read from the
# `tool_rows` output its first step writes.
tool_order() {
  local line token order=""
  line=$(grep -F "printf 'tool_rows=%s" .github/actions/install-mise/action.yml)
  for token in $(printf '%s\n' "$line" | grep -o '\$[a-z]*_row'); do
    case $token in
      '$golangci_row') order="$order $GL" ;;
      '$shellcheck_row') order="$order $SC" ;;
      '$actionlint_row') order="$order $AL" ;;
      '$conftest_row') order="$order $CF" ;;
      *) echo "::error::install-mise's tool_rows names $token, which this proof does not know" >&2; return 1 ;;
    esac
  done
  [ "$(printf '%s\n' $order | wc -l | tr -d ' ')" = 4 ] || { echo "::error::install-mise's tool_rows holds$order, not four tools" >&2; return 1; }
  printf '%s\n' "${order# }"
}

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
machine_rows

case ${1:?a phase} in
  precheck)
    if command -v mise >/dev/null 2>&1; then
      echo "::error::mise is on PATH at $(command -v mise) before the case; every case starts with none"
      exit 1
    fi
    # Each directory as mise resolves it: its own variable, then the XDG one, then HOME's. Every
    # case starts with nothing in any of them, its download cache among them, so the bytes each
    # tool installs from are the ones this case's requests fetched. An empty directory is
    # allowed: the unwritable case makes the action's bin directory, with nothing in it.
    for dir in "${MISE_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/mise}" \
      "${MISE_CACHE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/mise}" \
      "${MISE_STATE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/mise}" \
      "${MISE_CONFIG_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/mise}"; do
      case $dir in
        / | /mise) echo "::error::a mise directory resolves to $dir, which this case does not read as mise's own"; exit 1 ;;
      esac
      if [ -e "$dir" ] && [ -n "$(find "$dir" ! -type d -print -quit)" ]; then
        echo "::error::$dir holds $(find "$dir" ! -type d -print -quit) before the install; every case starts with mise's data, download cache, state and config empty"
        exit 1
      fi
      echo "empty: $dir"
    done
    echo "HOME=$HOME; no mise on PATH"
    ;;

  stage)
    mkdir -p "$payload"
    # The bare binary and the four tool tarballs through ci_tools_fetch, each held to its row.
    for row in "$ROW" "$GL" "$SC" "$AL" "$CF"; do
      ci_tools_fetch "$row" "$payload/$(asset_name "$row")"
    done
    # The archives jdx/mise-action fetches: .tar.zst where zstd and tar --zstd work, else .tar.gz.
    # No row pins them, so each is held to the row's digest by the binary it unpacks to, which is
    # the check the action itself makes with its `sha256` input.
    want=$(ci_tools_digest "$ROW")
    for ext in tar.gz tar.zst; do
      name=mise-v$VERSION-linux-$ARCH.$ext
      [ "$ext" = tar.gz ] || { zstd --version >/dev/null 2>&1 && tar --zstd --version >/dev/null 2>&1; } || continue
      curl -fsSL --retry 5 --retry-all-errors -o "$payload/$name" "https://github.com/jdx/mise/releases/download/v$VERSION/$name"
      unpack=$(mktemp -d "$RUNNER_TEMP/pr7766-unpack.XXXXXX")
      case $ext in
        tar.zst) tar --zstd -xf "$payload/$name" -C "$unpack" ;;
        tar.gz) tar -xzf "$payload/$name" -C "$unpack" ;;
      esac
      got=$(sha256sum "$unpack/mise/bin/mise" | cut -d' ' -f1)
      [ "$got" = "$want" ] || { echo "::error::$name unpacks to sha256 $got, not the $ROW row's $want"; exit 1; }
      rm -rf "$unpack"
    done
    (cd "$payload" && sha256sum -- * | tee "$origin_dir/staged.sha256")
    : >"$origin_dir/origin.log"
    printf '{}\n' >"$origin_dir/plan.json"
    python3 "$here/origin.py" "$payload" "$origin_dir/plan.json" "$origin_dir/origin.log" "$origin_dir/port" \
      >"$origin_dir/origin.stderr" 2>&1 &
    for _ in $(seq 300); do [ -s "$origin_dir/port" ] && break; sleep 0.1; done
    [ -s "$origin_dir/port" ]
    echo "github=http://127.0.0.1:$(cat "$origin_dir/port")/github" >>"$GITHUB_OUTPUT"
    ;;

  standins)
    case_name=${2:?the case}
    port=$(cat "$origin_dir/port")
    base=http://127.0.0.1:$port/github
    archive_zst=mise-v$VERSION-linux-$ARCH.tar.zst
    archive_gz=mise-v$VERSION-linux-$ARCH.tar.gz
    bare=$(asset_name "$ROW")
    case $case_name in
      refuse) mode=refuse plan='{}' ;;
      malformed) mode=rewrite plan=$(jq -cn --arg a "$archive_zst" --arg b "$archive_gz" --arg c "$bare" '{($a): "zeros", ($b): "zeros", ($c): "zeros"}') ;;
      unwritable | unpack) mode=rewrite plan='{}' ;;
      tool-refused) mode=rewrite plan=$(jq -cn --arg a "$(asset_name "$GL")" '{($a): "abort"}') ;;
      shellcheck-first-get) mode=rewrite plan=$(jq -cn --arg a "$(asset_name "$SC")" '{($a): "flip-first-get"}') ;;
      *) echo "::error::unknown case $case_name"; exit 1 ;;
    esac
    printf '%s\n' "$plan" >"$origin_dir/plan.json"
    [ -x "$rig_curl" ] || { echo "::error::the rig's stand-in curl is not at $rig_curl; run ci-tools-proof.sh shorten-ladder first"; exit 1; }
    mkdir -p "$standin"
    : >"$standin/calls.log"
    # The stand-in: one line per call (its decision, the method and the URL without its query),
    # then the rig's stand-in curl with the arguments it was handed, the URL rewritten where the
    # case says. Only a URL is logged, never another argument: ci-tools.sh hands curl headers.
    cat >"$standin/curl" <<SH
#!/usr/bin/env bash
mode=$mode
base=$base
log=$standin/calls.log
next=$rig_curl
SH
    cat >>"$standin/curl" <<'SH'
method=GET
url=""
previous=""
for argument in "$@"; do
  case $argument in
    -I | --head) method=HEAD ;;
    http://* | https://*) url=$argument ;;
  esac
  if [ "$previous" = -X ] || [ "$previous" = --request ]; then method=$argument; fi
  previous=$argument
done
shown=${url%%\?*}
if [ "$mode" = refuse ]; then
  case $url in
    https://github.com/*)
      echo "$(date +%s) refused $method $shown" >>"$log"
      echo "curl: (7) Failed to connect to github.com port 443 after 0 ms: Couldn't connect to server" >&2
      exit 7
      ;;
  esac
fi
if [ "$mode" = rewrite ]; then
  case $url in
    https://github.com/jdx/mise/releases/download/*)
      rewritten=$base/${url#https://github.com/}
      echo "$(date +%s) rewrote $method $shown -> ${rewritten%%\?*}" >>"$log"
      arguments=()
      for argument in "$@"; do
        if [ "$argument" = "$url" ]; then arguments+=("$rewritten"); else arguments+=("$argument"); fi
      done
      exec "$next" "${arguments[@]}"
      ;;
  esac
fi
echo "$(date +%s) passed $method $shown" >>"$log"
exec "$next" "$@"
SH
    chmod +x "$standin/curl"
    echo "$standin" >>"$GITHUB_PATH"
    if [ "$case_name" = unpack ]; then
      mkdir -p "$tar_standin"
      : >"$tar_standin/calls.log"
      real_tar=$(command -v tar)
      cat >"$tar_standin/tar" <<SH
#!/usr/bin/env bash
# The stand-in tar of case unpack: it refuses to unpack mise's release archive, as an unpack that
# fails in the action's own step would, and passes every other call to the real tar.
for argument in "\$@"; do
  case \$argument in
    */mise-v$VERSION-linux-*.tar.zst | */mise-v$VERSION-linux-*.tar.gz)
      echo "refused \$*" >>"$tar_standin/calls.log"
      echo "tar: the pr7766 stand-in refuses to unpack \${argument##*/}" >&2
      exit 2
      ;;
  esac
done
echo "passed \$*" >>"$tar_standin/calls.log"
exec $real_tar "\$@"
SH
      chmod +x "$tar_standin/tar"
      echo "$tar_standin" >>"$GITHUB_PATH"
    fi
    echo "case $case_name: stand-in curl mode $mode, origin plan $plan"
    ;;

  unwritable)
    mkdir -p "$HOME/.local/share/mise/bin"
    chmod 0555 "$HOME/.local/share/mise/bin"
    if touch "$HOME/.local/share/mise/bin/probe" 2>/dev/null; then
      echo "::error::$HOME/.local/share/mise/bin is still writable"
      exit 1
    fi
    echo "$HOME/.local/share/mise/bin is read-only (mode $(stat -c %a "$HOME/.local/share/mise/bin"))"
    ;;

  judge)
    case_name=${2:?the case}
    outcome=${3:?the outcome of the install step}
    proof_init "mise-faults-$case_name"
    log_dir=$PROOF_OUT/logs
    mkdir -p "$log_dir"
    cp "$origin_dir/origin.log" "$origin_dir/plan.json" "$origin_dir/staged.sha256" "$standin/calls.log" "$log_dir/" 2>/dev/null || true
    [ ! -f "$fault_log" ] || cp "$fault_log" "$log_dir/fault.log"
    [ ! -f "$RUNNER_TEMP/ci-tools-proof/curl.log" ] || cp "$RUNNER_TEMP/ci-tools-proof/curl.log" "$log_dir/rig-curl.log"
    [ ! -f "$tar_standin/calls.log" ] || cp "$tar_standin/calls.log" "$log_dir/tar-calls.log"
    origin_log=$origin_dir/origin.log
    calls=$standin/calls.log
    bin=$HOME/.local/share/mise/bin/mise
    digest=$(ci_tools_digest "$ROW")
    record HOME "$HOME"
    record "install step outcome" "$outcome"

    count() { # count <file> <ERE>
      grep -c -E -- "$2" "$1" 2>/dev/null || true
    }
    expect_count() { # expect_count <what> <file> <ERE> <n>
      local got
      got=$(count "$2" "$3")
      if [ "$got" = "$4" ]; then assertion true "$1: $4"; else assertion false "$1: $4 (observed $got)"; fi
    }
    mise_path=/jdx/mise/releases/download/v$VERSION/mise-v$VERSION-linux-$ARCH
    archive_re="(${mise_path//./\\.}\\.tar\\.(zst|gz))"
    ghcr_re=' https://(ghcr\.io|pkg-containers\.githubusercontent\.com)/'
    gl_re=$(asset_re "$GL")
    sc_re=$(asset_re "$SC")
    order=$(tool_order)
    record "install-mise's tool order" "$order"

    case_begin "$case_name" c-mise "c-mise case $case_name through the real install-mise of H"
    observe -- bash -c 'cat "$1"; echo "--- origin:"; cat "$2"; echo "--- fault:"; cat "$3" 2>/dev/null || true' sh "$calls" "$origin_log" "$fault_log"
    case $case_name in
      refuse)
        expect_true "the install succeeded" test "$outcome" = success
        expect_count "the action's six attempts at mise's archive, each refused by the stand-in" "$calls" "refused GET https://github\.com$archive_re\$" 6
        expect_count "ci_tools_fetch of the mise row's primary, refused by the stand-in" "$calls" "refused GET https://github\.com${mise_path//./\\.}\$" 1
        expect_count "the copy of the mise row's blob read from the package" "$calls" "passed GET https://ghcr\.io/v2/.*/blobs/sha256:$digest\$" 1
        expect_count "the origin served nothing (the seam is unset in this case)" "$origin_log" '.' 0
        ;;
      malformed)
        expect_true "the install failed" test "$outcome" = failure
        expect_count "the action's one GET of its archive, served as zero bytes" "$origin_log" "^GET /github$archive_re status=200 .*served=zeros\$" 1
        expect_count "ci_tools_fetch's one GET of the bare binary, served as zero bytes" "$origin_log" "^GET /github${mise_path//./\\.} status=200 .*served=zeros\$" 1
        expect_count "no request to the second source" "$calls" "$ghcr_re" 0
        ;;
      unwritable)
        expect_true "the install failed" test "$outcome" = failure
        expect_count "the action's one GET of its archive, the pinned bytes" "$origin_log" "^GET /github$archive_re status=200 .*served=whole\$" 1
        expect_count "ci_tools_fetch's one GET of the bare binary, the pinned bytes" "$origin_log" "^GET /github${mise_path//./\\.} status=200 .*served=whole\$" 1
        expect_count "no request to the second source" "$calls" "$ghcr_re" 0
        ;;
      unpack)
        expect_true "the install succeeded" test "$outcome" = success
        expect_count "the stand-in tar refused the action's unpack once" "$tar_standin/calls.log" '^refused ' 1
        expect_count "the action's one GET of its archive, the pinned bytes" "$origin_log" "^GET /github$archive_re status=200 .*served=whole\$" 1
        expect_count "ci_tools_fetch's one GET of the bare binary, the pinned bytes" "$origin_log" "^GET /github${mise_path//./\\.} status=200 .*served=whole\$" 1
        for row in $order; do
          expect_count "$row from its primary, one GET of the pinned bytes" "$origin_log" "^GET [^ ]*$(asset_re "$row").*status=200 .*served=whole\$" 1
        done
        expect_count "no request to the second source" "$calls" "$ghcr_re" 0
        ;;
      tool-refused)
        expect_true "the install succeeded" test "$outcome" = success
        expect_count "the action's one GET of its archive" "$origin_log" "^GET /github$archive_re status=200 .*served=whole\$" 1
        expect_count "no fallback fetch of mise, which the action installed" "$origin_log" "^GET /github${mise_path//./\\.} " 0
        expect_true "golangci-lint's release asset got no answer at least once" grep -q -E "^(GET|HEAD) [^ ]*$gl_re.*served=aborted\$" "$origin_log"
        expect_count "no answered GET of golangci-lint's release asset" "$origin_log" "^GET [^ ]*$gl_re.*status=200" 0
        expect_count "golangci-lint's copy read from the package" "$calls" "passed GET https://ghcr\.io/v2/.*/blobs/sha256:$(ci_tools_digest "$GL")\$" 1
        for row in $order; do
          [ "$row" != "$GL" ] || continue
          # Which source served each tool is read here, from the origin's record of requests,
          # not from install-mise's success line, which names no single source.
          expect_count "$row from its primary, by the origin's record: one GET of the pinned bytes" "$origin_log" "^GET [^ ]*$(asset_re "$row").*status=200 .*served=whole\$" 1
          expect_count "no copy of $row read" "$calls" "passed GET https://ghcr\.io/v2/.*/blobs/sha256:$(ci_tools_digest "$row")\$" 0
        done
        ;;
      shellcheck-first-get)
        expect_true "the install failed" test "$outcome" = failure
        before=yes
        for row in $order; do
          if [ "$row" = "$SC" ]; then
            before=no
            expect_count "exactly one GET of ShellCheck's archive body" "$origin_log" "^GET [^ ]*$sc_re" 1
            expect_count "that one GET served the changed byte" "$origin_log" "^GET [^ ]*$sc_re.*served=flipped\$" 1
          elif [ "$before" = yes ]; then
            expect_count "$row, installed before ShellCheck, from its primary" "$origin_log" "^GET [^ ]*$(asset_re "$row").*status=200 .*served=whole\$" 1
          else
            expect_count "no GET of $row, which comes after ShellCheck's refusal" "$origin_log" "^GET [^ ]*$(asset_re "$row")" 0
          fi
        done
        expect_count "no request to the second source" "$calls" "$ghcr_re" 0
        record "ShellCheck HEAD requests" "$(count "$origin_log" "^HEAD [^ ]*$sc_re")"
        ;;
    esac
    record "origin requests by method" "$(awk '{print $1}' "$origin_log" | sort | uniq -c | tr '\n' ';')"
    record "fault log lines" "$( [ -f "$fault_log" ] && wc -l <"$fault_log" || echo 0)"
    record "stand-in curl calls" "$(wc -l <"$calls" | tr -d ' ')"
    case_end

    case_begin "$case_name-state" c-mise "what case $case_name left: mise's binary, the tools, mise.lock"
    observe -- bash -c 'ls -la "$(dirname "$1")" 2>&1; if [ -e "$1" ]; then sha256sum "$1"; "$1" --version; fi; git status --porcelain -- mise.lock' sh "$bin"
    expect_absent '^ ?M mise\.lock$'
    case $case_name in
      malformed | unwritable)
        expect_true "no mise binary is left at the action's bin path" test ! -e "$bin"
        ;;
      refuse | unpack | tool-refused | shellcheck-first-get)
        expect_true "the action's bin path holds the mise row's bytes" bash -c '[ "$(sha256sum "$1" | cut -d" " -f1)" = "$2" ]' sh "$bin" "$digest"
        expect_regex "^$VERSION linux-x64"
        ;;
    esac
    case_end

    if [ "$outcome" = success ]; then
      case_begin "$case_name-versions" c-mise "each tool of the case's install answers its pinned version"
      observe -- bash -c '
        export PATH="$HOME/.local/share/mise/bin:$PATH"
        mise x aqua:golangci/golangci-lint@2.15.0 -- golangci-lint version &&
        mise x aqua:koalaman/shellcheck@0.11.0 -- shellcheck --version &&
        mise x aqua:open-policy-agent/conftest@0.71.1 -- conftest --version &&
        mise x aqua:rhysd/actionlint@1.7.12 -- actionlint -version &&
        readlink -f "$(mise where aqua:golangci/golangci-lint@2.15.0)"'
      expect_exit 0
      expect_regex 'golangci-lint has version 2\.15\.0 '
      expect_line 'version: 0.11.0'
      expect_regex '^Conftest: 0\.71\.1'
      expect_regex '^v?1\.7\.12'
      [ "$case_name" != tool-refused ] || expect_regex "install-mise-$GL\\.[A-Za-z0-9]+/install\$"
      case_end
    fi
    if [ "$case_name" = shellcheck-first-get ]; then
      case_begin "$case_name-installed" c-mise "ShellCheck is not installed after its refusal, and golangci-lint is"
      observe -- bash -c 'export PATH="$HOME/.local/share/mise/bin:$PATH"; mise where aqua:golangci/golangci-lint@2.15.0; mise where aqua:koalaman/shellcheck@0.11.0'
      expect_exit 1
      expect_regex 'golangci-lint/2\.15\.0$'
      case_end
    fi
    proof_finish
    ;;

  *)
    echo "::error::unknown phase $1"
    exit 1
    ;;
esac
