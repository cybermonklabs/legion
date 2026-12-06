#!/usr/bin/env bash
# Tests that two pull requests that each add a job to the CI router beside a different job edit no
# line in common, and .github/scripts/ci-router-carry, which carries a branch made before into that
# layout.
#
# Each case builds a git repository from this tree's tracked files (the whole tree, or .github
# alone where the case reads nothing else) and commits it as main, then branches off it:
#   - two branches each add a caller-local gated job and its own gate file beside different
#     existing jobs, and their merge is clean;
#   - the control: the same two additions over a base that still carries the old env lists, each
#     appending its entry to CI_OK_SELECTED_BY as the old recipe did, conflict;
#   - a branch made over the old layout, which adds a job to the env lists, two TAG_RUNS entries and
#     a SHARED_FILE entry to ci_job_reads.py, edits one TAG_RUNS entry and removes another, merges
#     main and stops in conflict in both files; ci-router-carry resolves both, writes one added
#     entry into the list of its gate file and the other, whose gate file binds no TAG_RUNS, as a
#     list of its own, writes the edited one into its gate file as the branch wrote it and takes
#     main's copy of it out under main's comment, takes the removed one out with the list it leaves
#     empty and the comment above that, drops the rest, stages every file and leaves nothing
#     unmerged, and a second run from below the root finds nothing to carry;
#   - a branch that rewords the comment above an old env list: the carry takes the comment out with
#     the list, and the merge is clean;
#   - a branch that edits a TAG_RUNS entry main changed too, and one that removes an entry main
#     wrote beside other code: the carry finds no copy of main's to take out on lines of its own,
#     says so, names the gate file, and exits 1;
#   - a branch that adds an entry whose gate file is not found, one that deletes a file main
#     changed, and one that changes only the comment above an entry: the carry says so for each,
#     names the entry or the file, and exits 1;
#   - a conflict the carry leaves: it names the command that stages the file once it is resolved,
#     and that command runs from below the root;
#   - a rebase onto main: the carry refuses it, says to merge main instead, and writes nothing.
# Every historical refusal remains exercised. Current additions write caller-local conditions;
# the historical fixtures explicitly reconstruct output tables where they need the old layout.
#
# It needs git, yq, jq, a python3 with PyYAML, and go for the check's case.
#
# Run from anywhere: .github/scripts/ci-router-carry.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# commit <root> <message> [<flag>...]: a commit under the harness's own name.
commit() { git -C "$1" -c user.name=harness -c user.email=harness@example.invalid commit -q -m "$2" "${@:3}"; }

# tree <name> [<pathspec>]: a repository holding this tree's tracked files under <pathspec> (all of
# them when none is given), committed on main. Echoes its root.
tree() {
  local root="$work/$1"
  mkdir -p "$root"
  (cd "$repo" && git ls-files -z -- "${2:-.}" | tar --null -T - -cf -) | tar -xf - -C "$root"
  git -C "$root" init -q -b main
  git -C "$root" add -A
  commit "$root" base
  echo "$root"
}

# add_job <root> <job> <beside>: add a caller-local gated job and its ci-ok dependency
# in key order, checking that the existing <beside> job is present.
add_job() {
  python3 - "$1" "$2" "$3" <<'PY'
import re, sys
from pathlib import Path
root, job, beside = sys.argv[1:4]
output = job.replace("-", "_")
ci = Path(root, ".github/workflows/ci.yaml")
def index(lines, pattern, start=0):
    for i in range(start, len(lines)):
        if re.match(pattern, lines[i]):
            return i
    raise SystemExit(f"add_job: no line matches {pattern}")
lines = ci.read_text().splitlines(keepends=True)
ci_ok = index(lines, r"^  ci-ok:(?:\s+#.*)?$")
needs = index(lines, r"^    needs:$", ci_ok)
needs_end = next(i for i in range(needs + 1, len(lines)) if re.match(r"^    \S", lines[i]))
entries = [(match[1], i) for i in range(needs + 1, needs_end)
           if (match := re.match(r"^      - ([\w-]+)(?:\s+#.*)?$", lines[i]))]
assert any(name == beside for name, _ in entries), f"ci-ok does not need {beside}"
following = next((at for name, at in entries if name.encode() > job.encode()), None)
if following is None:
    lines.insert(entries[-1][1] + 1, f"\n      - {job}\n")
else:
    lines.insert(following, f"      - {job}\n\n")
jobs = index(lines, r"^jobs:$")
keys = [(match[1], i) for i in range(jobs + 1, len(lines))
        if (match := re.match(r"^  ([\w-]+):", lines[i]))]
assert any(name == beside for name, _ in keys), f"router has no job {beside}"
end = next((at for name, at in keys if name.encode() > job.encode()), len(lines))
while end > jobs + 1 and lines[end - 1].startswith("  #"):
    end -= 1
block = f"""
  {job}:
    needs: changes
    if: (fromJSON(needs.changes.outputs.scope || '{{}}').{output} && 'true' || fromJSON(needs.changes.outputs.filter_verdicts || '{{}}').{output}) == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    permissions:
      contents: read
      actions: read
      checks: write
    steps:
      - name: Say which job this is
        run: echo {job}
      - name: Report ci-ok when this job decides a merge-group run
        if: always()
        uses: ./.github/actions/ci-ok-report
        with:
          changes: ${{{{ toJSON(needs.changes) }}}}
          job-status: ${{{{ job.status }}}}
"""
lines.insert(end, block + "\n")
ci.write_text("".join(lines))
Path(root, f".github/ci-gates/{job}.py").write_text(
    f'# A job the carry harness adds: its steps are ci.yaml\'s own.\n'
    f'GATE = gate("{output}", "{job}", workflow=CI, reads=CI_SELF)\n')
PY
}

# branch <root> <name> <job> <beside>: a branch off main that adds the job, committed.
branch() {
  git -C "$1" checkout -q -b "$2" main
  add_job "$1" "$3" "$4"
  git -C "$1" add -A
  commit "$1" "$2"
}

# merged <root>: merges branch two into branch one, as the second pull request merges main after
# the first landed; sets merge_status and conflicts (the unmerged paths).
merged() {
  git -C "$1" checkout -q one
  set +e
  git -C "$1" -c user.name=harness -c user.email=harness@example.invalid merge -q --no-edit two >/dev/null 2>&1
  merge_status=$?
  set -e
  conflicts=$(git -C "$1" diff --name-only --diff-filter=U)
}

