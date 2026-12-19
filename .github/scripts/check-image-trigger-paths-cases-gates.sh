# shellcheck shell=bash
# .github/scripts/check-image-trigger-paths-cases-gates.sh
#
# The cases of check-image-trigger-paths.test.sh's part gates: the if: terms the check refuses or
# reads (needs results, the draft term, a build step's own if:, a gate admitted as data), computed
# inputs, and the with: keys and uses: it admits. The harness sources this file after its own
# set -euo pipefail, test-lib.sh and its fixture helpers, in a process that runs this part alone; it
# is not run on its own.
# shellcheck disable=SC2154 # out and status (run_check), check_script and work are the harness's

echo "case: an if: this check does not model is refused, never read as ungated"
# A positive draft test and an == 'closed' test would skip every pinnable build (the case "the
# terms that do not narrow by path stay accepted", in check-image-trigger-paths-cases-triggers.sh,
# says why). The attempt shapes are the re-run guard's neighbours: only `github.run_attempt ==
# '1'`, which skips no first attempt, is neutral, and an event exclusion is read beside a
# neutral term alone.
shape_index=0
for shape in "false" "vars.RUN_IT == 'true'" "always() && vars.RUN_IT" "always() && false" \
  "always() && github.actor != 'dependabot'" "github.ref == 'refs/heads/main'" \
  "github.event.pull_request.draft" "github.event.pull_request.draft == true" "github.event.action == 'closed'" \
  "github.run_attempt" "github.run_attempt == '2'" "github.run_attempt != '1'" \
  "github.event_name != 'merge_group' || github.actor == 'dependabot'"; do
  shape_index=$((shape_index + 1))
  root=$(fixture "gate-unmodelled-$shape_index")
  gate_probe "$root" "  docker:
    if: $shape
    runs-on: ubuntu-24.04
"
  run_check "$root"
  check "if: $shape is refused" "$(is "$status" 1)"
  check "  and quotes the term" "$(contains "$out" 'which this check cannot')"
done

# gatekeeper: a job that runs only on a dispatch, so a build that inherits its gate owes push
# nothing, and the output says so.
gatekeeper="  gatekeeper:
    if: github.event_name == 'workflow_dispatch'
    runs-on: ubuntu-24.04
    steps:
      - run: echo gate"

echo "case: needs.<job>.result is neutral only when it admits 'skipped'"
# The shape this guards is #1562's regression: a smoke job tidied up to reuse another job's setup.
# always() does not free the build from that job's gate, because `result == 'success'` re-imposes
# it - GitHub skips the smoke on a change that skips the job it needs. The push
# trigger leaves .dockerignore out, so a build the gatekeeper's gate reaches owes push nothing and
# passes, and one it does not reach fails on that file.
# result_gate <fixture> <docker job's if:>: the docker job needs the gatekeeper under that if:.
result_gate() {
  root=$(fixture "$1")
  gate_probe "$root" "  docker:
    needs: gatekeeper
    if: $2
    runs-on: ubuntu-24.04
" "$gatekeeper"
  drop_path "$root" .dockerignore
  run_check "$root"
}
inherited="image.yaml on.push.paths: not checked, since jobs.gatekeeper.if admits no push run"
result_gate gate-result-requires-success "always() && needs.gatekeeper.result == 'success'"
check "result == 'success' pulls in the named job's gate, even past always()" "$(is "$status" 0)"
check "  and says so" "$(contains "$out" "$inherited")"

result_gate gate-result-admits-skipped "always() && needs.gatekeeper.result != 'failure'"
check "result != 'failure' admits skipped, so it stays neutral" "$(is "$status" 1)"
check "  and push is checked" "$(contains "$out" 'image.yaml on.push.paths does not cover .dockerignore')"

result_gate gate-result-or-skipped "always() && (needs.gatekeeper.result == 'success' || needs.gatekeeper.result == 'skipped')"
check "an || that includes 'skipped' stays neutral" "$(is "$status" 1)"
check "  so the named job's gate is not pulled in" "$(is "$(contains "$out" 'jobs.gatekeeper.if')" false)"

result_gate gate-result-requires-success-bang-cancelled "\"!cancelled() && needs.gatekeeper.result == 'success'\""
check "the same, past !cancelled() rather than always()" "$(is "$status" 0)"
check "  and says so" "$(contains "$out" "$inherited")"

