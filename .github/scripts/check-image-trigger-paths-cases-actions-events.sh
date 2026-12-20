# shellcheck shell=bash
# .github/scripts/check-image-trigger-paths-cases-actions-events.sh
#
# The cases of check-image-trigger-paths.test.sh's part actions-events: local and called actions,
# the github.event_name and draft terms, build-only workflows, BUILD_PLUMBING_STEPS, and braces in a
# path filter. The harness sources this file after its own set -euo pipefail, test-lib.sh and its
# fixture helpers, in a process that runs this part alone; it is not run on its own.
# shellcheck disable=SC2154 # out and status (run_check), check_script and work are the harness's

echo "case: a local action is read, not trusted"
local_action() {
  local root=$1 body=$2
  mkdir -p "$root/.github/actions/local"
  printf '%s\n' "$body" > "$root/.github/actions/local/action.yml"
  python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
head, _, _ = text.partition("      - uses: docker/build-push-action@v6")
open(path, "w").write(f"{head}      - name: Local\n        uses: ./.github/actions/local\n")
PYEOF
}

root=$(fixture local-action-run-build)
local_action "$root" "name: Local
runs:
  using: composite
  steps:
    - shell: bash
      run: docker build -f docker/Dockerfile ."
run_check "$root"
check "a composite whose run step builds is refused" "$(is "$status" 1)"
check "  and names the action file" "$(contains "$out" '.github/actions/local/action.yml')"

root=$(fixture local-action-build-push)
local_action "$root" "name: Local
runs:
  using: composite
  steps:
    - uses: docker/build-push-action@v6
      with:
        context: .
        file: docker/Dockerfile"
run_check "$root"
check "a build-push-action inside a composite is READ as the build" "$(is "$status" 0)"
check "  and counts as one" "$(contains "$out" '(1 image build(s))')"

root=$(fixture local-action-container)
local_action "$root" "name: Local
runs:
  using: docker
  image: Dockerfile"
run_check "$root"
check "a container action is refused" "$(is "$status" 1)"
check "  and says why" "$(contains "$out" 'using: docker')"

root=$(fixture local-action-node-execsync)
local_action "$root" "name: Local
runs:
  using: node20
  main: index.js"
printf 'require("child_process").execSync("docker buildx build --load -f docker/Dockerfile .");\n' \
  > "$root/.github/actions/local/index.js"
run_check "$root"
check "a local node20 action is refused, since its program is unread" "$(is "$status" 1)"
check "  and says how to admit it" "$(contains "$out" 'add this action to NON_BUILDING_ACTIONS')"

root=$(fixture local-action-composite-appended)
mkdir -p "$root/.github/actions/setup-bun"
cat > "$root/.github/actions/setup-bun/action.yml" <<'ACTION'
name: Setup Bun
runs:
  using: composite
  steps:
    - uses: oven-sh/setup-bun@v2
    - shell: bash
      run: docker buildx build --load -f docker/Dockerfile .
ACTION
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(text.replace(
    "      - uses: docker/build-push-action@v6\n",
    "      - uses: ./.github/actions/setup-bun\n      - uses: docker/build-push-action@v6\n",
))
PYEOF
run_check "$root"
check "a build appended to a local composite is read, not trusted" "$(is "$status" 1)"
check "  and names the action file" "$(contains "$out" '.github/actions/setup-bun/action.yml')"

root=$(fixture local-action-javascript)
local_action "$root" "name: Local
runs:
  using: node20
  main: index.js"
run_check "$root"
check "a JavaScript action is admitted, so zero builds is what fails" "$(contains "$out" 'this check covered 0 image builds')"

echo "case: a ./ action under a second checkout of this repository is that action here"
base_action() {
  local root=$1 path=$2 uses=$3 repository=${4:-} second=""
  mkdir -p "$root/.github/actions/builder"
  cat > "$root/.github/actions/builder/action.yml" <<'ACTION'
name: Builder
runs:
  using: composite
  steps:
    - uses: docker/build-push-action@v6
      with:
        context: .
        file: docker/Dockerfile
ACTION
  # A command substitution drops the trailing newline, so `second` is the step's lines with
  # none, and the heredoc gives it a line of its own. Empty, it leaves a blank line there.
  # A fourth argument gives that checkout a `repository:`, which is the one way the directory
  # it writes holds a tree other than this one's.
  if [ -n "$path" ]; then
    second=$(printf '      - uses: actions/checkout@v5\n        with:\n          path: %s' "$path")
    [ -z "$repository" ] || second=$(printf '%s\n          repository: %s' "$second" "$repository")
  fi
  cat > "$root/.github/workflows/image.yaml" <<YAML
name: Image
on:
  push:
    branches: [main]
    paths:
      - "package.json"
      - "packages/app/**"
      - "docker/**"
      - ".dockerignore"
      - ".github/workflows/image.yaml"
  workflow_dispatch:
jobs:
  docker:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@v5
$second
      - uses: $uses
YAML
}

