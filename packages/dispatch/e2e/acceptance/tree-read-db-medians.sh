#!/usr/bin/env bash
# The median stage of check c-tree-read-bound of the issue tree's Verification document: it judges
# the database time of the tree read against its recorded medians, over the logs of the three build
# Jobs that ran the check's `job` stage, each read from the newest pod of its Job.
#
# Each Job's run of TestTheTreeReadAnswersTheSkeletonWithinItsBounds
# (packages/envoy/internal/dispatch/api/tree_read_skeleton_bound_test.go) prints one line for each
# fixture and each read of the tree route:
#
#   c-tree-read-bound: database time per reading: fixture=<label> read=<filter> old=<ms> new=<ms>
#
# where old is the old page's database time per reading of the reads that filter is held to and new
# the tree read's own. This script requires a named PASS of that test in each log, and in each log
# exactly one numeric pair for each of the four fixtures and the six filters it names below, the
# stable labels the test prints: a pair missing, a pair printed twice in one log (a Job whose pods
# ran twice, read whole), a pair whose value is no number, and a pair of a fixture or a filter it
# does not name each fail the stage, named. It prints, for each fixture and filter, the median of the
# three old times and the median of the three new times, with each Job's value, and the recorded
# median, and holds the rule of R8 and R30 separately for each of them, never over a sum: the new
# median is at most twice the recorded median, or, where the recorded median is under 2 ms, at most
# 1 ms above it. The old median is printed beside them and judged no more: the owner accepted the
# recorded medians in place of the old page's reads
# (dispatch://INFRA-1098/ask/4fa03306-8f00-4c13-af03-91e0aa995e98).
#
# The recorded medians are the 24 new medians of the Jobs infra-1253-tree-bound-dq7wv,
# infra-1253-tree-bound-9klm5 and infra-1253-tree-bound-spbcz at head 75c96d1b22
# (dispatch://INFRA-1253/comment/f3e1abb1-d4c7-4431-8c76-28ce45890f2e), each the median of its
# three new times as the Jobs printed them. They are in
# packages/envoy/internal/dispatch/api/testdata/tree-read-bound-recorded.json, which the script
# finds by its own place in the repository, from any directory, and reads with jq. That file
# missing or unreadable, or naming another head or other Jobs, fails the stage before any log is
# judged; a fixture and filter it records no number for, and a pair it records that the check does
# not name, each fail it, named, beside every pair it judges.
#
# Before it judges any log, it searches the Go files of packages/envoy outside the _test.go files,
# in the checkout the script stands in, for a write of Deps.IssueTreePageSize, the node limit of the
# tree read that only the tests set: in each form Go writes the field in by its name, an assignment
# of any operator (=, +=, <<= and the rest), among them a target of a tuple, of a range clause and
# of a select case, on one line or across lines; an increment or a decrement; its address taken (&),
# which a write through a pointer and a function handed one (fmt.Sscan) need; a key of a composite
# literal; and a string naming the field, as reflection's FieldByName names it. It reads each file
# that names IssueTreePageSize whole, with its comments and the text of its string literals taken
# out, so that a read of the field, its declaration and a mention of it in a comment or a string are
# no write. The check's run greps the same files for a plain assignment and a key; this search finds
# the other forms too, and the job stage's search (tree_read_bound_page_size_test.go) finds each of
# them, a literal of Deps that keys no field and a pointer to a whole Deps besides. Before it
# searches packages/envoy, it runs the same search over planted files of its own, one for each form,
# each of which it must find on the line the file marks and nowhere else, one that reads the field
# in many ways, where it must find nothing, and one _test.go file that writes it, which it must not
# read, so that a search that matched nothing cannot read as clean. A planted form it misses, and
# each write it finds, which it prints with its file, line and form, fail the stage at once.
#
# Usage: bash tree-read-db-medians.sh <log of Job 1> <log of Job 2> <log of Job 3>
# It exits 0 once every pair holds the rule, and 1 otherwise, after printing every pair, or at once
# where the search above finds a write or misses a planted one, or the recorded file fails as above;
# 2 on bad usage or where jq is not installed.
set -euo pipefail
set +x

if [ "$#" -ne 3 ]; then
  echo "usage: bash tree-read-db-medians.sh <log of Job 1> <log of Job 2> <log of Job 3>" >&2
  exit 2
