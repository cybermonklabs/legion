#!/usr/bin/env bash
# Scratch only, never merged: run //:jj_pin_attestation_test on this tree (M0), then on copies of
# jj-pin-attestation.sh that each turn one rule of member_check off, and say which checks of the
# harness each copy fails. Each copy changes the head's own lines, each found exactly once, so a
# copy that no longer applies stops here rather than passing as a copy of the head. A copy marked
# "exit" must fail the exit check of its case, the case no other rule refuses; the others must fail
# some check of their case.
# usage: scratch-10266-kit.sh [copy...]   (default: every copy)
set -uo pipefail

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
bin=$(mktemp -d)
ci_tools_fetch bazel "$bin/bazel" || exit 3
chmod 755 "$bin/bazel"
export PATH=$bin:$PATH

script=.github/scripts/jj-pin-attestation.sh
saved=$(mktemp)
cp -p "$script" "$saved"
logs=$(mktemp -d)
flags=(--config=ci --nocache_test_results --spawn_strategy=worker,processwrapper-sandbox,local)
testlogs=$(bazel info "${flags[@]}" bazel-testlogs) || exit 3
test_log=$testlogs/jj_pin_attestation_test/test.log

# copy|the harness case label it must fail at|exit when it must fail that case's exit check
copies=(
  "M0||"
  "T|a hard link beside a regular ./jj|exit"
  "M|a second ./jj whose header magic is 'ustar 0'|"
  "A|a second ./jj whose old-GNU header sets its atime field|"
  "C|a second ./jj whose old-GNU header sets its ctime field|"
  "Z|a second ./jj after the end-of-archive blocks|"
  "L|a second ./jj whose mtime field Python's tar reader stops at|exit"
  "D|a directory of size 1024, then a second ./jj whose devmajor field Python's tar reader stops at|exit"
  "S|a regular entry ./x/ whose data holds the header of a second ./jj|exit"
  "J1|a row whose primary_member and digest name the archive's other file, ./NOTICE|exit"
  "J2|the one entry Bazel extracts to ./jj, written jj|exit"
  "X|a hard link whose name holds a carriage return, a line feed and a %|"
  "R|./jj a directory|"
  "N3|./jj written twice|"
  "K|a second ./jj behind a header with a bad checksum|"
  "O|a second ./jj whose size field is no octal number|"
  "E|a stream that ends right after ./jj's data block, with no end-of-archive block|exit"
  "N1|only the digest moved, the release, its archive and its bundle kept|"
  "N5|./jj beside /jj, which Bazel extracts to the same path|"
  "N6|an entry ../jj|"
  "K1|on a merged range, with the pyyaml row moved|"
  "K2|gh moved with the pin|"
  "K4|pyyaml moved with the pin|"
  "K4R|pyyaml moved with the pin|"
)
if [ "$#" -gt 0 ]; then
  chosen=()
  for entry in "${copies[@]}"; do
    for want in "$@"; do
      [ "${entry%%|*}" != "$want" ] || chosen+=("$entry")
    done
  done
  copies=("${chosen[@]}")
fi