root=$(fixture base-checkout-action)
base_action "$root" base ./base/.github/actions/builder
run_check "$root"
check "a uses under the job's checkout at base is read as this tree's action" "$(is "$status" 0)"
check "  and its build counts" "$(contains "$out" '(1 image build(s))')"
check "  and its image inputs are checked" "$(contains "$out" 'docker/Dockerfile: checked 5 inputs')"
drop_path "$root" "packages/app/**"
run_check "$root"
check "an input that action's build reads is still owed" "$(is "$status" 1)"
check "  and the uncovered file is named" "$(contains "$out" "does not cover packages/app (docker/Dockerfile:3)")"

for written in ./base base/; do
  root=$(fixture "base-checkout-path-$(echo "$written" | tr './' '--')")
  base_action "$root" "$written" ./base/.github/actions/builder
  run_check "$root"
  check "a checkout path written $written resolves the same way" "$(is "$status" 0)"
done

root=$(fixture base-no-checkout)
base_action "$root" "" ./base/.github/actions/builder
run_check "$root"
check "the same uses with no second checkout is refused" "$(is "$status" 1)"
check "  with today's message" "$(contains "$out" 'uses ./base/.github/actions/builder, which has no action.yml this check can read')"

root=$(fixture base-checkout-elsewhere)
base_action "$root" vendor ./base/.github/actions/builder
run_check "$root"
check "the same uses under a checkout at another path is refused" "$(is "$status" 1)"
check "  with today's message" "$(contains "$out" 'uses ./base/.github/actions/builder, which has no action.yml this check can read')"

root=$(fixture base-checkout-missing-action)
base_action "$root" base ./base/.github/actions/absent
run_check "$root"
check "a name no action of this tree has is refused under the checkout too" "$(is "$status" 1)"
check "  with today's message" "$(contains "$out" 'uses ./base/.github/actions/absent, which has no action.yml this check can read')"

# A checkout of another repository writes that repository's tree at `base`, so `./base/<rest>`
# is a file of that repository and not this tree's `<rest>`, whatever this tree keeps there.
root=$(fixture base-checkout-foreign)
base_action "$root" base ./base/.github/actions/builder acme/other
run_check "$root"
check "a checkout of another repository at that path is refused" "$(is "$status" 1)"
check "  with the message a missing action gets" \
  "$(contains "$out" 'uses ./base/.github/actions/builder, which has no action.yml this check can read')"

root=$(fixture base-checkout-this-repository)
base_action "$root" base ./base/.github/actions/builder '${{ github.repository }}'
run_check "$root"
check "a checkout that names this repository is read as this tree, as one naming none is" "$(is "$status" 0)"

echo "case: a job that calls a workflow outside this repository is refused"
root=$(fixture job-uses-foreign)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(text + "  called:\n    uses: acme/ci/.github/workflows/image.yml@v1\n")
PYEOF
run_check "$root"
check "a foreign workflow_call is refused" "$(is "$status" 1)"
check "  and names it" "$(contains "$out" 'acme/ci/.github/workflows/image.yml@v1')"

results_pair() {
  local root=$1 file=$2 uses=$3
  cat > "$root/.github/workflows/ci-results.yaml" <<'YAML'
name: CI results
on:
  workflow_call:
jobs:
  docker:
    runs-on: ubuntu-24.04
    steps:
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: docker/Dockerfile
YAML
  cat > "$root/.github/workflows/$file" <<YAML
name: CI results push
on:
  push:
    paths:
      - "package.json"
      - "packages/app/**"
      - "docker/**"
      - ".dockerignore"
      - ".github/workflows/ci-results.yaml"
      - ".github/workflows/$file"
jobs:
  ci-results:
    uses: $uses
YAML
}