echo "case: a result comparison is compared case-insensitively, as GitHub does"
result_gate gate-result-capital-success "always() && needs.gatekeeper.result == 'Success'"
check "result == 'Success' is read like 'success'" "$(contains "$out" "$inherited")"

result_gate gate-result-capital-skipped "always() && needs.gatekeeper.result != 'FAILURE'"
check "result != 'FAILURE' still admits skipped" "$(is "$status" 1)"
check "  so the named job's gate is not pulled in" "$(is "$(contains "$out" 'jobs.gatekeeper.if')" false)"

echo "case: the draft term is admitted only under pull request triggers that list ready_for_review"
# A draft's head that the draft term skips is built once the draft is marked ready only by a
# ready_for_review run. A trigger whose types leave it out, or that has none and so GitHub's
# default (opened, synchronize, reopened), would merge that head with no image built at it.
# on_pull_request <workflow file> [types]: makes the file's push trigger a pull_request trigger
# on the same paths, with `types: [<types>]` when given and GitHub's default types when not. It
# also gives image.yaml's building job, its last, a step after the build, and image.yaml a job
# that builds nothing, so neither that job nor a call of image.yaml only builds and the other
# direction (a pull request trigger whose filters match a file no build reads) is not owed here;
# these cases are about the draft term.
on_pull_request() {
  local file=$1 types=${2:-}
  sed -i 's|^  push:$|  pull_request:|' "$file"
  if [ -n "$types" ]; then
    sed -i "s|^    branches: \[main\]$|&\n    types: [$types]|" "$file"
  fi
  printf '      - run: echo tested\n  tested:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo tested\n' \
    >> "$(dirname "$file")/image.yaml"
}
draft_build='  docker:
    if: "!github.event.pull_request.draft"
    runs-on: ubuntu-24.04
'
without_ready="opened, synchronize, reopened, closed"
with_ready="opened, synchronize, reopened, ready_for_review, closed"

root=$(fixture draft-default-types)
gate_probe "$root" "$draft_build"
on_pull_request "$root/.github/workflows/image.yaml"
run_check "$root"
check "a draft-gated build under a pull_request trigger with the default types is refused" "$(is "$status" 1)"
check "  and names the trigger and ready_for_review" "$(contains "$out" 'image.yaml on.pull_request, which runs it, does not list ready_for_review')"

root=$(fixture draft-types-without-ready)
gate_probe "$root" "$draft_build"
on_pull_request "$root/.github/workflows/image.yaml" "$without_ready"
run_check "$root"
check "types that leave out ready_for_review are refused" "$(is "$status" 1)"
check "  and name ready_for_review" "$(contains "$out" 'does not list ready_for_review in its types')"

root=$(fixture draft-types-with-ready)
gate_probe "$root" "$draft_build"
on_pull_request "$root/.github/workflows/image.yaml" "$with_ready"
run_check "$root"
check "types that list ready_for_review pass" "$(is "$status" 0)"

root=$(fixture draft-step-without-ready)
sed -i 's|^      - uses: docker/build-push-action@v6$|      - if: "!github.event.pull_request.draft"\n        uses: docker/build-push-action@v6|' \
  "$root/.github/workflows/image.yaml"
on_pull_request "$root/.github/workflows/image.yaml" "$without_ready"
run_check "$root"
check "the draft term on the build step itself is refused the same way" "$(is "$status" 1)"
check "  and names the step" "$(contains "$out" "jobs.docker step 'an unnamed step' builds or calls an image and its if: skips a draft")"

called_draft() {
  root=$(fixture "$1")
  callers "$root"
  sed -i 's|^  docker:$|&\n    if: "!github.event.pull_request.draft"|' "$root/.github/workflows/image.yaml"
  on_pull_request "$root/.github/workflows/release.yaml" "${2:-}"
  run_check "$root"
}
called_draft draft-called-default-types
check "a called draft-gated build whose caller's pull_request lacks ready_for_review is refused" "$(is "$status" 1)"
check "  and names the caller's trigger" "$(contains "$out" 'release.yaml on.pull_request, which runs it, does not list ready_for_review')"
called_draft draft-called-with-ready "$with_ready"
check "a called draft-gated build whose caller's pull_request lists ready_for_review passes" "$(is "$status" 0)"