fi
for log in "$@"; do
  if [ ! -r "$log" ] || [ ! -s "$log" ]; then
    echo "tree-read-db-medians.sh: no readable, non-empty log $log" >&2
    exit 2
  fi
done
if ! command -v jq >/dev/null 2>&1; then
  echo "tree-read-db-medians.sh: jq is not installed; it reads the recorded medians" >&2
  exit 2
fi

# The recorded medians: their file, by this script's place in the repository, and the head and
# the Jobs the check names.
packages="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly packages
readonly recorded="$packages/envoy/internal/dispatch/api/testdata/tree-read-bound-recorded.json"
readonly recorded_head=75c96d1b22fdc2baba6195d60431ff4bac44b2bd
readonly recorded_jobs='["infra-1253-tree-bound-dq7wv","infra-1253-tree-bound-9klm5","infra-1253-tree-bound-spbcz"]'

# ───── the search for a write of Deps.IssueTreePageSize ─────

# The search, over the Go files named on its command line (each under root, shown as shown joined
# with its path under root): one line per write, its file, line, form and the line's text, tab
# separated, then `read<TAB><files read>`. It reads each file whole, with each comment and the text
# of each string literal and rune taken out but its line kept, and finds, at each mention of the
# field (F): after a selector (x.F, (x.F), f().F, m[k].F), an assignment operator, ++ or --, a comma
# after which, at the same depth and before the statement ends, an assignment operator stands (a
# target of a tuple), or a unary & before the selector; with no selector, a colon (a key). And each
# string literal whose text is F.
page_size_search="$(cat <<'AWK'
function isid(c) { return c ~ /^[A-Za-z0-9_]$/ }
function prevns(p,    c) {
  for (p--; p > 0; p--) { c = substr(buf, p, 1); if (c != " " && c != "\t" && c != "\n") return p }
  return 0
}
function nextns(p,    c) {
  for (; p <= blen; p++) { c = substr(buf, p, 1); if (c != " " && c != "\t" && c != "\n") return p }
  return 0
}
function nextsp(p,    c) {
  for (; p <= blen; p++) { c = substr(buf, p, 1); if (c != " " && c != "\t") return p }
  return blen + 1
}
function keywordat(p,    q) {
  for (q = p; q > 1 && isid(substr(buf, q - 1, 1)); q--) ;
  return (substr(buf, q, p - q + 1) in keyword)
}
# operand(p): the character at p ends an operand, so a & after it is binary.
function operand(p,    c) {
  c = substr(buf, p, 1)
  if (isid(c)) return !keywordat(p)
  return c == ")" || c == "]" || c == "}" || c == "\"" || c == "\047" || c == "`"
}
# callee(p): a group that follows p is the call, conversion or index of the operand p ends.
function callee(p,    c) {
  c = substr(buf, p, 1)
  return (isid(c) && !keywordat(p)) || c == ")" || c == "]"
}
function matchback(p,    depth, c) {
  for (depth = 0; p > 0; p--) {
    c = substr(buf, p, 1)
    if (c == ")" || c == "]" || c == "}") depth++
    else if (c == "(" || c == "[" || c == "{") { if (--depth == 0) return p }
  }
  return 0
}
# chainstart(pos): the start of the operand whose selector's dot stands at pos.
function chainstart(pos,    p, c) {
  for (;;) {
    p = prevns(pos)
    if (p == 0) return pos
    c = substr(buf, p, 1)
    if (isid(c)) {
      while (p > 1 && isid(substr(buf, p - 1, 1))) p--
      pos = p
    } else if (c == ")" || c == "]") {
      p = matchback(p)
      if (p == 0) return pos
      pos = p
      p = prevns(pos)
      if (p > 0 && callee(p)) continue
    } else {
      return pos
    }
    p = prevns(pos)
    if (p > 0 && substr(buf, p, 1) == ".") { pos = p; continue }
    return pos
  }
}
function assignop(a,    c3, c2) {
  c3 = substr(buf, a, 3); c2 = substr(buf, a, 2)
  if (c3 == "<<=" || c3 == ">>=" || c3 == "&^=") return c3
  if (c2 == "+=" || c2 == "-=" || c2 == "*=" || c2 == "/=" || c2 == "%=" || c2 == "&=" || c2 == "|=" || c2 == "^=") return c2
  if (substr(buf, a, 1) == "=" && substr(buf, a + 1, 1) != "=") return "="
  return ""
}
# endsline(p): the line break at p ends a statement, as Go puts a semicolon there.
function endsline(p,    q, c) {
  for (q = p - 1; q > 0; q--) {
    c = substr(buf, q, 1)
    if (c == "\n") return 0
    if (c != " " && c != "\t") break
  }
  if (q == 0) return 0
  if (isid(c) || c == ")" || c == "]" || c == "}" || c == "\"" || c == "\047" || c == "`") return 1
  return (c == "+" || c == "-") && substr(buf, q - 1, 1) == c
}
# tupletarget(p): from p, after a comma, an assignment operator stands at the same depth before the
# statement, the group or the case ends.
function tupletarget(p,    depth, c, q) {
  for (depth = 0; p <= blen; p++) {
    c = substr(buf, p, 1)
    if (c == "(" || c == "[" || c == "{") { depth++; continue }
    if (c == ")" || c == "]" || c == "}") { if (--depth < 0) return 0; continue }
    if (depth > 0) continue
    if (c == ";") return 0
    if (c == "\n") { if (endsline(p)) return 0; continue }
    if (c == ":") return substr(buf, p + 1, 1) == "="
    if (c == "=") {
      if (substr(buf, p + 1, 1) == "=") { p++; continue }
      q = substr(buf, p - 1, 1)
      if (q == "!") continue
      if (q == "<" || q == ">") { if (substr(buf, p - 2, 1) == q) return 1; continue }
      return 1
    }
  }
  return 0
}
# unaryamp(cs): a unary & stands before the operand that starts at cs.
function unaryamp(cs,    a, b) {
  a = prevns(cs)
  if (a == 0 || substr(buf, a, 1) != "&") return 0
  b = prevns(a)
  if (b == 0) return 1
  if (substr(buf, b, 1) == "&") return b < a - 1 || substr(buf, b - 1, 1) == "&"
  return !operand(b)
}
function lineof(p,    lo, hi, mid) {
  lo = 1; hi = lines
  while (lo < hi) { mid = int((lo + hi + 1) / 2); if (start[mid] <= p) lo = mid; else hi = mid - 1 }
  return lo
}
function foundline(line, form,    text) {
  if (line in seen) return
  seen[line] = 1
  text = raw[line]
  sub(/^[ \t]+/, "", text)
  printf "%s\t%d\t%s\t%s\n", name, line, form, text
}
function found(p, form) { foundline(lineof(p), form) }
function fielduse(s, e,    p, cs, ce, l, r, a, op, c2) {
  p = prevns(s)
  if (p == 0 || substr(buf, p, 1) != ".") {
    a = nextsp(e)
    if (substr(buf, a, 1) == ":" && substr(buf, a + 1, 1) != "=") found(s, "a key of a composite literal")
    return
  }
  cs = chainstart(p); ce = e
  for (;;) {
    l = prevns(cs); r = nextns(ce)
    if (l == 0 || r == 0 || substr(buf, l, 1) != "(" || substr(buf, r, 1) != ")") break
    p = prevns(l)
    if (p > 0 && callee(p)) break
    cs = l; ce = r + 1
  }
  a = nextsp(ce)
  c2 = substr(buf, a, 2)
  if (c2 == "++" || c2 == "--") { found(s, "an increment or decrement (" c2 ")"); return }
  op = assignop(a)
  if (op != "") {
    p = prevns(cs)
    found(s, (p > 0 && substr(buf, p, 1) == "," ? "a target of a tuple assignment (" : "an assignment (") op ")")
    return
  }
  if (substr(buf, a, 1) == "," && tupletarget(a + 1)) { found(s, "a target of a tuple assignment"); return }
  if (unaryamp(cs)) found(s, "its address taken (&), which a write through a pointer and a function handed one (fmt.Sscan) need")
}
function analyze(    parts, k, pos, s, e, line) {
  blen = length(buf)
  parts = split(buf, part, F)
  pos = 0
  for (k = 1; k < parts; k++) {
    pos += length(part[k]); s = pos + 1; e = s + length(F); pos += length(F)
    if ((s > 1 && isid(substr(buf, s - 1, 1))) || isid(substr(buf, e, 1))) continue
    fielduse(s, e)
  }
  for (line = 1; line <= lines; line++)
    if (line in named) foundline(line, "a string naming the field, as reflection's FieldByName names a field it sets")
}
# strip(): the record's line, its comments and the text of its strings and runes taken out, onto
# buf, ended by a line break, or by a space inside a raw string, whose lines are one operand.
function strip(    line, out, n, i, c, j, d, text) {
  line = $0
  sub(/\r$/, "", line)
  raw[++lines] = line
  start[lines] = length(buf) + 1
  if (!inblock && !inraw && !index(line, "/") && !index(line, "\"") && !index(line, "\047") && !index(line, "`")) {
    buf = buf line "\n"
    return
  }
  out = ""; n = length(line); i = 1
  while (i <= n) {
    if (inblock) {
      j = index(substr(line, i), "*/")
      if (j == 0) break
      inblock = 0; out = out " "; i += j + 1
      continue
    }
    if (inraw) {
      j = index(substr(line, i), "`")
      if (j == 0) { rawtext = rawtext substr(line, i) "\n"; break }
      rawtext = rawtext substr(line, i, j - 1)
      if (rawtext == F) named[rawline] = 1
      inraw = 0; out = out "`"; i += j
      continue
    }
    c = substr(line, i, 1)
    if (c == "/" && substr(line, i + 1, 1) == "/") break
    if (c == "/" && substr(line, i + 1, 1) == "*") { inblock = 1; out = out " "; i += 2; continue }
    if (c == "`") { inraw = 1; rawtext = ""; rawline = lines; out = out "`"; i++; continue }
    if (c == "\"" || c == "\047") {
      text = ""
      for (j = i + 1; j <= n; j++) {
        d = substr(line, j, 1)
        if (d == "\\") { text = text substr(line, j, 2); j++; continue }
        if (d == c) break
        text = text d
      }
      if (c == "\"" && text == F) named[lines] = 1
      out = out c c; i = j + 1
      continue
    }
    out = out c; i++
  }
  buf = buf out (inraw ? " " : "\n")
}
BEGIN {
  F = "IssueTreePageSize"
  n = split("break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var", words, " ")
  for (i = 1; i <= n; i++) keyword[words[i]] = 1
}
FNR == 1 {
  if (name != "") analyze()
  name = shown substr(FILENAME, length(root) + 1)
  read++
  buf = ""; lines = 0; inblock = 0; inraw = 0
  split("", raw); split("", start); split("", named); split("", seen)
}
{ strip() }
END {
  if (name != "") analyze()
  printf "read\t%d\n", read
}
AWK
)"
readonly page_size_search