echo "case: a call of this repository's own workflow by the repository's name, at main, is refused"
root=$(fixture results-call-main)
results_pair "$root" ci-results-push.yaml cybermonklabs/legion/.github/workflows/ci-results.yaml@main
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "  with the message a call outside this repository gets" \
  "$(contains "$out" '.github/workflows/ci-results-push.yaml: jobs.ci-results calls cybermonklabs/legion/.github/workflows/ci-results.yaml@main, a workflow outside this repository')"

echo "case: a github.event_name conjunct narrows which events trigger the build"
two_events() {
  local root=$1 condition=$2
  cat > "$root/.github/workflows/image.yaml" <<YAML
name: Image
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
    paths:
      - "package.json"
      - "packages/app/**"
      - "docker/**"
      - ".dockerignore"
      - ".github/workflows/image.yaml"
      - "!packages/app/dist/**"
  push:
    branches: [main]
    paths:
      - "package.json"
      - "packages/app/**"
      - "docker/**"
      - ".github/workflows/image.yaml"
jobs:
  docker:
    if: $condition
    runs-on: ubuntu-24.04
    steps:
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: docker/Dockerfile
YAML
}

root=$(fixture event-control)
two_events "$root" "always()"
run_check "$root"
check "without an event term, push's gap fails" "$(is "$status" 1)"
check "  and names it" "$(contains "$out" 'image.yaml on.push.paths does not cover .dockerignore')"

root=$(fixture event-admits-pull-request)
two_events "$root" "github.event_name == 'pull_request'"
run_check "$root"
check "an event term admitting only pull_request leaves push's coverage unowed" "$(is "$status" 0)"
check "  checks pull_request" "$(contains "$out" 'against .github/workflows/image.yaml on.pull_request.paths')"
check "  and says push is not checked" "$(contains "$out" 'image.yaml on.push.paths: not checked, since jobs.docker.if admits no push run')"

root=$(fixture event-admits-pull-request-gap)
two_events "$root" "github.event_name == 'pull_request'"
sed -i '/^      - ".dockerignore"$/d' "$root/.github/workflows/image.yaml"
run_check "$root"
check "an input pull_request leaves out still fails" "$(is "$status" 1)"
check "  and names the admitted trigger" "$(contains "$out" 'image.yaml on.pull_request.paths does not cover .dockerignore')"

root=$(fixture event-admits-wrapped-cased)
two_events "$root" "\${{ github.event_name == 'Pull_Request' || github.event_name == 'merge_group' }}"
run_check "$root"
check "an || list of events, wrapped and in any case, is read the same" "$(is "$status" 0)"

root=$(fixture event-excludes-push)
two_events "$root" "github.event_name != 'push'"
run_check "$root"
check "!= 'push' excludes push" "$(is "$status" 0)"

root=$(fixture event-excludes-pull-request)
two_events "$root" "github.event_name != 'pull_request'"
run_check "$root"
check "!= 'pull_request' leaves push owed" "$(is "$status" 1)"
check "  and names push's gap" "$(contains "$out" 'image.yaml on.push.paths does not cover .dockerignore')"

root=$(fixture event-on-needed-job)
sed -i 's|^  docker:$|  gatekeeper:\n    if: github.event_name == '"'"'workflow_dispatch'"'"'\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo gate\n  docker:\n    needs: gatekeeper|' \
  "$root/.github/workflows/image.yaml"
run_check "$root"
check "an event term on a needed job narrows the build too" "$(is "$status" 0)"
check "  so push is not checked" "$(contains "$out" 'image.yaml on.push.paths: not checked, since jobs.gatekeeper.if admits no push run')"

echo "case: any other use of github.event_name stays refused"
shape_index=0
while IFS= read -r shape; do
  shape_index=$((shape_index + 1))
  root=$(fixture "event-refused-$shape_index")
  two_events "$root" "$shape"
  run_check "$root"
  check "if: $shape is refused" "$(is "$status" 1)"
  check "  and quotes the term" "$(contains "$out" 'which this check cannot')"
done <<'SHAPES'
github.event_name == 'pull_request' || vars.RUN_IT == 'true'
startsWith(github.event_name, 'pull')
github.event_name != 'push' || github.event_name != 'pull_request'
github.event_name == 'pull_request' || github.event_name != 'push'
${{ 'pull_request' == github.event_name }}
SHAPES