root=$(fixture draft-on-needed-without-ready)
needed_if "$root" "\${{ github.event.action != 'closed' && !github.event.pull_request.draft }}"
on_pull_request "$root/.github/workflows/image.yaml" "$without_ready"
run_check "$root"
check "the draft term on a needed job is refused the same way" "$(is "$status" 1)"
check "  and names that job" "$(contains "$out" 'jobs.gatekeeper builds or calls an image and its if: skips a draft')"

root=$(fixture closed-without-ready)
gate_probe "$root" "  docker:
    if: github.event.action != 'closed'
    runs-on: ubuntu-24.04
"
on_pull_request "$root/.github/workflows/image.yaml" "$without_ready"
run_check "$root"
check "github.event.action != 'closed' alone needs no ready_for_review" "$(is "$status" 0)"

draft_on() {
  root=$(fixture "$1")
  gate_probe "$root" "$draft_build"
  on_pull_request "$root/.github/workflows/image.yaml"
  python3 - "$root/.github/workflows/image.yaml" "$2" <<'PYEOF'
import sys
path, block = sys.argv[1], sys.argv[2]
head, marker, rest = open(path).read().partition("\non:\n")
_, jobs, tail = rest.partition("jobs:\n")
open(path, "w").write(f"{head}\n{block}\n{jobs}{tail}")
PYEOF
  run_check "$root"
}
draft_on draft-pull-request-target-without-ready "on:
  pull_request_target:
    types: [opened, synchronize, reopened]"
check "pull_request_target without ready_for_review is refused like pull_request" "$(is "$status" 1)"
check "  and names it" "$(contains "$out" 'image.yaml on.pull_request_target, which runs it, does not list ready_for_review')"
draft_on draft-pull-request-target-with-ready "on:
  pull_request_target:
    types: [opened, synchronize, reopened, ready_for_review]"
check "pull_request_target listing ready_for_review passes" "$(is "$status" 0)"
draft_on draft-on-list "on: [pull_request, workflow_dispatch]"
check "list-form on: [pull_request, ...] has the default types, so it is refused" "$(is "$status" 1)"
check "  and names on.pull_request" "$(contains "$out" 'image.yaml on.pull_request, which runs it, does not list ready_for_review')"
draft_on draft-on-string "on: pull_request"
check "string-form on: pull_request has the default types, so it is refused" "$(is "$status" 1)"
check "  and names on.pull_request" "$(contains "$out" 'image.yaml on.pull_request, which runs it, does not list ready_for_review')"
draft_on draft-types-empty "on:
  pull_request:
    types: []"
check "types: [] lists no ready_for_review, so it is refused" "$(is "$status" 1)"
check "  and names on.pull_request" "$(contains "$out" 'image.yaml on.pull_request, which runs it, does not list ready_for_review')"
draft_on draft-types-string-ready "on:
  pull_request:
    types: ready_for_review"
check "a string types: ready_for_review passes" "$(is "$status" 0)"
draft_on draft-types-string-other "on:
  pull_request:
    types: opened"
check "a string types: opened is refused" "$(is "$status" 1)"
check "  and names on.pull_request" "$(contains "$out" 'image.yaml on.pull_request, which runs it, does not list ready_for_review')"