# old_env <root>: the three env lists the router carried before ci-ok read the classes off the
# jobs, written as they were, with the `# why:` lines main's last copy kept above two of them, from
# the classes of the tree's own ci.yaml.
old_env() {
  local root=$1 classes
  classes=$("$root/.github/scripts/ci-ok-classes.sh" "$root/.github/workflows/ci.yaml")
  python3 - "$root/.github/workflows/ci.yaml" "$classes" <<'PY'
import json, sys
from pathlib import Path
path, classes = Path(sys.argv[1]), json.loads(sys.argv[2])
notes = ".github/ci-notes/ci.md"
def block(name, value, why):
    body = json.dumps(value, indent=2).splitlines()
    return f"  # why: {notes}#{why}\n  {name}: |\n" + "".join(f"    {line}\n" for line in body)
text = path.read_text()
old = (block("CI_OK_SELECTED_BY", {job: value["key"] for job, value in classes["selected_by"].items()},
             "what-ci_ok_selected_by-holds-and-which-programs-read-it")
       + f"  CI_OK_PULL_REQUEST_ONLY: '{json.dumps(classes['pull_request_only'])}'\n"
       + block("CI_OK_ALWAYS_RUN", classes["always_run"], "the-jobs-that-run-on-every-change"))
if "\nenv:\n" in text:
    text = text.replace("\nenv:\n", "\nenv:\n" + old, 1)
else:
    assert "\njobs:\n" in text, "historical router needs its jobs mapping"
    text = text.replace("\njobs:\n", "\nenv:\n" + old + "\njobs:\n", 1)
path.write_text(text)
PY
}

# old_entry <root> <job> <output>: the old recipe's entry for a job: its line appended to
# CI_OK_SELECTED_BY, after the entry that was last.
old_entry() {
  python3 - "$1/.github/workflows/ci.yaml" "$2" "$3" <<'PY'
import re, sys
from pathlib import Path
path, job, output = Path(sys.argv[1]), sys.argv[2], sys.argv[3]
lines = path.read_text().splitlines(keepends=True)
start = next(i for i, line in enumerate(lines) if line.startswith("  CI_OK_SELECTED_BY:"))
close = next(i for i in range(start, len(lines)) if lines[i] == "    }\n")
lines[close - 1] = lines[close - 1].rstrip("\n") + ",\n"
lines.insert(close, f'      "{job}": "{output}"\n')
path.write_text("".join(lines))
PY
}

# old_output <root> <job>: historical fixtures alone author the removed output copies.
old_output() {
  python3 - "$1" "$2" <<'PY'
import re, sys
from pathlib import Path
root, job = Path(sys.argv[1]), sys.argv[2]
output = job.replace("-", "_")
host = root / ".github/workflows/ci-job-ci-filters.yaml"
text = host.read_text()
for marker, entry in (
    ("    outputs:\n", f"      {output}: ${{{{ steps.scope.outputs.{output} && 'true' || steps.filter.outputs.{output} }}}}\n"),
    ("    outputs:\n", f"      {output}:\n        value: ${{{{ jobs.changes.outputs.{output} }}}}\n"),
):
    # The job outputs are the last such block; workflow_call's are the first.
    at = text.rfind(marker) if "steps." in entry else text.find(marker)
    assert at >= 0, "historical host has no output block"
    at += len(marker)
    text = text[:at] + entry + text[at:]
host.write_text(text)
ci = root / ".github/workflows/ci.yaml"
text = ci.read_text()
text = re.sub(rf"(^  {re.escape(job)}:\n.*?    if: )[^\n]+",
              lambda m: m[1] + f"needs.changes.outputs.{output} == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')",
              text, count=1, flags=re.M | re.S)
ci.write_text(text)
PY
}

