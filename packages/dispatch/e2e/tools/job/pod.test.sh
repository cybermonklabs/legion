#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pod=$script_dir/pod.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/browser-job-pod.XXXXXX")
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/bin"
cat > "$work/bin/curl" <<'SH'
#!/usr/bin/env bash
out='' src='' url='' header_stdin=0 method=GET
while [ "$#" -gt 0 ]; do
  case $1 in
    -o) out=$2; shift 2 ;;
    -T) src=$2; shift 2 ;;
    -X) method=$2; shift 2 ;;
    -w | --retry) shift 2 ;;
    -H) [ "$2" = @- ] && header_stdin=1; shift 2 ;;
    -*) shift ;;
    *) url=$1; shift ;;
  esac
done
[ "$header_stdin" = 0 ] || cat > /dev/null
store=$FAKE_GCS
case $url in
  http://metadata.google.internal/*)
    printf '{"access_token":"fake"}\n'
    exit 0 ;;
  https://storage.googleapis.com/storage/v1/b/*/o/*\?alt=media)
    [ "$method" = GET ] && [ -z "$src" ] || { echo "fake curl: a read sent $method" >&2; exit 2; }
    rest=${url#https://storage.googleapis.com/storage/v1/b/}
    bucket=${rest%%/*}
    name=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.unquote(sys.argv[1]))' "${rest#*/o/}")
    name=${name%\?alt=media}
    echo "GET $bucket/$name" >> "$store/log"
    if [ "$bucket" = "${FAKE_FAIL_BUCKET:-}" ]; then
      printf '{"error":{"code":503}}' > "$out"
      printf 503
      exit 0
    fi
    if [ -f "$store/$bucket/$name" ]; then
      cp "$store/$bucket/$name" "$out"
      printf 200
    else
      printf '{"error":{"code":404}}' > "$out"
      printf 404
      if [ "$bucket" = "${FAKE_RACE_BUCKET:-}" ]; then
        mkdir -p "$(dirname "$store/$bucket/$name")"
        printf 'cache bytes of another writer\n' > "$store/$bucket/$name"
      fi
    fi ;;
  https://storage.googleapis.com/upload/storage/v1/b/*/o\?*)
    [ "$method" = POST ] && [ -n "$src" ] || { echo "fake curl: an upload sent $method without -T" >&2; exit 2; }
    rest=${url#https://storage.googleapis.com/upload/storage/v1/b/}
    bucket=${rest%%/*}
    query=${rest#*\?}
    name=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.parse_qs(sys.argv[1])["name"][0])' "$query")
    match=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.parse_qs(sys.argv[1]).get("ifGenerationMatch", ["none"])[0])' "$query")
    precondition=''
    [ "$match" != 0 ] || precondition=' if-absent'
    echo "PUT $bucket/$name$precondition" >> "$store/log"
    if [ "$match" = 0 ] && [ -f "$store/$bucket/$name" ]; then
      printf '{"error":{"code":412}}' > "$out"
      printf 412
    else
      mkdir -p "$(dirname "$store/$bucket/$name")" && cp "$src" "$store/$bucket/$name" \
        || { printf '{"error":{"code":500}}' > "$out"; printf 500; exit 0; }
      printf '{}' > "$out"
      printf 200
    fi ;;
  *) echo "fake curl: unexpected URL $url" >&2; exit 2 ;;
esac
SH
chmod +x "$work/bin/curl"

west=build-io-west central=build-io-central
object=out/infra/browser-job-cache/browser-job.tar.zst
fails=0
fail() { echo "FAIL: $*" >&2; fails=$((fails + 1)); }
# run_case NAME [VAR=VALUE...]: a fresh fake store from the files under $work/seed, then cache_get
# in a shell that sources pod.sh with only the case's BUILD_IO_BUCKET, BJ_BUCKET and BJ_CACHE_SAVE.
run_case() {
  local name=$1 case_dir=$work/$1
  shift
  rm -rf "$case_dir"
  mkdir -p "$case_dir/store" "$case_dir/w"
  cp -R "$work/seed/." "$case_dir/store/" 2> /dev/null || true
  : > "$case_dir/store/log"
  env -u BUILD_IO_BUCKET -u BJ_BUCKET -u BJ_CACHE_SAVE -u FAKE_FAIL_BUCKET -u FAKE_RACE_BUCKET "$@" FAKE_GCS="$case_dir/store" PATH="$work/bin:$PATH" \
    W="$case_dir/w" BJ_CACHE=browser-job \
    bash -c 'source "$1"; cache_get "$2" "$W/cache.tar.zst"; got=$?; printf "exit %s\nfrom %s\n" "$got" "$cache_from" > "$W/result"' \
    pod-test "$pod" "$object" > "$case_dir/stdout" 2>&1 || true
  [ -f "$case_dir/w/result" ] || { cat "$case_dir/stdout" >&2; fail "$name: cache_get did not run"; }
}
seed() {
  rm -rf "$work/seed"
  local bucket
  for bucket in "$@"; do
    mkdir -p "$(dirname "$work/seed/$bucket/$object")"
    printf 'cache bytes of %s\n' "$bucket" > "$work/seed/$bucket/$object"
  done
}
expect() {
  local name=$1 want=$2 got=$3
  [ "$got" = "$want" ] || fail "$name: want [$want], got [$got]"
}

# A pod in theorem-us-central1 whose cluster's bucket holds the cache reads it there alone.
seed "$central" "$west"
run_case regional-hit BUILD_IO_BUCKET=$central BJ_BUCKET=$west BJ_CACHE_SAVE=0
expect regional-hit "$(printf 'exit 0\nfrom %s' "$central")" "$(cat "$work/regional-hit/w/result")"
expect regional-hit "GET $central/$object" "$(cat "$work/regional-hit/store/log")"
expect regional-hit "cache bytes of $central" "$(cat "$work/regional-hit/w/cache.tar.zst")"

# Its bucket does not hold the cache yet: it reads the copy in BJ_BUCKET, and a run that keeps no
# cache puts what it read into its cluster's bucket, only if no object is there yet.
seed "$west"
run_case fallback BUILD_IO_BUCKET=$central BJ_BUCKET=$west BJ_CACHE_SAVE=0
expect fallback "$(printf 'exit 0\nfrom %s' "$west")" "$(cat "$work/fallback/w/result")"
expect fallback "$(printf 'GET %s\nGET %s\nPUT %s if-absent' "$central/$object" "$west/$object" "$central/$object")" \
  "$(cat "$work/fallback/store/log")"
expect fallback "cache bytes of $west" "$(cat "$work/fallback/store/$central/$object" 2> /dev/null)"

# A run that keeps the cache writes it at its end, so the read puts nothing.
run_case fallback-save BUILD_IO_BUCKET=$central BJ_BUCKET=$west BJ_CACHE_SAVE=1
expect fallback-save "$(printf 'exit 0\nfrom %s' "$west")" "$(cat "$work/fallback-save/w/result")"
expect fallback-save "$(printf 'GET %s\nGET %s' "$central/$object" "$west/$object")" "$(cat "$work/fallback-save/store/log")"

# Neither bucket holds it: the cache does not exist (1), and nothing is put.
seed
run_case absent BUILD_IO_BUCKET=$central BJ_BUCKET=$west BJ_CACHE_SAVE=0
expect absent "$(printf 'exit 1\nfrom %s' "$west")" "$(cat "$work/absent/w/result")"
expect absent "$(printf 'GET %s\nGET %s' "$central/$object" "$west/$object")" "$(cat "$work/absent/store/log")"

# A pod in dispatch: its cluster's bucket is BJ_BUCKET, which it reads once.
run_case dispatch-absent BUILD_IO_BUCKET=$west BJ_BUCKET=$west BJ_CACHE_SAVE=0
expect dispatch-absent "$(printf 'exit 1\nfrom %s' "$west")" "$(cat "$work/dispatch-absent/w/result")"
expect dispatch-absent "GET $west/$object" "$(cat "$work/dispatch-absent/store/log")"
seed "$west"
run_case dispatch-hit BUILD_IO_BUCKET=$west BJ_BUCKET=$west BJ_CACHE_SAVE=0
expect dispatch-hit "$(printf 'exit 0\nfrom %s' "$west")" "$(cat "$work/dispatch-hit/w/result")"
expect dispatch-hit "GET $west/$object" "$(cat "$work/dispatch-hit/store/log")"

# A pod with no BUILD_IO_BUCKET (another ServiceAccount) reads BJ_BUCKET alone.
run_case no-regional BJ_BUCKET=$west BJ_CACHE_SAVE=0
expect no-regional "$(printf 'exit 0\nfrom %s' "$west")" "$(cat "$work/no-regional/w/result")"
expect no-regional "GET $west/$object" "$(cat "$work/no-regional/store/log")"

# Its cluster's bucket answers an error that is not 404: the read fails (2), and the pod does not
# read the other region's copy instead.
seed "$central" "$west"
run_case regional-error BUILD_IO_BUCKET=$central BJ_BUCKET=$west BJ_CACHE_SAVE=0 FAKE_FAIL_BUCKET=$central
expect regional-error "$(printf 'exit 2\nfrom %s' "$central")" "$(cat "$work/regional-error/w/result")"
expect regional-error "GET $central/$object" "$(cat "$work/regional-error/store/log")"

# Another pod writes the regional copy between this pod's 404 and its copy: the create-only copy is
# refused, the other writer's copy stays, and the run still has the cache it read.
seed "$west"
run_case race BUILD_IO_BUCKET=$central BJ_BUCKET=$west BJ_CACHE_SAVE=0 FAKE_RACE_BUCKET=$central
expect race "$(printf 'exit 0\nfrom %s' "$west")" "$(cat "$work/race/w/result")"
expect race "$(printf 'GET %s\nGET %s\nPUT %s if-absent' "$central/$object" "$west/$object" "$central/$object")" \
  "$(cat "$work/race/store/log")"
expect race "cache bytes of another writer" "$(cat "$work/race/store/$central/$object" 2> /dev/null)"
expect race "cache bytes of $west" "$(cat "$work/race/w/cache.tar.zst" 2> /dev/null)"

if [ "$fails" != 0 ]; then
  for out in "$work"/*/stdout; do
    [ -s "$out" ] || continue
    echo "--- $(basename "$(dirname "$out")")" >&2
    cat "$out" >&2
  done
  echo "$fails check(s) failed" >&2
  exit 1
fi
echo "pod.test.sh: all cases passed"
