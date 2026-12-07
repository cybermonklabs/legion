#!/usr/bin/env bash
# Harness for .github/scripts/identity-out.sh, the step before each job's first upload that fails
# the job where a file the job uploads holds a value of the cache's identity. Every value here is
# a dummy. The clean tree is Bazel's own: the captured cold invocation of tools/bazelci/testdata
# (its bep.json with the --client_env entries Bazel writes, its compact execution log, its test
# logs and its disk cache's blobs), the files setup-bazel's --config=ci lines have a job keep.
#
# The shard job's row-list cases, which run ci.yaml's shard job with this check and a stand-in
# upload, are .github/scripts/ci-run-expressions.test.ts's (Decision 49).
#
# That the runner's log shows *** for a masked value is GitHub's runner's behavior, which no
# harness can show: the real run's control step that echoes the dummy token shows it.
#
# Run from anywhere: bash .github/scripts/identity-out.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
scan="$script_dir/identity-out.sh"
cold="$root/tools/bazelci/testdata/bazel/cold"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

NAMES=(AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN LEGION_CACHE_BUCKET
  LEGION_CACHE_READER_ROLE LEGION_CACHE_WRITER_ROLE)
# One dummy for each value, with the characters real ones hold: a secret key's / and +, a session
# token's base64 padding (=, which bep.json writes as \u003d) and an ARN's colons.
declare -A DUMMY=(
  [AWS_ACCESS_KEY_ID]="DUMMYIDENTITYOUTKEYID"
  [AWS_SECRET_ACCESS_KEY]="dummy/identity-out+secret/access+key"
  [AWS_SESSION_TOKEN]="dummy+identity-out/session/token=="
  [LEGION_CACHE_BUCKET]="identity-out-dummy-bucket"
  [LEGION_CACHE_READER_ROLE]="arn:aws:iam::000000000000:role/identity-out-dummy-reader"
  [LEGION_CACHE_WRITER_ROLE]="arn:aws:iam::000000000000:role/identity-out-dummy-writer"
)
# The dummy token as Bazel's build events write it in bep.json.
TOKEN_IN_BEP='dummy+identity-out/session/token\u003d\u003d'

ALL_HELD=()
for name in "${NAMES[@]}"; do ALL_HELD+=("$name=${DUMMY[$name]}"); done
UNSET=()
for name in "${NAMES[@]}"; do UNSET+=(-u "$name"); done

# run_scan <uploads> [NAME=value...]: the check with only the given values in its environment;
# sets out, status and outputs (what it wrote to GITHUB_OUTPUT).
run_scan() {
  local uploads=$1
  shift
  : > "$work/github-output"
  status=0
  out=$(env "${UNSET[@]}" "$@" GITHUB_OUTPUT="$work/github-output" UPLOADS="$uploads" bash "$scan" 2>&1) || status=$?
  outputs=$(cat "$work/github-output")
}

# no_value: true when the check's output holds no dummy, in either form.
no_value() {
  local name
  for name in "${NAMES[@]}"; do
    [[ $out != *"${DUMMY[$name]}"* ]] || { echo false; return; }
  done
  [[ $out != *"$TOKEN_IN_BEP"* ]] || { echo false; return; }
  echo true
}

has() { [[ $1 == *"$2"* ]] && echo true || echo false; }

# tree <name>: a job's two upload roots, results holding the cold invocation, and cache a blob
# with the names as a compiled binary holds them; prints the tree's directory.
tree() {
  local dir="$work/$1"
  mkdir -p "$dir/results" "$dir/cache/bazel-new/cas/ab"
  cp -R "$cold" "$dir/results/cold-0000"
  # A Go binary's string table: the names as literals, a name and = run on into the next string.
  printf '\x7fELF\x02\x01\x00\x00AWS_ACCESS_KEY_IDAWS_SECRET_ACCESS_KEY=AWS_SESSION_TOKEN\x00LEGION_CACHE_BUCKET\x00\xff\xfe' \
    > "$dir/cache/bazel-new/cas/ab/blob"
  printf '%s' "$dir"
}

uploads_of() { printf 'results %s/results\ncache %s/cache\n' "$1" "$1"; }

# filler: text that compresses, so a value in it is no longer its own bytes in the archive.
filler() {
  local i
  for i in $(seq 1 200); do printf 'line %d of a test log that a compressor shrinks well enough\n' "$i"; done
}

