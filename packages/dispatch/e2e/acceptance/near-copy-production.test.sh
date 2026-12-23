#!/usr/bin/env bash
# The test of near-copy-production.sh: each case runs the look with a stand-in `dispatch` first on
# PATH, which answers `dispatch projects` and each page of `GET /api/v1/near-copy-checks` from the
# case's own directory and reaches nothing past the host, and holds the look's exact stdout and
# exit code.
#
# Usage: bash packages/dispatch/e2e/acceptance/near-copy-production.test.sh

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly look="$here/near-copy-production.sh"
scratch="$(mktemp -d)"
readonly scratch
trap 'rm -rf "$scratch"' EXIT
# The look runs under env -i, with no HOME, where a version manager's shim of jq finds no version
# and exits before jq runs: each case's PATH carries jq itself, read here while HOME is still the
# caller's.
# shellcheck source-path=SCRIPTDIR source=../../../../scripts/e2e/lib/host-tools.sh
. "$here/../../../../scripts/e2e/lib/host-tools.sh"
host_bin=$(host_tools "$scratch/host-bin" jq) ||
  { echo "near-copy-production.test.sh: no jq of its own to give the look; host_tools said why above" >&2; exit 1; }
readonly host_bin
readonly window='from=2026-12-12T00:00:00Z to=2026-12-13T00:00:00Z'
failed=0

# The stand-in: `dispatch projects` prints $STAND_IN/projects; `dispatch api --path <path>` prints
# $STAND_IN/<project>.<after or first>.json, or fails where that file is absent, and records each
# path it was asked for in $STAND_IN/paths.
mkdir -p "$scratch/bin"
cat >"$scratch/bin/dispatch" <<'STAND_IN'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  projects) cat "$STAND_IN/projects" ;;
  api)
    [[ "$2" == --path ]] || exit 64
    printf '%s\n' "$3" >>"$STAND_IN/paths"
    [[ "$3" =~ ^/api/v1/near-copy-checks\?project=([A-Z0-9]+)\&from=2026-12-12T00%3A00%3A00Z\&to=2026-12-13T00%3A00%3A00Z\&limit=500(\&after=([a-z0-9-]+))?$ ]] ||
      { echo "unexpected path $3" >&2; exit 64; }
    page="$STAND_IN/${BASH_REMATCH[1]}.${BASH_REMATCH[3]:-first}.json"
    [[ -f "$page" ]] || { echo "HTTP 403: FORBIDDEN" >&2; exit 1; }
    cat "$page"
    ;;
  *) exit 64 ;;
esac
STAND_IN
chmod +x "$scratch/bin/dispatch"

# production NAME: makes the directory of a case, $scratch/NAME, whose projects are A and B.
production() {
  mkdir -p "$scratch/$1"
  printf 'A Project A\nB Project B: a name with words\n' >"$scratch/$1/projects"
}

# check READ_MS REASON: one check as the route answers it.
check() { printf '{"project":"A","outcome":"not_made","reason":%s,"read_ms":%s,"read_stage":"score"}' "$2" "$1"; }

# case_ NAME DIR WANT-EXIT WANT-STDOUT [VAR=VALUE...]: runs the look against the stand-in of DIR.
case_() {
  local name="$1" dir="$2" want_code="$3" want="$4" code=0
  shift 4
  env -i PATH="$scratch/bin:$host_bin:$PATH" TMPDIR="$scratch" STAND_IN="$scratch/$dir" \
    FROM=2026-12-12T00:00:00Z TO=2026-12-13T00:00:00Z "$@" bash "$look" \
    >"$scratch/out" 2>"$scratch/err" || code=$?
  if [[ "$code" == "$want_code" && "$(<"$scratch/out")" == "$want" ]]; then
    printf 'PASS: %s\n' "$name"
    return
  fi
  failed=1
  printf 'FAIL: %s: exit %s, want %s\n  stdout:\n%s\n  want:\n%s\n  stderr:\n%s\n' "$name" "$code" \
    "$want_code" "$(<"$scratch/out")" "$want" "$(<"$scratch/err")"
}

# Two pages of A, the second after its first's last check, one check that stopped at the bound
# and one with no read_ms; B holds no check.
production paged
printf '{"checks":[%s,%s,%s],"next_after":"c3"}' "$(check 10 null)" "$(check 20 '"no_candidate"')" \
  "$(check 2000 '"bound"')" >"$scratch/paged/A.first.json"
printf '{"checks":[%s,%s]}' "$(check 30 null)" "$(check null null)" >"$scratch/paged/A.c3.json"
printf '{"checks":[]}' >"$scratch/paged/B.first.json"
case_ "every page of every project; a bound share over 0.5% is OVER" paged 1 \
  "project=A n=5 timed=4 read_ms_p50=20 read_ms_p95=2000 bound=20.0%
