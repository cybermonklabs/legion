#!/usr/bin/env bash
# Tests for list_corpus_census.py, which compares the census of the priority-list corpus that two
# heads' Go tests logged (C5d of the db-cost plan of #7215, its S7.5 and its Trace table):
# - over the go test -json events the pod captured of TestNoListingRequestReadsMoreOnTheGenericPlan
#   at the head before C5 and at C5's head (testdata/list-corpus-census/, whose README says how):
#   the two heads' census is equal in every field the before head logs, the counts only C5's
#   head logs are printed as not compared, and so are the two page counts, which a TOAST count
#   of 14704, which another run of C5's head logged, leaves passing;
# - the planted case: an after side whose census holds listCorpusIssues halved exits 1 naming
#   it, and so does a field the after side lost, a before census cut short after its first two
#   fields, which names the first field it lacks, and a side whose two census lines disagree; a
#   byte width changed is not compared and exits 0, and so is a heap page count one higher, which
#   is printed with both values, as the page counts of a side whose census lines differ in them;
# - a census line test2json split over several output events, the same line in a go test -v log,
#   and a directory of event files with a testdbcost span file among them are each read;
# - a side with no census line, a path that is not there and a usage error exit 2.
#
# It needs Python 3 alone and reaches no network.
#
# Run from anywhere: .github/scripts/list_corpus_census.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
program="$script_dir/list_corpus_census.py"
fixtures="$script_dir/testdata/list-corpus-census"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# census <args...>: runs the program; sets out and code.
census() {
  set +e
  out=$(python3 "$program" "$@" 2>&1)
  code=$?
  set -e
}

# edited <from> <to> <command...>: writes to as the command's output over from, and fails the
# harness when it changed nothing, so a fixture that no longer holds the text shows here.
edited() {
  local from=$1 to=$2
  shift 2
  "$@" <"$from" >"$to"
  if cmp -s "$from" "$to"; then
    echo "the edit $* changed nothing in $from" >&2
    exit 1
  fi
}

before="$fixtures/before.jsonl"
after="$fixtures/after.jsonl"

echo "the pod's two heads"
census --before "$before" --after "$after"
check "the head before C5 against C5's head exits 0 (got $code: $out)" "$(is "$code" 0)"
check "it compares the 15 fields the before head logs" \
  "$(contains "$out" '^list_corpus_census: the 15 fields the before side logs are equal at both heads')"
check "it names each count only C5's head logs as not compared, the embeddings rows among them" \
  "$(contains "$out" '^list_corpus_census: not compared, logged by the after side alone: census.issueEmbeddings 0$')"
check "and the disabled triggers" \
  "$(contains "$out" '^list_corpus_census: not compared, logged by the after side alone: census.disabledTriggers 0$')"
check "it prints each head's page counts as not compared" \
  "$(contains "$out" '^list_corpus_census: not compared, a physical size: census.toastPages before 14708, after 14708$')"
edited "$after" "$work/toast.jsonl" sed 's/ 14708 TOAST pages,/ 14704 TOAST pages,/'
census --before "$before" --after "$work/toast.jsonl"
check "the TOAST page count C5's head logged in another run, 14704, is not compared and exits 0 (got $code: $out)" \
  "$(is "$code" 0)"
check "it prints both heads' TOAST page counts" \
  "$(contains "$out" '^list_corpus_census: not compared, a physical size: census.toastPages before 14708, after 14704$')"
census --before "$after" --after "$after"
check "C5's head against itself compares all 25 fields (got $code: $out)" \
  "$(contains "$out" '^list_corpus_census: the 25 fields the before side logs are equal at both heads')"

line=$(python3 - "$after" <<'EOF'
import json, sys
outputs = {}
for raw in open(sys.argv[1], encoding="utf-8"):
    event = json.loads(raw)
    if event.get("Action") == "output":
        outputs.setdefault(event.get("Test", ""), []).append(event["Output"])
for parts in outputs.values():
    for line in "".join(parts).splitlines():
        if "corpus: " in line:
            print(line)
            sys.exit(0)
sys.exit(1)
EOF
)
echo "the planted cases"
edited "$after" "$work/halved.jsonl" sed 's/corpus: 17646 issues over/corpus: 8823 issues over/'
census --before "$before" --after "$work/halved.jsonl"
check "a census whose listCorpusIssues is halved exits 1 (got $code)" "$(is "$code" 1)"
check "it names listCorpusIssues and both values" \
  "$(contains "$out" '^list_corpus_census: listCorpusIssues differs: before 17646, after 8823$')"