echo "case: clean files pass: Bazel's own bep.json, compact log, test logs and disk cache, the cipher test's line, the seven names with no value and a blob with a name literal"
dir=$(tree clean)
{
  # The cipher test's subtest line, as test:ci's GO_TEST_WRAP_TESTV=1 prints it in test.log.
  echo "=== RUN   TestAnAWSPairFillsItsThreeVariablesWhateverItsKind/a_pair_named_AWS_ACCESS_KEY_ID_fills_it_from_its_slot"
  echo "AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN LEGION_CACHE_BUCKET LEGION_CACHE_REGION LEGION_CACHE_READER_ROLE LEGION_CACHE_WRITER_ROLE"
} > "$dir/results/cold-0000/testlogs/names.log"
run_scan "$(uploads_of "$dir")" "${ALL_HELD[@]}"
check "exits 0" "$(is "$status" 0)"
check "says each of the six values is held" "$(has "$out" "values held: ${NAMES[*]}; not held: none")"
check "read the compact log decompressed" "$(has "$out" ", 1 of them decompressed as well")"
check "writes each upload's path as the step's output" \
  "$(is "$outputs" "$(printf 'results<<identity-out-paths\n%s/results\nidentity-out-paths\ncache<<identity-out-paths\n%s/cache\nidentity-out-paths' "$dir" "$dir")")"
check "prints no value" "$(no_value)"

echo "case: a value that is empty or unset is not held, and nothing is searched for it"
run_scan "$(uploads_of "$dir")" "${ALL_HELD[@]:0:4}" LEGION_CACHE_READER_ROLE=
check "exits 0: an empty value matches no file" "$(is "$status" 0)"
check "names both as not held" "$(has "$out" "not held: LEGION_CACHE_READER_ROLE LEGION_CACHE_WRITER_ROLE")"

echo "case: no credential held (a run that made no sign-in): the bucket and the role are still searched for, and it passes"
run_scan "$(uploads_of "$dir")" AWS_ACCESS_KEY_ID= AWS_SECRET_ACCESS_KEY= AWS_SESSION_TOKEN= \
  "LEGION_CACHE_BUCKET=${DUMMY[LEGION_CACHE_BUCKET]}" "LEGION_CACHE_READER_ROLE=${DUMMY[LEGION_CACHE_READER_ROLE]}"
check "exits 0" "$(is "$status" 0)"
check "names the three credentials and the writer role as not held" \
  "$(has "$out" "values held: LEGION_CACHE_BUCKET LEGION_CACHE_READER_ROLE; not held: AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN LEGION_CACHE_WRITER_ROLE")"
check "writes the outputs" "$(has "$outputs" "results<<identity-out-paths")"

echo "case: no value held (a fork's run, which gets no secret): it passes and writes the outputs"
run_scan "$(uploads_of "$dir")"
check "exits 0" "$(is "$status" 0)"
check "says no value is held" "$(has "$out" "no value of the cache's identity is held")"
check "writes the outputs" "$(has "$outputs" "results<<identity-out-paths")"

for form in bazel text; do
  echo "case: the planted --client_env=AWS_SESSION_TOKEN=<dummy> in a bep.json ($form form) fails"
  dir=$(tree "client-env-$form")
  bep="$dir/results/cold-0000/bep.json"
  if [ "$form" = bazel ]; then
    plant="\"--client_env\\u003dAWS_SESSION_TOKEN\\u003d$TOKEN_IN_BEP\","
  else
    plant="\"--client_env=AWS_SESSION_TOKEN=${DUMMY[AWS_SESSION_TOKEN]}\","
  fi
  python3 - "$bep" "$plant" <<'PY'
import sys
path, plant = sys.argv[1], sys.argv[2]
text = open(path).read()
anchor = '"--client_env\\u003dUSER\\u003dlegion",'
assert anchor in text, "the captured bep.json has no USER --client_env entry"
open(path, "w").write(text.replace(anchor, anchor + plant, 1))
PY
  run_scan "$(uploads_of "$dir")" "${ALL_HELD[@]}"
  check "exits 1" "$(is "$status" 1)"
  check "names the bep.json and the variable" "$(has "$out" "$bep: 1 lines hold the value of AWS_SESSION_TOKEN")"
  check "writes no output, so no upload has a path" "$(is "$outputs" "")"
  check "prints no value" "$(no_value)"
done

for name in "${NAMES[@]}"; do
  echo "case: the value of $name planted in a binary file fails"
  dir=$(tree "binary-$name")
  blob="$dir/cache/bazel-new/cas/ab/held"
  { printf '\x00\x01\x02'; printf '%s' "${DUMMY[$name]}"; printf '\x00\xff'; } > "$blob"
  run_scan "$(uploads_of "$dir")" "${ALL_HELD[@]}"
  check "exits 1" "$(is "$status" 1)"
  check "names the blob and $name" "$(has "$out" "$blob: 1 lines hold the value of $name")"
  check "prints no value" "$(no_value)"
done