# page_size_writes DIR SHOWN: the search over each Go file under DIR outside the _test.go files that
# names IssueTreePageSize, each shown as SHOWN joined with its path under DIR. A file that does not
# name it can write it in none of the forms the search finds.
page_size_writes() {
  local dir=$1 shown=$2
  local -a files=()
  mapfile -t files < <(grep -rlF --include='*.go' --exclude='*_test.go' IssueTreePageSize "$dir" | LC_ALL=C sort)
  if [ "${#files[@]}" -eq 0 ]; then
    printf 'read\t0\n'
    return
  fi
  awk -v root="$dir" -v shown="$shown" "$page_size_search" "${files[@]}"
}

# The planted files: a write in each form, the body of a function of a file of its own, its write
# on the line that ends `// the write`.
planted="$(mktemp -d)"
trap 'rm -rf -- "$planted"' EXIT
declare -A planted_line=()
plant_write() { # FORM BODY
  local file="planted_${1//-/_}.go"
  printf 'package planted\n\nfunc plant(deps *api.Deps, limit int, limits chan int) {\n\t%s\n}\n' "$2" > "$planted/$file"
  planted_line["planted/$file"]="$(grep -n '// the write$' "$planted/$file" | cut -d: -f1)"
}
plant_write assignment 'deps.IssueTreePageSize = limit // the write'
plant_write assignment-parenthesized '(deps.IssueTreePageSize) = limit // the write'
plant_write assignment-operator 'deps.IssueTreePageSize += limit // the write'
plant_write assignment-shift 'deps.IssueTreePageSize <<= limit // the write'
plant_write increment 'deps.IssueTreePageSize++ // the write'
plant_write decrement 'deps.IssueTreePageSize-- // the write'
plant_write tuple 'limit, deps.IssueTreePageSize = 3, limit // the write'
plant_write tuple-first 'deps.IssueTreePageSize, limit = 3, limit // the write'
plant_write tuple-across-lines $'deps.IssueTreePageSize, // the write\n\t\tlimit = 3, limit'
plant_write range $'for deps.IssueTreePageSize = range limit { // the write\n\t}'
plant_write select $'select {\n\tcase deps.IssueTreePageSize = <-limits: // the write\n\t}'
plant_write pointer $'pointer := &deps.IssueTreePageSize // the write\n\t*pointer = limit'
plant_write pointer-parenthesized $'pointer := &(deps.IssueTreePageSize) // the write\n\t*pointer = limit'
plant_write function 'fmt.Sscan(os.Getenv("DISPATCH_ISSUE_TREE_PAGE_SIZE"), &deps.IssueTreePageSize) // the write'
plant_write keyed-literal '*deps = api.Deps{IssueTreePageSize: limit} // the write'
plant_write reflection 'reflect.ValueOf(deps).Elem().FieldByName("IssueTreePageSize").SetInt(int64(limit)) // the write'
cat > "$planted/planted_read.go" <<'GO'
package planted