heap=$(grep -o 'issues [0-9]* heap pages' <<<"$line" | grep -o '[0-9][0-9]*')
edited "$after" "$work/heap.jsonl" sed "s/issues $heap heap pages/issues $((heap + 1)) heap pages/"
census --before "$after" --after "$work/heap.jsonl"
check "one heap page more is not compared and exits 0 (got $code: $out)" "$(is "$code" 0)"
check "it prints census.heapPages with both values" \
  "$(contains "$out" "^list_corpus_census: not compared, a physical size: census.heapPages before $heap, after $((heap + 1))$")"
cat "$after" "$work/heap.jsonl" >"$work/heaps.jsonl"
census --before "$after" --after "$work/heaps.jsonl"
check "two census lines of one side that differ in a page count exit 0 (got $code: $out)" "$(is "$code" 0)"
check "it prints both values of that side" \
  "$(contains "$out" "^list_corpus_census: not compared, a physical size: census.heapPages before $heap, after $heap/$((heap + 1))$")"
edited "$after" "$work/lost.jsonl" sed 's/issue embeddings 0, //'
census --before "$after" --after "$work/lost.jsonl"
check "a field the after side lost exits 1 (got $code)" "$(is "$code" 1)"
check "it names the field with no value after" \
  "$(contains "$out" '^list_corpus_census: census.issueEmbeddings differs: before 0, after none$')"
cat "$after" "$work/halved.jsonl" >"$work/split.jsonl"
census --before "$before" --after "$work/split.jsonl"
check "two census lines of one side that disagree exit 1 (got $code)" "$(is "$code" 1)"
check "it names the field and its two values" \
  "$(contains "$out" "^list_corpus_census: the after side's census lines give listCorpusIssues 2 values: 17646, 8823$")"
edited "$after" "$work/widths.jsonl" sed -E 's/whole row avg [0-9]+ /whole row avg 1 /'
census --before "$before" --after "$work/widths.jsonl"
check "a byte width changed is not compared and exits 0 (got $code: $out)" "$(is "$code" 0)"
edited "$before" "$work/short.jsonl" sed -E 's/( issues over [0-9]+ projects,)[^"]*/\1\\n/'
census --before "$work/short.jsonl" --after "$after"
check "a before census of two fields exits 1 (got $code: $out)" "$(is "$code" 1)"
check "it names done, the first field it lacks" \
  "$(contains "$out" '^list_corpus_census: the before side logs no done, the first field of the census it lacks$')"

echo "the forms a census reaches it in"
python3 - "$line" "$work/pieces.jsonl" <<'EOF'
import json, sys
line, path = sys.argv[1] + "\n", sys.argv[2]
with open(path, "w", encoding="utf-8") as out:
    for start in range(0, len(line), 100):
        out.write(json.dumps({"Action": "output", "Package": "p", "Test": "TestX", "Output": line[start:start + 100]}) + "\n")
EOF
check "the census line is longer than one piece" "$(is "$(($(wc -l <"$work/pieces.jsonl") > 1))" 1)"
census --before "$after" --after "$work/pieces.jsonl"
check "a census line split over $(wc -l <"$work/pieces.jsonl") output events is read whole (got $code: $out)" \
  "$(contains "$out" '^list_corpus_census: the 25 fields the before side logs are equal at both heads')"
printf '=== RUN   TestX\n%s\n--- PASS: TestX (1.00s)\nPASS\n' "$line" >"$work/verbose.log"
census --before "$after" --after "$work/verbose.log"
check "a go test -v log is read (got $code: $out)" "$(is "$code" 0)"
mkdir -p "$work/run/go-test-events-1/database-cost"
cp "$after" "$work/run/go-test-events-1/envoy-go-api.jsonl"
printf '{"kind":"prepare","key":"storetest.OpenFrom","seconds":61.2}\n' >"$work/run/go-test-events-1/database-cost/none-1.jsonl"
census --before "$before" --after "$work/run"
check "a directory of events with a span file among them is read (got $code: $out)" "$(is "$code" 0)"

echo "what it refuses"
printf '{"Action":"output","Package":"p","Test":"TestX","Output":"ok\\n"}\n' >"$work/none.jsonl"
census --before "$before" --after "$work/none.jsonl"
check "a side with no census line exits 2 (got $code)" "$(is "$code" 2)"
check "it names the path" "$(contains "$out" "^list_corpus_census: $work/none.jsonl logs no line of the list corpus's census")"
census --before "$before" --after "$work/absent.jsonl"
check "a path that is not there exits 2 (got $code)" "$(is "$code" 2)"
census --before "$before"
check "a usage error exits 2 (got $code)" "$(is "$code" 2)"
check "it prints the usage" "$(contains "$out" '^usage: list_corpus_census.py')"

summary "list_corpus_census.py compares the list corpus's census of two heads"