for how in zst gz zip; do
  for name in "${NAMES[@]}"; do
    echo "case: the value of $name inside a .$how file fails"
    dir=$(tree "$how-$name")
    plain="$work/$how-$name.txt"
    { filler; printf 'the value: %s\n' "${DUMMY[$name]}"; filler; } > "$plain"
    case $how in
      zst) archive="$dir/results/cold-0000/testlogs/held.log.zst"; zstd -q -19 -o "$archive" "$plain" ;;
      gz) archive="$dir/results/cold-0000/testlogs/held.log.gz"; gzip -c "$plain" > "$archive" ;;
      zip)
        archive="$dir/results/cold-0000/testlogs/outputs.zip"
        python3 -c 'import sys, zipfile; zipfile.ZipFile(sys.argv[1], "w", zipfile.ZIP_DEFLATED).write(sys.argv[2], "held.log")' "$archive" "$plain"
        ;;
    esac
    rm "$plain"
    if grep -F -a -q -e "${DUMMY[$name]}" "$archive"; then raw=true; else raw=false; fi
    check "the .$how file's own bytes hold no value, so only its decompressed contents can" "$(is "$raw" false)"
    run_scan "$(uploads_of "$dir")" "${ALL_HELD[@]}"
    check "exits 1" "$(is "$status" 1)"
    check "names the archive, decompressed, and $name" \
      "$(has "$out" "$archive (decompressed as $how): 1 lines hold the value of $name")"
    check "prints no value" "$(no_value)"
  done
done

echo "case: the dummy token in the compact execution log fails"
dir=$(tree compact-log)
log="$dir/results/cold-0000/execution-log.binpb.zst"
{ zstd -q -dc "$cold/execution-log.binpb.zst"; printf '\x0a\x11AWS_SESSION_TOKEN\x12\x22%s' "${DUMMY[AWS_SESSION_TOKEN]}"; } |
  zstd -q -19 -f -o "$log"
run_scan "$(uploads_of "$dir")" "${ALL_HELD[@]}"
check "exits 1" "$(is "$status" 1)"
check "names the compact log, decompressed" \
  "$(has "$out" "$log (decompressed as zst): 1 lines hold the value of AWS_SESSION_TOKEN")"
check "prints no value" "$(no_value)"

for how in zst gz zip; do
  echo "case: a corrupt .$how file fails the step"
  dir=$(tree "corrupt-$how")
  archive="$dir/results/cold-0000/testlogs/corrupt.$how"
  printf 'these bytes are no %s archive\n' "$how" > "$archive"
  run_scan "$(uploads_of "$dir")" "${ALL_HELD[@]}"
  check "exits 2" "$(is "$status" 2)"
  check "names the file it cannot decompress" "$(has "$out" "$archive: cannot decompress it as $how")"
  check "writes no output" "$(is "$outputs" "")"
done

echo "case: a symlink is followed, as the upload follows it, and a broken one is skipped"
dir=$(tree links)
printf 'held: %s\n' "${DUMMY[LEGION_CACHE_BUCKET]}" > "$work/outside"
ln -s "$work/outside" "$dir/results/cold-0000/testlogs/linked.log"
run_scan "$(uploads_of "$dir")" "${ALL_HELD[@]}"
check "a symlink to a file that holds a value: exits 1" "$(is "$status" 1)"
check "names the link and the variable" "$(has "$out" "$dir/results/cold-0000/testlogs/linked.log: 1 lines hold the value of LEGION_CACHE_BUCKET")"
rm "$dir/results/cold-0000/testlogs/linked.log"
ln -s "$work/nowhere" "$dir/results/cold-0000/testlogs/broken.log"
run_scan "$(uploads_of "$dir")" "${ALL_HELD[@]}"
check "a broken symlink: exits 0" "$(is "$status" 0)"

echo "case: an upload's paths: a missing path is no file, one key keeps each of its lines, and a glob or a bad line is refused"
dir=$(tree paths)
printf 'plan: no value\n' > "$dir/plan.json"
run_scan "$(printf 'plan %s/plan.json\nplan %s/labels\nresults %s/results\n' "$dir" "$dir" "$dir")" "${ALL_HELD[@]}"
check "a missing path: exits 0" "$(is "$status" 0)"
check "says the missing path gives the upload nothing" "$(has "$out" "$dir/labels does not exist")"
check "the plan key's output holds both its lines" \
  "$(has "$outputs" "$(printf 'plan<<identity-out-paths\n%s/plan.json\n%s/labels\nidentity-out-paths' "$dir" "$dir")")"
run_scan "$(printf 'results %s/results/*\n' "$dir")" "${ALL_HELD[@]}"
check "a glob: exits 2" "$(is "$status" 2)"
check "says it expands no glob" "$(has "$out" "is a glob or an exclusion")"
run_scan "$(printf '%s/results\n' "$dir")" "${ALL_HELD[@]}"
check "a line with no key: exits 2" "$(is "$status" 2)"
run_scan "" "${ALL_HELD[@]}"
check "no UPLOADS: exits 2" "$(is "$status" 2)"

summary "identity-out.sh fails each upload that would take a value of the cache's identity"