verdicts=()
bad=0
for entry in "${copies[@]}"; do
  copy=${entry%%|*}
  rest=${entry#*|}
  expected=${rest%%|*}
  mode=${rest#*|}
  cp -p "$saved" "$script"
  echo
  echo "kit: ===== $copy ====="
  if [ "$copy" != M0 ] && ! python3 - "$script" "$copy" <<'PY'; then
import sys

path, copy = sys.argv[1:]
PATCHES = {
    "T": [("        if kind not in (tarfile.REGTYPE, tarfile.DIRTYPE):\n", "        if False:\n")],
    "M": [("        if magic != tarfile.GNU_MAGIC:\n", "        if False:\n")],
    "A": [('        if block[345:357].strip(b"\\0"):\n', "        if False:\n")],
    "C": [('        if block[357:369].strip(b"\\0"):\n', "        if False:\n")],
    "Z": [('    if any(chunk.strip(b"\\0") for chunk in iter(lambda: stream.read(1 << 20), b"")):\n', "    if False:\n")],
    "L": [("            if [entry.offset for entry in listed] != [at for at, _ in walked]:\n", "            if False:\n")],
    "D": [("        if kind == tarfile.DIRTYPE and size:\n", "        if False:\n")],
    "J1": [('if member != "./jj":\n', "if False:\n")],
    "J2": [("            if entry.name != member:\n", "            if False:\n")],
    "X": [('    escaped = why.replace("%", "%25").replace("\\r", "%0D").replace("\\n", "%0A")\n', "    escaped = why\n")],
    "R": [("            if not entry.isreg():\n", "            if False:\n")],
    "N3": [
        ("            if len(entries) != 1:\n", "            if not entries:\n"),
        ("            (entry,) = entries\n", "            entry = entries[-1]\n"),
    ],
    "K": [("        if octal(block[148:156]) != 256 + sum(block[:148]) + sum(block[156:]):\n", "        if False:\n")],
    "O": [("        if size is None:\n", "        if False:\n")],
    "E": [("        if len(block) < tarfile.BLOCKSIZE:\n", "        if False:\n")],
    "N1": [('    member_check "$row" "$archive" "$asset" "$sha256" "${members[$row]}" "${digests[$row]}" || failed=1\n', "    :\n")],
    "N5": [('    path = posixpath.normpath(name.lstrip("/"))\n', "    path = posixpath.normpath(name)\n")],
    "N6": [('    return None if path == ".." or path.startswith("../") else path\n', "    return path\n")],
    "K1": [('  if [ "$base_kind" = pull-request ]; then\n', "  if true; then\n")],
    "K2": [('  if [ "$base_kind" = pull-request ]; then\n', "  if false; then\n")],
    "K4": [('decision=$(CI_TOOLS_LINE_READER="$ci_tools_line_reader" python3 -I - ', 'decision=$(CI_TOOLS_LINE_READER="$ci_tools_line_reader" python3 - ')],
    "K4R": [('decision=$(CI_TOOLS_LINE_READER="$ci_tools_line_reader" python3 -I - ', 'decision=$(CI_TOOLS_LINE_READER="$ci_tools__reader" python3 - ')],
    "S": [('        if kind == tarfile.REGTYPE and written.endswith(b"/"):\n', "        if False:\n")],
}
with open(path, encoding="utf-8") as handle:
    text = handle.read()
for old, new in PATCHES[copy]:
    if text.count(old) != 1:
        sys.exit(f"kit: {copy}: {old!r} is not in {path} exactly once, {text.count(old)} times")
    line = text[:text.index(old)].count("\n") + 1
    print(f"kit: {copy}: {path}:{line}: {old.strip()}  ->  {new.strip()}")
    text = text.replace(old, new)
with open(path, "w", encoding="utf-8") as handle:
    handle.write(text)
PY
    echo "kit: $copy: NOT APPLIED"
    verdicts+=("$copy NOT-APPLIED")
    bad=1
    continue
  fi
  rm -f "$test_log"
  started=$SECONDS
  status=0
  bazel test "${flags[@]}" //:jj_pin_attestation_test > "$logs/$copy.bazel" 2>&1 || status=$?
  grep -E '^//:jj_pin_attestation_test ' "$logs/$copy.bazel" || tail -n 30 "$logs/$copy.bazel"
  [ -f "$test_log" ] || { mkdir -p "${test_log%/*}" && : > "$test_log"; }
  results=$(grep -m 1 '^Results:' "$test_log" || echo 'Results: none')
  echo "kit: $copy: bazel test exited $status after $((SECONDS - started)) s; $results"
  awk '
    /^    \| / { if (checked) { said = ""; checked = 0 } }
    /^    \| (::error::|Traceback|[A-Za-z]*Error)/ { said = substr($0, 7) }
    /^  (PASS|FAIL): / { checked = 1 }
    /^  (PASS|FAIL): .*: exits [0-9]+$/ { label = substr($0, 9) }
    /^  FAIL: / {
      print "kit:   failed [" label "] " substr($0, 9)
      print "kit:     the script said: " (said == "" ? "no refusal" : said)
    }
  ' "$test_log" | tee "$logs/$copy.fails"
  if [ "$copy" = M0 ]; then
    if [ "$status" -eq 0 ] && [[ $results =~ ^Results:\ [0-9]+\ passed,\ 0\ failed$ ]]; then
      verdicts+=("M0 PASSES the harness: $results")
    else
      verdicts+=("M0 DOES NOT PASS the harness: exit $status, $results")
      bad=1
    fi
  elif [ "$status" -eq 3 ] && grep -qF "failed [$expected: exits" "$logs/$copy.fails" &&
    { [ "$mode" != exit ] || grep -qF "failed [$expected: exits 1] $expected: exits 1" "$logs/$copy.fails"; }; then
    if [ "$mode" = exit ]; then
      verdicts+=("$copy FAILS the harness at the exit of '$expected' ($results)")
    else
      verdicts+=("$copy FAILS the harness at '$expected' ($results)")
    fi
  else
    verdicts+=("$copy DOES NOT FAIL at ${mode:+the exit of }'$expected': exit $status, $results")
    bad=1
  fi
done
cp -p "$saved" "$script"
bazel shutdown > /dev/null 2>&1

echo
echo "kit: ===== verdicts ====="
printf 'kit: %s\n' "${verdicts[@]}"
exit "$bad"