// deps.IssueTreePageSize = 2 is a comment, and no write.
/* deps.IssueTreePageSize += 2, in a block comment, is none either,
deps.IssueTreePageSize++
nor &deps.IssueTreePageSize */
type Deps struct {
	IssueTreePageSize int
}

func read(deps *Deps, fallback, mask int, values map[int]int) int {
	limit := deps.IssueTreePageSize
	if deps.IssueTreePageSize == 0 || deps.IssueTreePageSize != limit || deps.IssueTreePageSize <= limit || deps.IssueTreePageSize >= limit {
		limit = fallback
	}
	limit = mask & deps.IssueTreePageSize
	limit = mask &^ deps.IssueTreePageSize
	if limit > 0 && deps.IssueTreePageSize > 0 {
		values[deps.IssueTreePageSize] = limit
	}
	text, raw := "deps.IssueTreePageSize = 2", `deps.IssueTreePageSize += 2,
	&deps.IssueTreePageSize`
	use(deps.IssueTreePageSize, text, raw)
	limit, fallback = deps.IssueTreePageSize, limit
	return cmp.Or(
		deps.IssueTreePageSize,
		fallback,
	)
}
GO
printf 'package planted\n\nfunc plant(deps *api.Deps) { deps.IssueTreePageSize += 2 }\n' > "$planted/planted_write_test.go"