echo "case: !github.event.pull_request.draft is neutral only beside ready_for_review"
draft_gate() {
  local root=$1 line=$2
  sed -i "s|^  workflow_dispatch:\$|  pull_request:\n$line\n    paths:\n      - \"package.json\"\n      - \"packages/app/**\"\n      - \"!packages/app/dist/**\"\n      - \"docker/**\"\n      - \".dockerignore\"\n      - \".github/workflows/image.yaml\"\n&|" "$root/.github/workflows/image.yaml"
  sed -i 's|^  docker:$|&\n    if: ${{ !github.event.pull_request.draft }}|' "$root/.github/workflows/image.yaml"
}

root=$(fixture draft-ready-for-review)
draft_gate "$root" "    types: [opened, synchronize, reopened, ready_for_review]"
run_check "$root"
check "a draft term passes when pull_request lists ready_for_review" "$(is "$status" 0)"

root=$(fixture draft-no-ready-for-review)
draft_gate "$root" "    types: [opened, synchronize, reopened]"
run_check "$root"
check "a draft term fails without ready_for_review" "$(is "$status" 1)"
check "  and names the remedy" "$(contains "$out" 'add ready_for_review to the pull_request types')"

root=$(fixture draft-gate-default-types)
draft_gate "$root" "    branches: [main]"
run_check "$root"
check "a draft term fails on the default types, which leave ready_for_review out" "$(is "$status" 1)"
check "  and names the remedy" "$(contains "$out" 'add ready_for_review to the pull_request types')"

root=$(fixture draft-beside-event)
two_events "$root" "\${{ !github.event.pull_request.draft && github.event_name == 'pull_request' }}"
run_check "$root"
check "a draft term as one && conjunct beside an event term passes" "$(is "$status" 0)"

pr_trigger() {
  sed -i 's|^  workflow_dispatch:|  pull_request:\n    paths:\n      - "package.json"\n      - "packages/app/**"\n      - "docker/**"\n      - ".dockerignore"\n      - ".github/workflows/image.yaml"\n  workflow_dispatch:|' \
    "$1/.github/workflows/image.yaml"
}

echo "case: a pull request trigger of a build-only workflow that matches a file no build reads"
root=$(fixture pr-over-broad)
pr_trigger "$root"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the trigger and the file the .dockerignore drops" "$(contains "$out" 'image.yaml on.pull_request.paths matches packages/app/dist/out.js, which no image build reads')"
check "  and the remedy" "$(contains "$out" 'narrow the filter so it matches only files the build reads')"
check "the push trigger with the same paths is not refused" "$(is "$(contains "$out" 'on.push.paths matches')" false)"
sed -i 's|^  workflow_dispatch:|      - "!packages/app/dist/**"\n  workflow_dispatch:|' "$root/.github/workflows/image.yaml"
run_check "$root"
check "passes once a ! pattern drops it" "$(is "$status" 0)"
check "  and says so" "$(contains "$out" 'on.pull_request.paths: matches only files its image builds read')"

echo "case: a file in a matched directory that no COPY names"
root=$(fixture pr-uncopied)
pr_trigger "$root"
sed -i 's|      - "packages/app/\*\*"|      - "packages/**"|' "$root/.github/workflows/image.yaml"
sed -i 's|^  workflow_dispatch:|      - "!**/dist/**"\n  workflow_dispatch:|' "$root/.github/workflows/image.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the uncopied file" "$(contains "$out" 'on.pull_request.paths matches packages/other/readme.md, which no image build reads')"

echo "case: a job that needs the build still makes the workflow build-only"
root=$(fixture pr-needs-build)
pr_trigger "$root"
printf '  after:\n    needs: docker\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo done\n' >> "$root/.github/workflows/image.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "  on the over-broad trigger" "$(contains "$out" 'on.pull_request.paths matches packages/app/dist/out.js')"

echo "case: a workflow with a job that does not need the build answers for that job too"
root=$(fixture pr-other-job)
pr_trigger "$root"
printf '  test:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo test\n' >> "$root/.github/workflows/image.yaml"
run_check "$root"
check "passes" "$(is "$status" 0)"

echo "case: a called workflow whose job builds and then runs a step of its own"
# A job is the same job wherever its steps are: a caller's job holds its steps in the workflow it
# calls, so one whose called job builds an image and then runs a suite against it does more than
# build, and the caller's pull request trigger owes the suite's files.
root=$(fixture called-builds-only)
callers "$root"
sed -i 's|^  push:$|  pull_request:|' "$root/.github/workflows/release.yaml"
run_check "$root"
check "a caller's pull request trigger of a workflow that only builds is held to the files the build reads" "$(is "$status" 1)"
check "  and names a file no build reads" "$(contains "$out" 'release.yaml on.pull_request.paths (jobs.image) matches .*, which no image build reads')"