project=B n=0 timed=0 read_ms_p50=- read_ms_p95=- bound=-
all $window projects=2 n=5 timed=4 read_ms_p50=20 read_ms_p95=2000 bound=20.0% verdict=OVER" MIN_N=5

production fast
printf '{"checks":[%s,%s,%s]}' "$(check 10 null)" "$(check 20 null)" "$(check 30 null)" \
  >"$scratch/fast/A.first.json"
printf '{"checks":[],"next_after":null}' >"$scratch/fast/B.first.json"
case_ "a p95 at READ_P95 and no bound passes" fast 0 \
  "project=A n=3 timed=3 read_ms_p50=20 read_ms_p95=30 bound=0.0%
project=B n=0 timed=0 read_ms_p50=- read_ms_p95=- bound=-
all $window projects=2 n=3 timed=3 read_ms_p50=20 read_ms_p95=30 bound=0.0% verdict=PASS" READ_P95=30 MIN_N=3
case_ "a p95 over READ_P95 is OVER" fast 1 \
  "project=A n=3 timed=3 read_ms_p50=20 read_ms_p95=30 bound=0.0%
project=B n=0 timed=0 read_ms_p50=- read_ms_p95=- bound=-
all $window projects=2 n=3 timed=3 read_ms_p50=20 read_ms_p95=30 bound=0.0% verdict=OVER" READ_P95=29 MIN_N=3
case_ "fewer checks than MIN_N: UNKNOWN, never PASS" fast 2 \
  "project=A n=3 timed=3 read_ms_p50=20 read_ms_p95=30 bound=0.0%
project=B n=0 timed=0 read_ms_p50=- read_ms_p95=- bound=-
all $window projects=2 n=3 timed=3 read_ms_p50=20 read_ms_p95=30 bound=0.0% verdict=UNKNOWN: 3 checks, fewer than 200" READ_P95=30

# bounded NAME BOUND: a case of 200 checks of A, BOUND of them stopped at the gate's 2 s bound and
# the rest read in 10 ms, so the p95 (the 190th) is 10 ms whatever the bound share.
bounded() {
  local i checks=''
  production "$1"
  for ((i = 1; i <= 200; i++)); do
    if ((i <= $2)); then checks+="$(check 2000 '"bound"'),"; else checks+="$(check 10 null),"; fi
  done
  printf '{"checks":[%s]}' "${checks%,}" >"$scratch/$1/A.first.json"
  printf '{"checks":[]}' >"$scratch/$1/B.first.json"
}
bounded bound1 1
case_ "a bound share of 0.5% passes" bound1 0 \
  "project=A n=200 timed=200 read_ms_p50=10 read_ms_p95=10 bound=0.5%
project=B n=0 timed=0 read_ms_p50=- read_ms_p95=- bound=-
all $window projects=2 n=200 timed=200 read_ms_p50=10 read_ms_p95=10 bound=0.5% verdict=PASS"
bounded bound2 2
case_ "a bound share over 0.5% is OVER beside a p95 within READ_P95" bound2 1 \
  "project=A n=200 timed=200 read_ms_p50=10 read_ms_p95=10 bound=1.0%
project=B n=0 timed=0 read_ms_p50=- read_ms_p95=- bound=-
all $window projects=2 n=200 timed=200 read_ms_p50=10 read_ms_p95=10 bound=1.0% verdict=OVER"

production empty
printf '{"checks":[]}' >"$scratch/empty/A.first.json"
printf '{"checks":[]}' >"$scratch/empty/B.first.json"
case_ "no check in the window: UNKNOWN, never PASS" empty 2 \
  "project=A n=0 timed=0 read_ms_p50=- read_ms_p95=- bound=-
project=B n=0 timed=0 read_ms_p50=- read_ms_p95=- bound=-
all $window projects=2 n=0 timed=0 read_ms_p50=- read_ms_p95=- bound=- verdict=UNKNOWN: 0 checks, fewer than 200"

production refused
cp "$scratch/fast/A.first.json" "$scratch/refused/A.first.json"
case_ "a project whose page the command refuses cannot measure" refused 2 ""
[[ "$(<"$scratch/err")" == *"dispatch api --path '/api/v1/near-copy-checks?project=B&"*"failed: HTTP 403: FORBIDDEN"* ]] || {
  failed=1
  printf 'FAIL: the refusal names the page and the answer: %s\n' "$(<"$scratch/err")"
}

production shapeless
printf '{"error":"INTERNAL"}' >"$scratch/shapeless/A.first.json"
case_ "a page without its list of checks cannot measure" shapeless 2 ""

case_ "a window that has not ended waits" fast 3 \
  "the window from 2026-12-12T00:00:00Z to 2999-01-01T00:00:00Z has not ended: read again at or after 2999-01-01T00:00:00Z" \
  TO=2999-01-01T00:00:00Z

exit "$failed"