echo "case: two jobs added beside two different jobs merge cleanly"
root=$(tree additions .github)
branch "$root" one conflicts-script-carry-one conflicts-script
branch "$root" two pi-shared-carry-two pi-shared
merged "$root"
check "the merge exits 0" "$(is "$merge_status" 0)"
check "  and leaves no path unmerged" "$(is "$conflicts" "")"
for job in conflicts-script-carry-one pi-shared-carry-two; do
  output=${job//-/_}
  condition=$(yq -r ".jobs[\"$job\"].if" "$root/.github/workflows/ci.yaml")
  check "  $job owns its guarded scope/filter formula" \
    "$(is "$condition" "(fromJSON(needs.changes.outputs.scope || '{}').$output && 'true' || fromJSON(needs.changes.outputs.filter_verdicts || '{}').$output) == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')")"
done
classes=$("$script_dir/ci-ok-classes.sh" "$root/.github/workflows/ci.yaml")
check "  ci-ok reads each job's selector key" \
  "$(is "$(jq -c '[.selected_by["conflicts-script-carry-one"].key, .selected_by["pi-shared-carry-two"].key]' <<<"$classes")" '["conflicts_script_carry_one","pi_shared_carry_two"]')"
check "  and names no job it cannot class" "$(is "$(jq -c .unclassified <<<"$classes")" '{}')"
check "  and both jobs are in ci-ok's needs:" \
  "$(is "$(yq -o=json '.jobs["ci-ok"].needs' "$root/.github/workflows/ci.yaml" | jq -c '[.[] | select(. == "conflicts-script-carry-one" or . == "pi-shared-carry-two")]')" '["conflicts-script-carry-one","pi-shared-carry-two"]')"

echo "case: the same two jobs over the old env lists conflict"
root=$(tree old-additions .github)
old_env "$root"
git -C "$root" add -A
commit "$root" "the old env lists"
branch "$root" one conflicts-script-carry-one conflicts-script
old_entry "$root" conflicts-script-carry-one conflicts_script_carry_one
commit "$root" "the old recipe's entry" -a
branch "$root" two pi-shared-carry-two pi-shared
old_entry "$root" pi-shared-carry-two pi_shared_carry_two
commit "$root" "the old recipe's entry" -a
merged "$root"
check "the merge fails (control)" "$(is "$merge_status" 1)"
check "  in ci.yaml, where both appended to CI_OK_SELECTED_BY" "$(is "$conflicts" .github/workflows/ci.yaml)"

# old_layout <root>: branch `old`, the router as it was before the change: the three env lists, and
# ci_job_reads.py's SHARED_FILE and TAG_RUNS, the latter holding broker-multiprocess's and
# envoy-infra-go's entries word for word as their gate files hold them now, which bind none; and
# branch `landed`, main after the change: `old` with this tree's ci.yaml, ci_job_reads.py and
# those two gate files.
old_layout() {
  local root=$1
  git -C "$root" checkout -q -b old main
  old_env "$root"
  python3 - "$root" <<'PY'
import ast, sys
from pathlib import Path
root = Path(sys.argv[1])
elements = []
for name in ("broker-multiprocess", "envoy-infra-go"):
    gate = root / ".github/ci-gates" / f"{name}.py"
    text = gate.read_text()
    lines = text.splitlines(keepends=True)
    node = next(n for n in ast.parse(text).body
                if isinstance(n, ast.Assign) and getattr(n.targets[0], "id", "") == "TAG_RUNS")
    elements += ["".join(lines[e.lineno - 1:e.end_lineno]).rstrip().rstrip(",") + ",\n" for e in node.value.elts]
    first = node.lineno
    while first > 1 and lines[first - 2].startswith("#"):
        first -= 1
    gate.write_text("".join(lines[:first - 1] + lines[node.end_lineno:]).rstrip("\n") + "\n")
reads = root / ".github/scripts/ci_job_reads.py"
text = reads.read_text()
old = ('# Each job whose steps are in another job\'s called file.\nSHARED_FILE = {\n    "tooling-checks": "test",\n}\n\n\n'
       '# One entry per tag step that passes -run.\nTAG_RUNS = [\n' + "".join(elements) + ']\n\n\n')
module = ast.parse(text)
loaded = next(n for n in module.body if isinstance(n, ast.Assign)
              and isinstance(n.value, ast.Call) and getattr(n.value.func, "id", "") == "load_gate_files")
lines = text.splitlines(keepends=True)
assignment = "".join(lines[loaded.lineno - 1:loaded.end_lineno])
assert "TAG_RUNS" in assignment, "the loader assignment must bind historical TAG_RUNS"
lines[loaded.lineno - 1:loaded.end_lineno] = [old + assignment.replace(", TAG_RUNS", "", 1)]
text = "".join(lines)
reads.write_text(text)
PY
  git -C "$root" add -A
  commit "$root" "the old layout"
  git -C "$root" checkout -q -b landed old
  git -C "$root" checkout -q main -- .github/workflows/ci.yaml .github/scripts/ci_job_reads.py \
    .github/ci-gates/broker-multiprocess.py .github/ci-gates/envoy-infra-go.py
  commit "$root" "the change" -a
}

# edit_entries <root>: the branch's edits of the old module's TAG_RUNS: broker-multiprocess's note
# edited, and envoy-infra-go's entry removed.
edit_entries() {
  python3 - "$1/.github/scripts/ci_job_reads.py" <<'PY'
import ast, sys
from pathlib import Path
path = Path(sys.argv[1])
text = path.read_text()
node = next(n for n in ast.parse(text).body if isinstance(n, ast.Assign) and getattr(n.targets[0], "id", "") == "TAG_RUNS")
entry = next(e for e in node.value.elts if ast.literal_eval(e.args[0]) == "broker_multiprocess")
note = entry.args[5]
lines = text.splitlines(keepends=True)
first = sum(map(len, lines[:note.lineno - 1])) + note.col_offset
last = sum(map(len, lines[:note.end_lineno - 1])) + note.end_col_offset
text = text[:first] + "(" + text[first:last] + " + " + repr(", the branch's edit") + ")" + text[last:]
lines = text.splitlines(keepends=True)
node = next(n for n in ast.parse(text).body if isinstance(n, ast.Assign) and getattr(n.targets[0], "id", "") == "TAG_RUNS")
gone = next(e for e in node.value.elts if ast.literal_eval(e.args[0]) == "envoy_infra_go")
path.write_text("".join(lines[:gone.lineno - 1] + lines[gone.end_lineno:]))
PY
}

# merge_landed <root>: merges `landed` into the branch checked out; sets stopped.
merge_landed() {
  set +e
  git -C "$1" -c user.name=harness -c user.email=harness@example.invalid merge -q --no-edit landed >/dev/null 2>&1
  stopped=$?
  set -e
}

# tag_runs_of <gate file>: how many TagRun entries the file binds.
tag_runs_of() {
  python3 - "$1" <<'PY'
import ast, sys
from pathlib import Path
tree = ast.parse(Path(sys.argv[1]).read_text())
print(sum(len(n.value.elts) for n in tree.body if isinstance(n, ast.Assign) and getattr(n.targets[0], "id", "") == "TAG_RUNS"))
PY
}

# comment_above <gate file>: the comment lines directly above the file's TAG_RUNS.
comment_above() {
  python3 - "$1" <<'PY'
import ast, sys
from pathlib import Path
text = Path(sys.argv[1]).read_text()
lines = text.splitlines()
node = next(n for n in ast.parse(text).body if isinstance(n, ast.Assign) and getattr(n.targets[0], "id", "") == "TAG_RUNS")
first = node.lineno - 1
while first > 0 and lines[first - 1].startswith("#"):
    first -= 1
print("\n".join(lines[first:node.lineno - 1]))
PY
}

# carry <dir>: ci-router-carry run from <dir>; sets carried (what it printed) and carry_status.
carry() {
  set +e
  carried=$(cd "$1" && "$script_dir/ci-router-carry" 2>&1)
  carry_status=$?
  set -e
}

echo "case: ci-router-carry carries a branch made over the old layout"
root=$(tree carry .github)
old_layout "$root"
git -C "$root" checkout -q -b mine old
add_job "$root" carry-one conflicts-script
old_output "$root" carry-one
old_entry "$root" carry-one carry_one
edit_entries "$root"
python3 - "$root/.github/scripts/ci_job_reads.py" <<'PY'
import sys
from pathlib import Path
path = Path(sys.argv[1])
text = path.read_text()
shared = '    "tooling-checks": "test",\n'
assert shared in text, "the old module's SHARED_FILE has no tooling-checks entry to add beside"
text = text.replace(shared, shared + '    "carry-one": "conflicts-script",\n', 1)
added = ('    # The branch\'s own pairing, which the carry moves into the gate file of its filter.\n'
         '    TagRun("dispatch_multiprocess", "dispatch-multiprocess", DISPATCH_MP_STEP, "envoy_go", "envoy-go",\n'
         '           "the branch\'s note: envoy-go runs ./cmd/dispatch untagged",\n'
         '           job_file("dispatch-multiprocess")),\n'
         '    # A pairing of a filter whose gate file binds no TAG_RUNS yet, which the carry writes as a list\n'
         '    # of its own there.\n'
         '    TagRun("daemon_go_tests", "daemon-go", "Test a tag of the daemon", "daemon_go_tests", "daemon-go",\n'
         '           "the branch\'s new list: daemon-go runs ./internal/daemon untagged",\n'
         '           job_file("daemon-go")),\n')
import ast
node = next(n for n in ast.parse(text).body
            if isinstance(n, ast.Assign) and getattr(n.targets[0], "id", "") == "TAG_RUNS")
lines = text.splitlines(keepends=True)
lines.insert(node.end_lineno - 1, added)
text = "".join(lines)
path.write_text(text)
PY
git -C "$root" add -A
commit "$root" "a job by the old recipe"
merge_landed "$root"
check "the merge of main stops (control)" "$(is "$stopped" 1)"
check "  in both files" "$(is "$(git -C "$root" diff --name-only --diff-filter=U | tr '\n' ' ')" \
  '.github/scripts/ci_job_reads.py .github/workflows/ci.yaml ')"
carry "$root"
check "ci-router-carry exits 0" "$(is "$carry_status" 0)"
check "  and leaves no path unmerged" "$(is "$(git -C "$root" diff --name-only --diff-filter=U)" "")"
check "  and no conflict marker in either file" \
  "$(is "$(grep -c '^<<<<<<<\|^>>>>>>>' "$root/.github/workflows/ci.yaml" "$root/.github/scripts/ci_job_reads.py" | awk -F: '{s += $2} END {print s}')" 0)"
check "  ci.yaml's env binds none of the old lists" \
  "$(is "$(yq -o=json '(.env // {}) | keys' "$root/.github/workflows/ci.yaml" | jq -c 'map(select(startswith("CI_OK_")))')" '[]')"
check "  and keeps the branch's job" "$(is "$(yq -r '.jobs["carry-one"].needs' "$root/.github/workflows/ci.yaml")" changes)"
check "  ci_job_reads.py binds neither table" \
  "$(is "$(grep -c '^SHARED_FILE = \|^TAG_RUNS = ' "$root/.github/scripts/ci_job_reads.py" || true)" 0)"
check "  the branch's TAG_RUNS entry is in its filter's gate file" \
  "$(is "$(grep -c "the branch's note" "$root/.github/ci-gates/dispatch-multiprocess.py")" 1)"
check "  and staged" "$(is "$(git -C "$root" diff --name-only -- .github/ci-gates/dispatch-multiprocess.py)" "")"
git -C "$root" show landed:.github/ci-gates/daemon-go.py > "$work/landed-daemon-go.py"
check "  an entry it added whose filter's gate file binds no TAG_RUNS is written there as a list of its own (control: main's binds none)" \
  "$(is "$(tag_runs_of "$work/landed-daemon-go.py") $(tag_runs_of "$root/.github/ci-gates/daemon-go.py") $(grep -c "the branch's new list" "$root/.github/ci-gates/daemon-go.py")" "0 1 1")"
check "  and staged" "$(is "$(git -C "$root" diff --name-only -- .github/ci-gates/daemon-go.py)" "")"
check "  the entry the branch edited is in its gate file once, as the branch wrote it" \
  "$(is "$(tag_runs_of "$root/.github/ci-gates/broker-multiprocess.py") $(grep -c "the branch's edit" "$root/.github/ci-gates/broker-multiprocess.py")" "1 1")"
git -C "$root" show landed:.github/ci-gates/broker-multiprocess.py > "$work/landed-broker-multiprocess.py"
check "  under main's comment above that list" \
  "$(is "$(comment_above "$root/.github/ci-gates/broker-multiprocess.py")" "$(comment_above "$work/landed-broker-multiprocess.py")")"
check "  the entry the branch removed is gone from its gate file" \
  "$(is "$(tag_runs_of "$root/.github/ci-gates/envoy-infra-go.py")" 0)"
check "  and the list it left empty is gone with its assignment and the comment above it" \
  "$(is "$(git -C "$root" diff old -- .github/ci-gates/envoy-infra-go.py)" "")"
check "  both gate files staged" \
  "$(is "$(git -C "$root" diff --name-only -- .github/ci-gates/broker-multiprocess.py .github/ci-gates/envoy-infra-go.py)" "")"
check "  it names the entry it took out" \
  "$(contains "$carried" "took out of .github/ci-gates/envoy-infra-go.py the TAG_RUNS entry the branch changed or removed")"
check "  it names the dropped SHARED_FILE entry" "$(contains "$carried" "dropped the branch's SHARED_FILE entry \"carry-one\"")"
check "  the branch's job owns its complete carried selection formula" \
  "$(is "$(yq -r '.jobs["carry-one"].if' "$root/.github/workflows/ci.yaml")" "(fromJSON(needs.changes.outputs.scope || '{}').carry_one && 'true' || fromJSON(needs.changes.outputs.filter_verdicts || '{}').carry_one) == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')")"
check "  ci-ok reads the carried job's selector key" \
  "$(is "$("$script_dir/ci-ok-classes.sh" "$root/.github/workflows/ci.yaml" | jq -r '.selected_by["carry-one"].key')" carry_one)"
check "a second run, from a directory below the root, finds nothing to carry" \
  "$(contains "$(cd "$root/.github" && "$script_dir/ci-router-carry" 2>&1)" '^nothing to carry')"

echo "case: an entry the branch edited that main changed too is left for a hand"
root=$(tree carry-left .github)
old_layout "$root"
git -C "$root" checkout -q landed
python3 - "$root/.github/ci-gates/broker-multiprocess.py" <<'PY'
import ast, sys
from pathlib import Path
path = Path(sys.argv[1])
text = path.read_text()
node = next(n for n in ast.parse(text).body if isinstance(n, ast.Assign) and getattr(n.targets[0], "id", "") == "TAG_RUNS")
note = node.value.elts[0].args[5]
lines = text.splitlines(keepends=True)
first = sum(map(len, lines[:note.lineno - 1])) + note.col_offset
last = sum(map(len, lines[:note.end_lineno - 1])) + note.end_col_offset
path.write_text(text[:first] + "(" + text[first:last] + " + " + repr(", main's edit") + ")" + text[last:])
PY
commit "$root" "main edits the entry" -a
git -C "$root" checkout -q -b mine old
edit_entries "$root"
commit "$root" "the branch edits the entry" -a
merge_landed "$root"
check "the merge of main stops (control)" "$(is "$stopped" 1)"
carry "$root"
check "ci-router-carry exits 1" "$(is "$carry_status" 1)"
check "  naming the entry no gate file holds as the merge base wrote it" \
  "$(contains "$carried" "^LEFT: the branch changed or removed a TAG_RUNS entry that no gate file holds as the merge base wrote it")"
check "  and the gate file to edit by hand" "$(contains "$carried" "\.github/ci-gates/broker-multiprocess\.py")"

echo "case: an entry main wrote beside other code is left for a hand"
# Main's copy of an entry goes out by its own lines alone: one that shares a line with other code,
# here the list's opening, cannot, and the carry says so rather than cut that code out with it.
root=$(tree carry-alone .github)
old_layout "$root"
git -C "$root" checkout -q landed
python3 - "$root/.github/ci-gates/envoy-infra-go.py" <<'PY'
import sys
from pathlib import Path
path = Path(sys.argv[1])
text = path.read_text()
opening = "TAG_RUNS = [\n    TagRun("
assert opening in text, "envoy-infra-go.py's TAG_RUNS does not open on a line of its own"
path.write_text(text.replace(opening, "TAG_RUNS = [TagRun(", 1))
PY
commit "$root" "main writes the entry on the list's first line" -a
git -C "$root" checkout -q -b mine old
edit_entries "$root"
commit "$root" "the branch removes the entry" -a
merge_landed "$root"
check "the merge of main stops (control)" "$(is "$stopped" 1)"
carry "$root"
check "ci-router-carry exits 1" "$(is "$carry_status" 1)"
check "  naming the entry no gate file holds on lines of its own" \
  "$(contains "$carried" "^LEFT: the branch changed or removed a TAG_RUNS entry that no gate file holds as the merge base wrote it, on lines of its own")"
check "  and leaves that gate file as main wrote it" \
  "$(is "$(git -C "$root" diff landed -- .github/ci-gates/envoy-infra-go.py)" "")"

# old_tag_runs <root> <text> [<before>]: <text> written into the old module's TAG_RUNS, right
# before its entry whose filter is <before>, or before the list closes when none is given.
old_tag_runs() {
  python3 - "$1/.github/scripts/ci_job_reads.py" "$2" "${3:-}" <<'PY'
import ast, sys
from pathlib import Path
path, added, before = Path(sys.argv[1]), sys.argv[2], sys.argv[3]
text = path.read_text()
node = next((n for n in ast.parse(text).body
             if isinstance(n, ast.Assign) and getattr(n.targets[0], "id", "") == "TAG_RUNS"), None)
assert node is not None, "the old module binds no TAG_RUNS to write into"
if before:
    at = next((e.lineno for e in node.value.elts if ast.literal_eval(e.args[0]) == before), None)
    assert at is not None, f"the old module's TAG_RUNS has no entry of filter {before}"
else:
    at = node.end_lineno
lines = text.splitlines(keepends=True)
lines.insert(at - 1, added)
path.write_text("".join(lines))
PY
}

echo "case: an entry the branch added whose gate file is not found is left for a hand"
root=$(tree carry-unplaced .github)
old_layout "$root"
git -C "$root" checkout -q -b mine old
old_tag_runs "$root" '    TagRun("no_such_filter", "no-such-job", "Test a tag", "envoy_go", "envoy-go",
           "the branch'"'"'s note for a filter no gate file declares", job_file("no-such-job")),
'
commit "$root" "the branch adds an entry of a filter no gate file declares" -a
merge_landed "$root"
check "the merge of main stops (control)" "$(is "$stopped" 1)"
carry "$root"
check "ci-router-carry exits 1" "$(is "$carry_status" 1)"
check "  naming the entry it could not place" \
  "$(contains "$carried" "^LEFT: a TAG_RUNS entry the branch added, whose gate file was not found")"
check "  and writing it into no gate file" "$(is "$(git -C "$root" diff landed --name-only -- .github/ci-gates)" "")"

echo "case: a file the branch deleted and main changed is left for a hand"
# The merge leaves such a file unmerged with no stage of the branch's, so there is no branch text
# to take the old lists out of.
root=$(tree carry-deleted .github)
old_layout "$root"
git -C "$root" checkout -q -b mine old
git -C "$root" rm -q .github/workflows/ci.yaml
commit "$root" "the branch deletes the router"
merge_landed "$root"
check "the merge of main stops (control)" "$(is "$stopped" 1)"
carry "$root"
check "ci-router-carry exits 1" "$(is "$carry_status" 1)"
check "  naming the file" \
  "$(contains "$carried" "^LEFT: \.github/workflows/ci\.yaml was added or deleted on one side; resolve it by hand")"
check "  and leaving it unmerged" "$(is "$(git -C "$root" diff --name-only --diff-filter=U)" .github/workflows/ci.yaml)"

echo "case: a branch that changed only the comment above a TAG_RUNS entry is left for a hand"
# The entry's key is its code, which the comment above it is no part of: the code is the merge
# base's, so the entry is neither added nor gone, and the comment would be taken out with the
# old list in silence.
root=$(tree carry-entry-comment .github)
old_layout "$root"
git -C "$root" checkout -q -b mine old
old_tag_runs "$root" "    # The branch's comment above envoy-infra-go's entry.
" envoy_infra_go
commit "$root" "the branch comments an entry" -a
merge_landed "$root"
check "the merge of main stops (control)" "$(is "$stopped" 1)"
carry "$root"
check "ci-router-carry exits 1" "$(is "$carry_status" 1)"
check "  naming the entry whose comment the branch changed" \
  "$(contains "$carried" "^LEFT: the branch changed only the comment above a TAG_RUNS entry")"
check "  and the gate file to write it in by hand" \
  "$(contains "$carried" "in \.github/ci-gates/envoy-infra-go\.py, write the branch's comment above main's copy")"
check "  and its text" "$(contains "$carried" "The branch's comment above envoy-infra-go's entry")"
check "  and leaves that gate file as main wrote it" \
  "$(is "$(git -C "$root" diff landed -- .github/ci-gates/envoy-infra-go.py)" "")"

echo "case: a branch that reworded an old list's comment is carried clean"
# The comment lines above an old env list go with the list, out of the merge base and the branch
# alike: kept, the branch's rewording of one would conflict with main, which deleted it.
root=$(tree carry-comment .github)
old_layout "$root"
git -C "$root" checkout -q -b mine old
old_entry "$root" carry-one carry_one
python3 - "$root/.github/workflows/ci.yaml" <<'PY'
import sys
from pathlib import Path
path = Path(sys.argv[1])
lines = path.read_text().splitlines(keepends=True)
at = next(i for i, line in enumerate(lines) if line.startswith("  CI_OK_SELECTED_BY:"))
assert lines[at - 1].startswith("  # why: "), "the old env has no comment above CI_OK_SELECTED_BY to reword"
lines[at - 1] = "  # why: the branch's own words for what CI_OK_SELECTED_BY holds\n"
path.write_text("".join(lines))
PY
commit "$root" "the branch rewords the list's comment" -a
merge_landed "$root"
check "the merge of main stops (control)" "$(is "$stopped" 1)"
carry "$root"
check "ci-router-carry exits 0" "$(is "$carry_status" 0)"
check "  and leaves ci.yaml merged" "$(is "$(git -C "$root" diff --name-only --diff-filter=U)" "")"
check "  without the branch's comment" \
  "$(is "$(grep -c "the branch's own words" "$root/.github/workflows/ci.yaml" || true)" 0)"

# rename_workflow <root> <words>: the router's name line, `name: CI`, becomes `name: CI (<words>)`.
rename_workflow() {
  python3 - "$1/.github/workflows/ci.yaml" "$2" <<'PY'
import sys
from pathlib import Path
path = Path(sys.argv[1])
text = path.read_text()
assert text.startswith("name: CI\n"), "the router's workflow does not open with its name line"
path.write_text(f"name: CI ({sys.argv[2]})\n" + text.removeprefix("name: CI\n"))
PY
}

echo "case: a conflict the carry leaves names the command that stages the file, which runs from below the root"
root=$(tree carry-conflict .github)
old_layout "$root"
git -C "$root" checkout -q landed
rename_workflow "$root" "main's name"
commit "$root" "main renames the workflow" -a
git -C "$root" checkout -q -b mine old
old_entry "$root" carry-one carry_one
rename_workflow "$root" "the branch's name"
commit "$root" "the branch renames it too" -a
merge_landed "$root"
check "the merge of main stops (control)" "$(is "$stopped" 1)"
carry "$root/.github"
check "ci-router-carry exits 1" "$(is "$carry_status" 1)"
check "  and leaves ci.yaml unmerged" "$(is "$(git -C "$root" diff --name-only --diff-filter=U)" .github/workflows/ci.yaml)"
# shellcheck disable=SC2016 # the backticks are the message's own quotes, matched literally
stage=$(grep -o 'git -C [^`]* add [^`]*' <<<"$carried" || true)
check "  naming the command that stages it, with the root's path" \
  "$(is "$stage" "git -C $(git -C "$root" rev-parse --show-toplevel) add .github/workflows/ci.yaml")"
git -C "$root" show landed:.github/workflows/ci.yaml > "$root/.github/workflows/ci.yaml"
set +e
(cd "$root/.github" && eval "$stage")
set -e
check "  which, run from below the root once the file is resolved, stages it" \
  "$(is "$(git -C "$root" diff --name-only --diff-filter=U)" "")"

echo "case: ci-router-carry refuses a rebase in progress"
# A rebase's index stages hold the two sides the other way round from a merge's: stage 2 is main,
# where the branch's commits are replayed, and stage 3 the branch's commit. Carried as a merge, the
# old lists would come back as the branch's.
root=$(tree carry-rebase .github)
old_layout "$root"
git -C "$root" checkout -q -b mine old
old_entry "$root" carry-one carry_one
commit "$root" "the old recipe's entry" -a
set +e
git -C "$root" -c user.name=harness -c user.email=harness@example.invalid rebase -q landed >/dev/null 2>&1
rebase_status=$?
set -e
check "the rebase onto main stops (control)" "$(is "$rebase_status" 1)"
carry "$root"
check "ci-router-carry exits 1" "$(is "$carry_status" 1)"
# shellcheck disable=SC2016 # the backticks are the message's own quotes, matched literally
check "  and says to merge main instead" "$(contains "$carried" 'merge main instead: `git merge origin/main`')"
check "  and leaves ci.yaml as the rebase left it, unmerged" \
  "$(is "$(git -C "$root" diff --name-only --diff-filter=U)" .github/workflows/ci.yaml)"
check "  and still marked" "$(is "$(grep -q '^<<<<<<<' "$root/.github/workflows/ci.yaml" && echo marked)" marked)"

echo "case: object and index carries preserve prose, selection, layout, waits and metadata"
python3 - "$script_dir" "$work" <<'PY'
import json
import os
import subprocess
import sys
from pathlib import Path

import yaml

scripts, work = map(Path, sys.argv[1:])
tool = scripts / "ci-router-carry"
CI = ".github/workflows/ci.yaml"
HOST = ".github/workflows/ci-job-ci-filters.yaml"
PRODUCERS = ".github/wait-in-place-producers.yaml"
SOURCE = ".github/ci-notes/another-workflow.md"
NOTE = ".github/ci-notes/ci-job-alpha.md"
minimal = "name: fixture\non: workflow_call\njobs:\n  alpha:\n    runs-on: ubuntu-latest\n    steps: []\n"


def run(root, *args, ok=True):
    result = subprocess.run(args, cwd=root, text=True, capture_output=True,
                            env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1"})
    if ok and result.returncode:
        raise AssertionError(f"{args}: exit {result.returncode}\n{result.stdout}{result.stderr}")
    return result


def put(root, files):
    for name, text in files.items():
        path = root / name
        if text is None:
            path.unlink(missing_ok=True)
        else:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)


def commit(root, label):
    run(root, "git", "add", "-A")
    run(root, "git", "-c", "user.name=harness", "-c", "user.email=harness@example.invalid",
        "commit", "-qm", label, "--allow-empty")
    return run(root, "git", "rev-parse", "HEAD").stdout.strip()


def fixture(name, base, branch, target):
    root = work / name
    root.mkdir()
    run(root, "git", "init", "-q", "-b", "base")
    put(root, {CI: minimal, **base})
    b = commit(root, "base")
    run(root, "git", "checkout", "-qb", "branch")
    put(root, branch)
    h = commit(root, "branch")
    run(root, "git", "checkout", "-qb", "target", b)
    put(root, target)
    u = commit(root, "target")
    return root, b, h, u


def invoke(data, mapping=None, index=False):
    root, b, h, u = data
    command = [str(tool)]
    if mapping is not None:
        path = work / (root.name + "-map.json")
        path.write_text(json.dumps(mapping))
        command += ["--move-map", str(path)]
    if index:
        run(root, "git", "checkout", "-q", "branch")
        run(root, "git", "-c", "user.name=harness", "-c", "user.email=harness@example.invalid",
            "merge", "--no-commit", "--no-ff", "target", ok=False)
    else:
        command += ["--merge-base", b, "--branch-head", h, "--target", u]
    index_before = (root / ".git/index").read_bytes()
    refs_before = run(root, "git", "show-ref").stdout
    head_before = (root / ".git/HEAD").read_bytes()
    result = run(root, *command, ok=False)
    if not index:
        assert (root / ".git/index").read_bytes() == index_before, "three-revision mode changed the index"
        assert run(root, "git", "show-ref").stdout == refs_before, "three-revision mode moved a ref"
        assert (root / ".git/HEAD").read_bytes() == head_before, "three-revision mode changed HEAD"
    return result


def expect(result, code, phrase):
    assert result.returncode == code, (result.returncode, result.stdout, result.stderr)
    assert phrase in result.stdout, (phrase, result.stdout, result.stderr)
    print(f"PASS: {phrase} (exit {code})")


def row(source=SOURCE, target=NOTE, span=(1, 3), anchor="moved"):
    return dict(source=source, passage="reviewed alpha passage", anchor=anchor,
                base_range=list(span), target=target, target_anchor=anchor)


moved = "## Moved\nThe original explanation.\n\n"
common = "## Common\nBoth jobs share this policy.\n"
mapping = [row(), row(target=SOURCE, span=(4, 5), anchor="common")]
base = {SOURCE: moved + common}
branch = {SOURCE: (moved + common).replace("original", "branch-edited")}
target = {SOURCE: common, NOTE: moved}
data = fixture("prose-objects", base, branch, target)
result = invoke(data, mapping)
expect(result, 0, "carried prose")
assert "branch-edited" in (data[0] / NOTE).read_text()
assert (data[0] / SOURCE).read_text() == common
object_files = {name: (data[0] / name).read_bytes() for name in (SOURCE, NOTE)}
data_index = fixture("prose-index", base, branch, target)
expect(invoke(data_index, mapping, index=True), 0, "carried prose")
assert {name: (data_index[0] / name).read_bytes() for name in (SOURCE, NOTE)} == object_files
assert not run(data_index[0], "git", "ls-files", "--unmerged").stdout
print("PASS: explicit three-revision mode matches staged mode without index/ref writes")

data = fixture("common-stays", base, {SOURCE: moved + common.replace("share", "still share")}, target)
expect(invoke(data, mapping), 0, "merged")
assert "still share" in (data[0] / SOURCE).read_text()
assert (data[0] / NOTE).read_text() == moved

data = fixture("new-passage", base, {SOURCE: moved + common + "\n## New\nClassify this exact new text.\n"}, target)
expect(invoke(data, mapping), 1, "newly added passage")
assert "Classify this exact new text." in (data[0] / SOURCE).read_text()

data = fixture("overlapping-prose", base, branch, {SOURCE: common, NOTE: moved.replace("original", "target-edited")})
expect(invoke(data, mapping), 1, "overlapping edits")
assert "branch-edited" in (data[0] / SOURCE).read_text()

data = fixture("bad-prose-range", base, branch, target)
expect(invoke(data, [row(span=(1, 500))]), 1, "base range leaves its source section")
assert "branch-edited" in (data[0] / SOURCE).read_text()
data = fixture("deleted-prose-source", base, {SOURCE: None}, target)
result = invoke(data, mapping)
expect(result, 1, "source note deleted")
assert "-The original explanation." in result.stdout and (data[0] / NOTE).read_text() == moved

split = "## Moved\nAlpha's passage.\n\nBeta's passage.\n"
data = fixture("split-prose", {SOURCE: split}, {SOURCE: split.replace("Alpha's", "Alpha's changed")},
               {SOURCE: "", NOTE: "## Moved\nAlpha's passage.\n",
                ".github/ci-notes/ci-job-beta.md": "## Moved\nBeta's passage.\n"})
result = invoke(data, [row(span=(1, 3)), row(target=".github/ci-notes/ci-job-beta.md", span=(4, 4))])
expect(result, 1, "section split between destinations")
assert "Alpha's changed passage." in result.stdout and "Alpha's changed passage." in (data[0] / SOURCE).read_text()

duplicate = moved + moved
data = fixture("duplicate-prose", {SOURCE: duplicate}, {SOURCE: duplicate.replace("original", "changed", 1)},
               {SOURCE: "", NOTE: moved})
result = invoke(data, [row()])
expect(result, 1, "duplicate heading")
assert "The changed explanation." in result.stdout and "The changed explanation." in (data[0] / SOURCE).read_text()

data = fixture("unmapped-prose", base, branch, target)
expect(invoke(data), 1, "mapping unresolved")
assert "branch-edited" in (data[0] / SOURCE).read_text()

pointer = ".github/scripts/pointer.sh"
data = fixture("recorded-pointer", {**base, pointer: "# old pointer\n"}, {
    pointer: "# why: another-workflow.md#moved\n"}, target)
expect(invoke(data, mapping), 0, "merged")
assert (data[0] / pointer).read_text() == "# why: ci-job-alpha.md#moved\n"

old_formula = "steps.scope.outputs.alpha && 'true' || github.event_name != 'pull_request' && steps.filter.outputs.alpha || 'false'"
new_formula = old_formula.replace("steps.scope.outputs.alpha", "fromJSON(needs.changes.outputs.scope || '{}').alpha").replace(
    "steps.filter.outputs.alpha", "fromJSON(needs.changes.outputs.filter_verdicts || '{}').alpha")
guard = ("!cancelled() && (needs.changes.result != 'success' || VALUE == 'true') "
         "&& (github.event_name != 'merge_group' || github.run_attempt == '1') "
         "&& !github.event.pull_request.draft && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success')")


def router(condition, exempt=True, additions=""):
    return ("name: fixture\non:\n  workflow_dispatch:\n    inputs:\n"
            "      a:\n        type: string\n\n      z:\n        type: string\n"
            + ("env:\n  CI_OK_EXEMPT: '[\"ci-ok\"]'\n" if exempt else "")
            + "jobs:\n  alpha:\n    needs: changes\n    if: ${{ " + condition + " }}\n"
            "    uses: ./.github/workflows/worker.yaml\n    with:\n"
            "      flag: ${{ needs.changes.outputs.alpha }}\n\n"
            "  changes:\n    uses: ./.github/workflows/ci-job-ci-filters.yaml\n\n"
            + ("  ci-ok:\n" if exempt else "  ci-ok:  # ci-ok: outside its accounting\n")
            + "    needs: [changes, alpha]\n    runs-on: ubuntu-latest\n    steps: []\n" + additions)


def host(formula=None):
    return ("on:\n  workflow_call:\n    outputs:\n"
            "      scope:\n        value: ${{ jobs.changes.outputs.scope }}\n"
            "      filter_verdicts:\n        value: ${{ jobs.changes.outputs.filter_verdicts }}\n"
            "      schedule:\n        value: ${{ jobs.changes.outputs.schedule }}\n"
            + ("      alpha:\n        value: ${{ jobs.changes.outputs.alpha }}\n" if formula else "")
            + "jobs:\n  changes:\n    outputs:\n      scope: ${{ toJSON(steps.scope.outputs) }}\n"
            "      filter_verdicts: ${{ toJSON(steps.filter.outputs) }}\n"
            "      schedule: ${{ toJSON(steps.schedule.outputs) }}\n"
            + ("      alpha: ${{ " + formula + " }}\n" if formula else "")
            + "    runs-on: ubuntu-latest\n    steps: []\n")


base_ci = router(guard.replace("VALUE", "needs.changes.outputs.alpha"))
target_ci = router(guard.replace("VALUE", f"({new_formula})"), False).replace(
    "${{ needs.changes.outputs.alpha }}", "${{ (" + new_formula + ") }}")
edited_formula = old_formula + " || steps.schedule.outputs.every_job"
edited_new = new_formula + " || fromJSON(needs.changes.outputs.schedule || '{}').every_job"
added = ("\n  zeta:\n    needs: [changes, alpha]\n"
         "    if: needs.changes.outputs.zeta == 'true'\n    runs-on: ubuntu-latest\n    steps: []\n"
         "\n  free:\n    runs-on: ubuntu-latest\n    steps: []\n")
branch_ci = (base_ci + added).replace("'[\"ci-ok\"]'", "'[\"ci-ok\", \"free\"]'")
branch_ci = branch_ci.replace("      a:\n", "      m:\n        type: string\n\n      a:\n", 1)
branch_host = host(edited_formula).replace("      alpha: ${{ " + edited_formula + " }}",
    "      zeta: ${{ steps.scope.outputs.zeta && 'true' || steps.filter.outputs.zeta }}\n"
    "      alpha: ${{ " + edited_formula + " }}")
branch_host = branch_host.replace("      alpha:\n", "      zeta:\n        value: ${{ jobs.changes.outputs.zeta }}\n      alpha:\n", 1)
data = fixture("selection-layout", {CI: base_ci, HOST: host(old_formula)},
               {CI: branch_ci, HOST: branch_host}, {CI: target_ci, HOST: host()})
expect(invoke(data), 0, "carried selection output zeta")
text = (data[0] / CI).read_text()
document = yaml.load(text, Loader=yaml.BaseLoader)
assert document["jobs"]["alpha"]["if"] == "${{ " + guard.replace("VALUE", f"({edited_new})") + " }}"
assert document["jobs"]["alpha"]["with"]["flag"] == "${{ (" + edited_new + ") }}"
assert document["jobs"]["zeta"]["if"] == "(fromJSON(needs.changes.outputs.scope || '{}').zeta && 'true' || fromJSON(needs.changes.outputs.filter_verdicts || '{}').zeta) == 'true'"
assert "  free:  # ci-ok: outside its accounting\n" in text and "CI_OK_EXEMPT" not in text
assert list(document["jobs"]) == sorted(document["jobs"])
assert list(document["on"]["workflow_dispatch"]["inputs"]) == ["a", "m", "z"]
assert "    needs:\n      - alpha\n\n      - changes\n" in text
assert "\n\n  changes:" in text and "\n\n      m:" in text
assert "zeta:" not in (data[0] / HOST).read_text() and "      alpha:" not in (data[0] / HOST).read_text()
print("PASS: whole formula, fail-open/request/retry/draft/event guards, with, both outputs, exemption and key order")

comment_ci = branch_ci.replace("needs: [changes, alpha]", "needs: [changes, alpha] # Whole-list rationale", 1)
data = fixture("needs-comments", {CI: base_ci, HOST: host(old_formula)},
               {CI: comment_ci, HOST: branch_host}, {CI: target_ci, HOST: host()})
expect(invoke(data), 0, "merged")
assert "needs:  # Whole-list rationale\n      - alpha\n\n      - changes\n" in (data[0] / CI).read_text()

# A quoted caller and a step-looking string literal retain their exact semantics.
literal_formula = old_formula + " || 'steps.scope.outputs.literal'"
literal_new = new_formula + " || 'steps.scope.outputs.literal'"
quoted_ci = base_ci.replace("${{ " + guard.replace("VALUE", "needs.changes.outputs.alpha") + " }}",
                            json.dumps("${{ " + guard.replace("VALUE", "needs.changes.outputs.alpha") + " }}"))
data = fixture("quoted-selection", {CI: base_ci, HOST: host(old_formula)},
               {CI: quoted_ci, HOST: host(literal_formula)}, {CI: target_ci, HOST: host()})
expect(invoke(data), 0, "carried selection output alpha")
actual = yaml.load((data[0] / CI).read_text(), Loader=yaml.BaseLoader)
assert actual["jobs"]["alpha"]["if"] == "${{ " + guard.replace("VALUE", f"({literal_new})") + " }}"
assert "'steps.scope.outputs.literal'" in actual["jobs"]["alpha"]["with"]["flag"]

unknown = host("steps.unknown.outputs.alpha")
data = fixture("unknown-output", {CI: base_ci, HOST: host(old_formula)},
               {HOST: unknown}, {CI: target_ci, HOST: host()})
result = invoke(data)
expect(result, 1, "unknown output step")
assert "steps.unknown.outputs.alpha" in result.stdout
assert "steps.unknown.outputs.alpha" in (data[0] / HOST).read_text()
assert "jobs.changes.outputs.alpha" in (data[0] / HOST).read_text()

described = host(old_formula).replace("      alpha:\n", "      alpha:\n        description: Retain this branch explanation.\n")
data = fixture("output-description", {CI: base_ci, HOST: host(old_formula)},
               {HOST: described}, {CI: target_ci, HOST: host()})
result = invoke(data)
expect(result, 1, "workflow_call output metadata also needs explicit placement")
assert "Retain this branch explanation." in result.stdout
assert "Retain this branch explanation." in (data[0] / HOST).read_text()


metadata = [
    ("image", ".github/scripts/check-image-trigger-paths.sh",
     "COMPUTED_BUILD_INPUTS = [\n    ('browser.yaml', 'build', 'old', 'reason'),\n]\n",
     "COMPUTED_BUILD_INPUTS = [\n    ('browser.yaml', 'build', 'BRANCH_IMAGE', 'reason'),\n]\n",
     "image declarations", "browser-image.py"),
    ("release-members", ".github/scripts/ci_workflow_rules.py",
     "RELEASE_JOBS = ('lint',)\n", "RELEASE_JOBS = ('lint', 'BRANCH_RELEASE')\n",
     "release membership/flags", "ci.yaml job keys"),
    ("release-flags", ".github/scripts/ci_workflow_rules.py",
     "RELEASE_FLAGS = ('dispatch_two_builds',)\n", "RELEASE_FLAGS = ('BRANCH_RELEASE_FLAG',)\n",
     "release membership/flags", "dispatch-two-builds.py"),
    ("release-writer", ".github/scripts/ci-scope.sh",
     "if release_mode; then\n  put dispatch_two_builds true\n  put two_builds_alone true\nfi\n",
     "if release_mode; then\n  put dispatch_two_builds true\n  put BRANCH_RELEASE_WRITER true\n  put two_builds_alone true\nfi\n",
     "release membership/flags", "RELEASE_COMPARISON_FLAGS"),
    ("references", ".github/scripts/ci_filter_coverage.py",
     "LANE_SCRIPT = 'old'\n", "LANE_SCRIPT = 'BRANCH_REFERENCES'\n",
     "references binding", "dispatch-references.py"),
    ("bun", ".github/actions/setup-bun/action.yml",
     "no-cache: ${{ github.ref != 'refs/heads/main' || startsWith(github.job, 'tool-fallback') }}\n",
     "no-cache: ${{ github.ref != 'refs/heads/main' || startsWith(github.job, 'BRANCH_BUN') }}\n",
     "Bun cache request policy", "CI_SETUP_BUN_NO_CACHE=true"),
    ("cpu", ".github/scripts/go_cpu_record.py",
     "COUNTED_JOBS = (\n    'old',\n)\n", "COUNTED_JOBS = (\n    'BRANCH_CPU',\n)\n",
     "CPU report bindings", "CPU_REPORT"),
]
for name, path, old, new, phrase, destination in metadata:
    data = fixture("metadata-" + name, {path: old}, {path: new}, {path: "# moved to owner\n"})
    result = invoke(data)
    expect(result, 1, phrase)
    assert destination in result.stdout and "report-only" in result.stdout
    assert new in (data[0] / path).read_text(), "reported original branch entry disappeared"
    assert all(line in result.stdout for line in new.splitlines()), "report omitted the exact original hunk"

path = ".github/scripts/check-image-trigger-paths.sh"
old = metadata[0][2] + "\n\ndef compare(value):\n    return value == 1\n"
new = old.replace("value == 1", "value == 2")
target = old.replace(metadata[0][2], "# declarations moved\n")
data = fixture("shared-algorithm", {path: old}, {path: new}, {path: target})
result = invoke(data)
expect(result, 0, "merged")
assert "LEFT: image declarations" not in result.stdout
assert "return value == 2" in (data[0] / path).read_text()
print("PASS: shared algorithm changes remain distinct from moved metadata")

path = ".github/actions/setup-bun/action.yml"
old = metadata[-2][2]
new = old.replace("github.ref !=", "github.ref ==")
data = fixture("bun-shared-policy", {path: old}, {path: new}, {})
result = invoke(data)
expect(result, 0, "merged")
assert "LEFT: Bun cache request policy" not in result.stdout and (data[0] / path).read_text() == new
print("PASS: Bun non-main policy changes are not moved request metadata")
wait_ci = ("jobs:\n  alpha:\n    uses: ./.github/workflows/shared.yaml\n"
           "  beta:\n    uses: ./.github/workflows/shared.yaml\n  producer:\n    steps: []\n")
wait_base = "jobs:\n  alpha:\n    steps: []\n  beta:\n    steps: []\n"
wait_branch = ("jobs:\n  alpha:\n    steps:\n      - name: Native wait\n        run: wait-for-producer\n"
               "        env:\n          WAIT_IN_PLACE_PRODUCERS: producer\n  beta:\n    steps: []\n")
for matching in (True, False):
    data = fixture("wait-" + str(matching), {CI: wait_ci, ".github/workflows/shared.yaml": wait_base, PRODUCERS: "{}\n"},
                   {".github/workflows/shared.yaml": wait_branch,
                    PRODUCERS: "alpha: [producer]\n" if matching else "beta: [producer]\n"}, {PRODUCERS: None})
    result = invoke(data)
    expect(result, 0 if matching else 1, "native wait steps exactly agree" if matching else "unmatched entry")
    assert (data[0] / ".github/workflows/shared.yaml").read_text() == wait_branch
    if matching:
        assert not (data[0] / PRODUCERS).exists()
    else:
        assert "beta: [producer]" in result.stdout and "beta: [producer]" in (data[0] / PRODUCERS).read_text()
PY

echo "case: check-ci-filters.sh passes on the tree two added jobs merged into"
root=$(tree check)
branch "$root" one conflicts-script-carry-one conflicts-script
branch "$root" two pi-shared-carry-two pi-shared
merged "$root"
check "the merge exits 0" "$(is "$merge_status" 0)"
set +e
out=$(cd "$root" && .github/scripts/check-ci-filters.sh 2>&1)
status=$?
set -e
check "the check exits 0" "$(is "$status" 0)"
check "  and says every filter is computed" "$(contains "$out" '^every ci.yaml filter is computed from what its job reads')"
if [ "$status" != 0 ]; then tail -20 <<<"$out"; fi

summary "two jobs added to the CI router merge cleanly, and ci-router-carry carries a branch made before"