root=$(fixture called-does-more)
callers "$root"
sed -i 's|^  push:$|  pull_request:|' "$root/.github/workflows/release.yaml"
printf '      - run: echo test\n' >> "$root/.github/workflows/image.yaml"
run_check "$root"
check "a caller of a workflow whose job does more is left alone" "$(is "$status" 0)"
check "  and no file is named" "$(is "$(contains "$out" 'which no image build reads')" false)"

# The reason the three BUILD_PLUMBING_STEPS cases below write into their entry: the reviewed
# edit that says a step is the image build's own plumbing, so a job holding it still reads as
# building only.
plumbing_reason="the fixture pins it as plumbing of the image build"

echo "case: BUILD_PLUMBING_STEPS is held to the step it pins"
# The list is how a `run:` step of such a job says it is the build's own plumbing, and it is
# held to that step: a step that runs something else, or is gone, must not go on being excused.
root=$(fixture plumbing-pinned)
pr_trigger "$root"
extra_step "$root" 'echo "tag=v1" >> "$GITHUB_OUTPUT"'
step_id "$root" "Extra" "tag"
run_check "$root"
check "an unlisted run step makes the job do more, so its pull request trigger is left alone" "$(is "$status" 0)"
list_step "$root" BUILD_PLUMBING_STEPS "tag" "'echo \"tag=v1\" >> \"\$GITHUB_OUTPUT\"'" "$plumbing_reason"
run_check "$root"
check "a pinned run step is read as the build's plumbing" "$(is "$status" 1)"
check "  so the pull request trigger is held to the files the build reads" \
  "$(contains "$out" 'image.yaml on.pull_request.paths matches packages/app/dist/out.js, which no image build reads')"

root=$(fixture plumbing-text-moved)
extra_step "$root" 'echo "tag=v2" >> "$GITHUB_OUTPUT"'
step_id "$root" "Extra" "tag"
list_step "$root" BUILD_PLUMBING_STEPS "tag" "'echo \"tag=v1\" >> \"\$GITHUB_OUTPUT\"'" "$plumbing_reason"
run_check "$root"
check "an entry whose step runs something else is refused" "$(is "$status" 1)"
check "  and names the entry, the pinned text and the step's" \
  "$(contains "$out" "BUILD_PLUMBING_STEPS pins .github/workflows/image.yaml job docker step id 'tag' to \['echo \"tag=v1\" >> \"\$GITHUB_OUTPUT\"'\], and it runs \['echo \"tag=v2\" >> \"\$GITHUB_OUTPUT\"'\]")"

root=$(fixture plumbing-step-gone)
list_step "$root" BUILD_PLUMBING_STEPS "tag" "'echo \"tag=v1\" >> \"\$GITHUB_OUTPUT\"'" "$plumbing_reason"
run_check "$root"
check "an entry matching no step is refused" "$(is "$status" 1)"
check "  and says the key names none" "$(contains "$out" "step id 'tag', which matches 0 run steps; an entry must name exactly one")"

# workflow_paths.py treats a brace as a literal rather than an expansion; these two
# assert what this checker does with one: it refuses it in a GitHub paths filter by name, and it
# leaves the sources a .dockerignore brace does not drop owed.
echo "case: braces in a GitHub path filter are refused, and a .dockerignore reads them literally"
root=$(fixture github-paths-brace)
sed -i 's|      - "docker/\*\*"|      - "{docker/**,.dockerignore}"|' "$root/.github/workflows/image.yaml"
run_check "$root"
check "a GitHub paths pattern with braces is refused" "$(is "$status" 1)"
check "  and named" "$(contains "$out" 'on.push.paths has {docker/\*\*,.dockerignore}')"

root=$(fixture dockerignore-brace)
sed -i 's|"packages/app/\*\*"|"packages/app/package.json"|' "$root/.github/workflows/image.yaml"
printf 'packages/app/{src,dist}\n' > "$root/.dockerignore"
run_check "$root"
check "a .dockerignore brace drops nothing, as Docker reads it" "$(is "$status" 1)"
check "  so the sources stay owed" "$(contains "$out" "does not cover packages/app (docker/Dockerfile:3): packages/app/[a-z/.]* and 2 more are built")"