echo "case: a build step's own if: is a gate too, and is allowlisted the same way"
step_if() {
  local root=$1 expression=$2
  python3 - "$root/.github/workflows/image.yaml" "$expression" <<'PYEOF'
import sys
path, expression = sys.argv[1], sys.argv[2]
text = open(path).read()
marker = "      - uses: docker/build-push-action@v6\n"
replacement = "      - name: Build image\n        uses: docker/build-push-action@v6\n" + f"        if: {expression}\n"
open(path, "w").write(text.replace(marker, replacement))
PYEOF
}
root=$(fixture step-gate-unreadable)
step_if "$root" "github.ref == 'refs/heads/main'"
run_check "$root"
check "a step gate this check cannot evaluate is refused" "$(is "$status" 1)"
check "quotes the term" "$(contains "$out" "is narrowed by \`github.ref == 'refs/heads/main'\`")"

root=$(fixture step-gate-vars)
step_if "$root" "vars.RUN_IT"
run_check "$root"
check "a step gate on vars is refused too" "$(is "$status" 1)"

root=$(fixture step-gate-false)
step_if "$root" "false"
run_check "$root"
check "a step gate of false is refused too" "$(is "$status" 1)"

# A step's if: is not a job's, so no call mode is admitted there.
root=$(fixture call-mode-step-if)
call_modes "$root" "" ""
step_if "$root" "inputs.mode == ''"
run_check "$root"
check "a call-mode term in the build step's own if: is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "step 'Build image' builds or calls an image, and its if: is narrowed by \`inputs.mode == ''\`")"

echo "case: one gate is admitted as data, for one workflow and one job and no other"
# The live shape: the CI image's matrix job is skipped where the published image already
# carries the tree's recipe, which no path filter can say. The hatch is an entry
# in PINNED_IMAGE_GATES, keyed to the workflow, the job and the term's exact text.
#
# pin_gate <root> <workflow file> <job id> <term>: replaces the symlinked checker with a copy
# whose PINNED_IMAGE_GATES names one gate - the reviewed edit a refusal asks for. Editing the
# script is the point: the hatch is data in a reviewed file, not a shape a gate can claim.
pin_gate() {
  local root=$1
  rm -f "$root/.github/scripts/check-image-trigger-paths.sh"
  python3 - "$check_script" "$root/.github/scripts/check-image-trigger-paths.sh" "$2" "$3" "$4" <<'PYEOF'
import sys
source, destination, workflow, job, term = sys.argv[1:6]
text = open(source).read()
anchor = "PINNED_IMAGE_GATES: list[tuple[str, str, str, str]] = [\n"
entry = f"    ({workflow!r}, {job!r}, {term!r}, 'the argument a reviewer read'),\n"
assert anchor in text
open(destination, "w").write(text.replace(anchor, anchor + entry, 1))
PYEOF
  chmod +x "$root/.github/scripts/check-image-trigger-paths.sh"
}
published="steps.decide.outputs.publish == 'true'"

root=$(fixture pinned-gate-unlisted)
step_if "$root" "$published"
run_check "$root"
check "a gate on what the package already serves is refused unlisted" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "is narrowed by \`$published\`")"

root=$(fixture pinned-gate-listed)
step_if "$root" "$published"
pin_gate "$root" ".github/workflows/image.yaml" "docker" "$published"
run_check "$root"
check "  and goes green once listed" "$(is "$status" 0)"
check "  and the excusal names the if: it was read in" \
  "$(contains "$out" "listed in PINNED_IMAGE_GATES: .github/workflows/image.yaml: jobs.docker step 'Build image' if: \`$published\`")"

# Keyed to one job: the same term in a job no entry names is refused, and the entry that
# excused nothing fails beside it rather than standing as an exemption nobody reviews again.
root=$(fixture pinned-gate-other-job)
step_if "$root" "$published"
pin_gate "$root" ".github/workflows/image.yaml" "changes" "$published"
run_check "$root"
check "the same term in another job is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "is narrowed by \`$published\`")"
check "  and the entry that excused nothing fails too" \
  "$(contains "$out" "PINNED_IMAGE_GATES names .github/workflows/image.yaml job changes term")"

# And to one workflow: a second workflow of this tree, with a job of the same id and no such
# term, is not the holder the entry names either. (An entry for a workflow the tree does not
# hold at all is passed over, since this check runs over the fixtures here as well as over the
# repository, so the second workflow is a real one.)
root=$(fixture pinned-gate-other-workflow)
step_if "$root" "$published"
cat > "$root/.github/workflows/other.yaml" <<'YAML'
name: Other
on:
  workflow_dispatch:
jobs:
  docker:
    runs-on: ubuntu-24.04
    steps:
      - run: echo nothing is built here
YAML
pin_gate "$root" ".github/workflows/other.yaml" "docker" "$published"
run_check "$root"
check "the same term in another workflow is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "is narrowed by \`$published\`")"
check "  and the entry that excused nothing fails too" \
  "$(contains "$out" "PINNED_IMAGE_GATES names .github/workflows/other.yaml job docker term")"

echo "case: a file computed into a build's inputs is data, and then read like the context"
# The live shape: ci-image-build.yaml's build leg writes `labels:` using the recipe hash
# its prepare job computes with .github/scripts/ci_images.py. That file also selects the
# platforms, while no `COPY` names it and no key of the build step holds its path. The hatch is
# an entry in COMPUTED_BUILD_INPUTS, keyed to the workflow and the job that builds.
#
# computed_input <root> <workflow file> <job id> <path>: replaces the symlinked checker with a
# copy whose COMPUTED_BUILD_INPUTS names one file - the reviewed edit this hatch asks for, as
# pin_gate above does for a gate term.
computed_input() {
  local root=$1
  rm -f "$root/.github/scripts/check-image-trigger-paths.sh"
  python3 - "$check_script" "$root/.github/scripts/check-image-trigger-paths.sh" "$2" "$3" "$4" <<'PYEOF'
import sys
source, destination, workflow, job, path = sys.argv[1:6]
text = open(source).read()
anchor = "COMPUTED_BUILD_INPUTS: list[tuple[str, str, str, str]] = [\n"
entry = f"    ({workflow!r}, {job!r}, {path!r}, 'the argument a reviewer read'),\n"
assert anchor in text
open(destination, "w").write(text.replace(anchor, anchor + entry, 1))
PYEOF
  chmod +x "$root/.github/scripts/check-image-trigger-paths.sh"
}

root=$(fixture computed-input-unlisted)
mkdir -p "$root/scripts"
echo 'print("the hash the labels: carries")' > "$root/scripts/recipe.py"
run_check "$root"
check "a file no entry names is no input of the build" "$(is "$status" 0)"

root=$(fixture computed-input-listed)
mkdir -p "$root/scripts"
echo 'print("the hash the labels: carries")' > "$root/scripts/recipe.py"
computed_input "$root" ".github/workflows/image.yaml" "docker" "scripts/recipe.py"
run_check "$root"
check "the trigger owes it coverage once listed" "$(is "$status" 1)"
check "  and names the file the trigger leaves out" \
  "$(contains "$out" "does not cover scripts/recipe.py (computed into this build's inputs): scripts/recipe.py is built into the image")"

root=$(fixture computed-input-covered)
mkdir -p "$root/scripts"
echo 'print("the hash the labels: carries")' > "$root/scripts/recipe.py"
sed -i 's|      - "docker/\*\*"|      - "docker/**"\n      - "scripts/recipe.py"|' \
  "$root/.github/workflows/image.yaml"
computed_input "$root" ".github/workflows/image.yaml" "docker" "scripts/recipe.py"
run_check "$root"
check "and goes green once the trigger covers it" "$(is "$status" 0)"
check "  counting it among the inputs" \
  "$(contains "$out" 'docker/Dockerfile: checked 6 inputs (8 files)')"
check "  and printing the entry with the argument for it" \
  "$(contains "$out" "listed in COMPUTED_BUILD_INPUTS: .github/workflows/image.yaml: jobs.docker reads scripts/recipe.py - the argument a reviewer read")"

# An entry that reached no build fails rather than standing for nothing, as the gate list's
# does: a job renamed or no longer building would otherwise stop asking the trigger for a path.
root=$(fixture computed-input-other-job)
mkdir -p "$root/scripts"
echo 'print("the hash the labels: carries")' > "$root/scripts/recipe.py"
computed_input "$root" ".github/workflows/image.yaml" "changes" "scripts/recipe.py"
run_check "$root"
check "an entry naming a job that builds nothing fails" "$(is "$status" 1)"
check "  and says which entry" \
  "$(contains "$out" 'COMPUTED_BUILD_INPUTS names .github/workflows/image.yaml job changes, which builds no image there, as the reader of scripts/recipe.py')"

root=$(fixture computed-input-path-gone)
computed_input "$root" ".github/workflows/image.yaml" "docker" "scripts/gone.py"
run_check "$root"
check "an entry naming a file this tree has not got fails" "$(is "$status" 1)"
check "  and says which path" \
  "$(contains "$out" 'COMPUTED_BUILD_INPUTS names scripts/gone.py, which this tree has not got')"

root=$(fixture tripwire-bake-action)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
head, _, _ = text.partition("      - uses: docker/build-push-action@v6")
open(path, "w").write(f"{head}      - name: Bake\n        uses: docker/bake-action@v5\n")
PYEOF
run_check "$root"
check "V5 docker/bake-action is refused" "$(is "$status" 1)"
check "  and names the list to add it to" "$(contains "$out" 'add this action to NON_BUILDING_ACTIONS')"

echo "case: the build action's with: keys are an allowlist too"
# The oracle's repro: build-contexts names another tree the build reads, so dropping that tree
# from the filter would otherwise pass.
root=$(fixture with-build-contexts)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(text.replace(
    "          file: docker/Dockerfile\n",
    "          file: docker/Dockerfile\n          build-contexts: other=packages/other\n",
))
PYEOF
run_check "$root"
check "build-contexts is refused" "$(is "$status" 1)"
check "  and says what to do" "$(contains "$out" 'an input this check has not read')"

root=$(fixture with-secret-files)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(text.replace(
    "          file: docker/Dockerfile\n",
    "          file: docker/Dockerfile\n          secret-files: tok=./tok.txt\n",
))
PYEOF
run_check "$root"
check "secret-files is refused" "$(is "$status" 1)"

root=$(fixture with-known-inputs)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(text.replace(
    "          file: docker/Dockerfile\n",
    "          file: docker/Dockerfile\n          push: true\n          platforms: linux/amd64\n"
    "          cache-from: type=gha\n          secrets: |\n            tok=abc\n"
    "          outputs: type=image,name=ghcr.io/x/y,push-by-digest=true,push=true\n",
))
PYEOF
run_check "$root"
check "the inputs this check has read stay green" "$(is "$status" 0)"

root=$(fixture with-expression-context)
sed -i 's|          context: .$|          context: ${{ github.workspace }}|' "$root/.github/workflows/image.yaml"
run_check "$root"
check "a context that is not a plain repository path is refused" "$(is "$status" 1)"
check "  and says so" "$(contains "$out" 'not a plain repository path')"

echo "case: uses: is an allowlist, since a build action cannot be spotted by name"
for other in "depot/build-push-action@v1" "mr-smithers-excellent/docker-build-push@v6"; do
  root=$(fixture "uses-$(printf '%s' "$other" | tr -cd '[:alnum:]' | cut -c1-20)")
  python3 - "$root/.github/workflows/image.yaml" "$other" <<'PYEOF'
import sys
path, other = sys.argv[1], sys.argv[2]
text = open(path).read()
head, _, _ = text.partition("      - uses: docker/build-push-action@v6")
open(path, "w").write(f"{head}      - name: Other\n        uses: {other}\n")
PYEOF
  run_check "$root"
  check "$other is refused" "$(is "$status" 1)"
  check "  and names the list to add it to" "$(contains "$out" 'add this action to NON_BUILDING_ACTIONS')"
done

root=$(fixture uses-known-action)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(text.replace(
    "      - uses: docker/build-push-action@v6\n",
    "      - uses: actions/checkout@v5\n      - uses: docker/build-push-action@v6\n",
))
PYEOF
run_check "$root"
check "an action known to build nothing passes" "$(is "$status" 0)"

# The cache's restore and save halves are separate actions, so the list names each one.
root=$(fixture uses-cache-halves)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
sha = "0123456789abcdef0123456789abcdef01234567"
open(path, "w").write(text.replace(
    "      - uses: docker/build-push-action@v6\n",
    f"      - uses: actions/cache/restore@{sha}\n        with:\n          path: x\n          key: k\n"
    f"      - uses: docker/build-push-action@v6\n",
) + f"      - uses: actions/cache/save@{sha}\n        with:\n          path: x\n          key: k\n")
PYEOF
run_check "$root"
check "actions/cache/restore and actions/cache/save beside a build pass" "$(is "$status" 0)"

root=$(fixture uses-cache-other)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(text.replace(
    "      - uses: docker/build-push-action@v6\n",
    "      - uses: actions/cache/other@0123456789abcdef0123456789abcdef01234567\n"
    "      - uses: docker/build-push-action@v6\n",
))
PYEOF
run_check "$root"
check "another path under actions/cache is still refused" "$(is "$status" 1)"
check "  and names the list to add it to" "$(contains "$out" 'add this action to NON_BUILDING_ACTIONS')"

root=$(fixture tripwire-not-a-build)
run_step "$root" 'docker pull debian:trixie-slim'
run_check "$root"
check "a run step that does not build is not flagged" "$(contains "$out" 'this check covered 0 image builds')"