planted_found="$(page_size_writes "$planted" planted)"
declare -A planted_got=()
planted_read=0
while IFS=$'\t' read -r file line _; do
  if [ "$file" = read ]; then
    planted_read=$line
    continue
  fi
  planted_got["$file"]="${planted_got[$file]:+${planted_got[$file]} }$line"
done <<<"$planted_found"
missed=0
for file in $(printf '%s\n' "${!planted_line[@]}" | LC_ALL=C sort); do
  if [ "${planted_got[$file]:-}" != "${planted_line[$file]}" ]; then
    printf "c-tree-read-bound: the median stage's search for a write of Deps.IssueTreePageSize finds it at the lines [%s] of %s, want the planted line %s alone\n" \
      "${planted_got[$file]:-}" "$file" "${planted_line[$file]}"
    missed=1
  fi
done
for file in $(printf '%s\n' "${!planted_got[@]}" | LC_ALL=C sort); do
  if [ -z "${planted_line[$file]:-}" ]; then
    printf "c-tree-read-bound: the median stage's search for a write of Deps.IssueTreePageSize finds it at the lines [%s] of %s, which writes none or is a test\n" \
      "${planted_got[$file]}" "$file"
    missed=1
  fi
done
if [ "$planted_read" -ne $(( ${#planted_line[@]} + 1 )) ]; then
  printf "c-tree-read-bound: the median stage's search for a write of Deps.IssueTreePageSize read %s planted Go files, want the %d outside the _test.go files\n" \
    "$planted_read" $(( ${#planted_line[@]} + 1 ))
  missed=1
fi
if [ "$missed" -ne 0 ]; then
  echo "c-tree-read-bound: the median stage's search for a write of Deps.IssueTreePageSize misses a planted write, so it cannot hold packages/envoy to none"
  echo "FAIL: tree-read-db-medians.sh: the search for a write of Deps.IssueTreePageSize misses a planted write, printed above"
  exit 1
fi

envoy_found="$(page_size_writes "$packages/envoy" packages/envoy)"
envoy_read=0
writes=0
while IFS=$'\t' read -r file line form text; do
  if [ "$file" = read ]; then
    envoy_read=$line
    continue
  fi
  printf 'c-tree-read-bound: a file outside _test.go sets Deps.IssueTreePageSize: %s:%s: %s: %s\n' "$file" "$line" "$form" "$text"
  writes=$((writes + 1))
done <<<"$envoy_found"
if [ "$writes" -ne 0 ]; then
  echo "FAIL: tree-read-db-medians.sh: a file outside _test.go sets Deps.IssueTreePageSize, each printed above"
  exit 1
fi
printf "c-tree-read-bound: no file outside _test.go writes Deps.IssueTreePageSize in a form the median stage's search finds: %d Go files of packages/envoy, the %d of them that name IssueTreePageSize read whole, and the search found the write of each of the %d planted forms on its line alone (%s)\n" \
  "$(find "$packages/envoy" -type f -name '*.go' ! -name '*_test.go' | wc -l)" "$envoy_read" "${#planted_line[@]}" \
  "$(printf '%s\n' "${!planted_line[@]}" | sed 's#^planted/planted_##; s#\.go$##; s#_#-#g' | LC_ALL=C sort | paste -sd, - | sed 's/,/, /g')"

# recorded_fault WHY: the recorded file is not the one the check names, so no pair is judged.
recorded_fault() {
  printf 'c-tree-read-bound: the recorded medians %s: %s\n' "$recorded" "$1"
  echo "FAIL: tree-read-db-medians.sh: no recorded median of head $recorded_head can be read, printed above"
  exit 1
}

if [ ! -f "$recorded" ] || [ ! -r "$recorded" ] || [ ! -s "$recorded" ]; then
  recorded_fault "no readable, non-empty file"
fi
fault="$(jq -rs --arg head "$recorded_head" --argjson jobs "$recorded_jobs" '
  if length != 1 then "it holds \(length) JSON values, not one"
  else .[0] |
    if type != "object" then "it holds no JSON object"
    elif .head != $head then "it names the head \(.head | tojson), not \($head)"
    elif .jobs != $jobs then "it names the Jobs \(.jobs | tojson), not \($jobs | tojson)"
    elif (.medians | type) != "object" or any(.medians[]; type != "object") then
      "its medians are no object of fixtures, each an object of filters"
    else empty end
  end' "$recorded" 2>&1)" || recorded_fault "jq reads no JSON in it: $fault"
[ -z "$fault" ] || recorded_fault "$fault"
# One line per recorded pair: the fixture, the filter and the median as the file writes it, or the
# JSON type of a value that is no number.
pairs="$(jq -r '.medians | to_entries[] | .key as $fixture | .value | to_entries[]
  | [$fixture, .key, (if (.value | type) == "number" then .value | tostring else "a " + (.value | type) end)]
  | @tsv' "$recorded")"
printf 'c-tree-read-bound: the recorded medians of head %s and the Jobs %s: %s\n' \
  "$recorded_head" "$recorded_jobs" "$recorded"

# The fixtures and the filters of the test's lines (skeletonShapes' labels and skeletonFilters'
# names), each line one pair.
fixtures="largest-plan most-comments most-blocks largest-spec"
filters="no-view kind spec verification plan decisions"

RECORDED_PAIRS="$pairs" awk -v fixtures="$fixtures" -v filters="$filters" -v recorded_file="$recorded" -v head="$recorded_head" '
function numeric(value) {
  return value ~ /^[0-9]+(\.[0-9]+)?$/
}
function median(a, b, c,    swap) {
  if (a > b) { swap = a; a = b; b = swap }
  if (b > c) { swap = b; b = c; c = swap }
  if (a > b) { swap = a; a = b; b = swap }
  return b
}
BEGIN {
  entries = split(ENVIRON["RECORDED_PAIRS"], entry, "\n")
  for (e = 1; e <= entries; e++) {
    split(entry[e], part, "\t")
    recorded[part[1] " " part[2]] = part[3]
  }
}
FNR == 1 {
  job++
  name[job] = FILENAME
}
{
  line = $0
  gsub(/\r/, "", line)
}
line ~ /--- PASS: TestTheTreeReadAnswersTheSkeletonWithinItsBounds / {
  passed[job] = 1
}
{
  at = index(line, "c-tree-read-bound: database time per reading: ")
  if (at == 0) {
    next
  }
  fields = split(substr(line, at), field, " ")
  if (fields != 9 || field[6] !~ /^fixture=/ || field[7] !~ /^read=/ || field[8] !~ /^old=/ || field[9] !~ /^new=/) {
    printf "c-tree-read-bound: %s holds a line of database time of another shape: %s\n", name[job], line
    bad = 1
    next
  }
  pair = substr(field[6], 9) " " substr(field[7], 6)
  count[job, pair]++
  old[job, pair] = substr(field[8], 5)
  new[job, pair] = substr(field[9], 5)
  seen[pair] = 1
}
END {
  for (job = 1; job <= 3; job++) {
    if (!passed[job]) {
      printf "c-tree-read-bound: %s holds no line --- PASS: TestTheTreeReadAnswersTheSkeletonWithinItsBounds\n", name[job]
      bad = 1
    }
  }
  named = split(fixtures, fixture, " ")
  read = split(filters, filter, " ")
  for (i = 1; i <= named; i++) {
    for (k = 1; k <= read; k++) {
      expected[fixture[i] " " filter[k]] = 1
    }
  }
  for (pair in seen) {
    if (!(pair in expected)) {
      split(pair, part, " ")
      printf "c-tree-read-bound: fixture=%s read=%s is a pair of no fixture and filter the check names\n", part[1], part[2]
      bad = 1
    }
  }
  for (pair in recorded) {
    if (!(pair in expected)) {
      split(pair, part, " ")
      printf "c-tree-read-bound: fixture=%s read=%s: %s records a median of a pair of no fixture and filter the check names\n", part[1], part[2], recorded_file
      bad = 1
    }
  }
  for (i = 1; i <= named; i++) {
    for (k = 1; k <= read; k++) {
      pair = fixture[i] " " filter[k]
      judged = 1
      for (job = 1; job <= 3; job++) {
        if (count[job, pair] == 0) {
          printf "c-tree-read-bound: fixture=%s read=%s: %s holds no old/new pair\n", fixture[i], filter[k], name[job]
          judged = 0
        } else if (count[job, pair] > 1) {
          printf "c-tree-read-bound: fixture=%s read=%s: %s holds %d pairs in one log, want one\n", fixture[i], filter[k], name[job], count[job, pair]
          judged = 0
        } else if (!numeric(old[job, pair]) || !numeric(new[job, pair])) {
          printf "c-tree-read-bound: fixture=%s read=%s: %s holds an unmeasured pair, old=%s new=%s\n", fixture[i], filter[k], name[job], old[job, pair], new[job, pair]
          judged = 0
        }
      }
      if (!(pair in recorded)) {
        printf "c-tree-read-bound: fixture=%s read=%s: %s records no median of it\n", fixture[i], filter[k], recorded_file
        judged = 0
      } else if (!numeric(recorded[pair])) {
        printf "c-tree-read-bound: fixture=%s read=%s: %s records %s as its median, not a number of milliseconds\n", fixture[i], filter[k], recorded_file, recorded[pair]
        judged = 0
      }
      if (!judged) {
        bad = 1
        continue
      }
      before = median(old[1, pair] + 0, old[2, pair] + 0, old[3, pair] + 0)
      now = median(new[1, pair] + 0, new[2, pair] + 0, new[3, pair] + 0)
      recorded_ms = recorded[pair] + 0
      within = now <= 2 * recorded_ms || (recorded_ms < 2 && now <= recorded_ms + 1)
      verdict = "within the bound"
      if (!within) {
        verdict = "over the bound: the new median is above twice the recorded median, and not within 1 ms above a recorded median under 2 ms"
        bad = 1
      }
      printf "c-tree-read-bound: fixture=%s read=%s: old median %.3f ms (%s, %s, %s), new median %.3f ms (%s, %s, %s), recorded median %.3f ms: %s\n", \
        fixture[i], filter[k], before, old[1, pair], old[2, pair], old[3, pair], now, new[1, pair], new[2, pair], new[3, pair], recorded_ms, verdict
    }
  }
  if (bad) {
    print "FAIL: tree-read-db-medians.sh: a pair is missing, duplicated, unmeasured, unrecorded or over the bound of its recorded median, each printed above"
    exit 1
  }
  printf "PASS: tree-read-db-medians.sh complete: %d fixtures and %d filters, each new median within the bound of its recorded median of head %s\n", named, read, substr(head, 1, 10)
}
' "$@"
