# shellcheck shell=bash disable=SC2154 # set by the harness that sources this file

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
sed -i 's|^  push:$|  pull_request:|' "$root/.github/workflows/caller.yaml"
run_check "$root"
check "a caller's pull request trigger of a workflow that only builds is held to the files the build reads" "$(is "$status" 1)"
check "  and names a file no build reads" "$(contains "$out" 'caller.yaml on.pull_request.paths (jobs.image) matches .*, which no image build reads')"

root=$(fixture called-does-more)
callers "$root"
sed -i 's|^  push:$|  pull_request:|' "$root/.github/workflows/caller.yaml"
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

# copied_file <root> <directory> <path>...: the Dockerfile's web stage copies <directory>, on its
# line 3, and the tree holds each <path>.
copied_file() {
  local root=$1 directory=$2
  shift 2
  sed -i "s|^COPY package.json ./\$|&\nCOPY $directory $directory|" "$root/docker/Dockerfile"
  for path in "$@"; do
    mkdir -p "$(dirname "$root/$path")"
    echo 'package tool' > "$root/$path"
  done
}

echo "case: a file under a directory the build copies whole that a path trigger leaves out"
root=$(fixture copied-directory-path-trigger)
copied_file "$root" packages/daemon packages/daemon/newpkg/main.go
run_check "$root"
check "fails" "$(is "$status" 1)"
check "  naming the trigger and its remedy" \
  "$(has_line "$out" "::error file=.github/workflows/image.yaml::.github/workflows/image.yaml on.push.paths does not cover packages/daemon (docker/Dockerfile:3): packages/daemon/newpkg/main.go is built into the image, so a commit touching only that builds no image; add a path covering it to that trigger")"

echo "case: two builds whose .dockerignore patterns warn alike print the warning once"
# Two builds whose .dockerignore patterns give one warning each, [[a] and [[b], from the same line
# of workflow_paths.py: Python prints it once, so the run prints it once. Its whole output, stderr
# included, is that of the same two builds where only the first pattern warns, which prints that
# warning once whatever the check does.
# two_builds <fixture> <the first build's .dockerignore> <the second build's .dockerignore>:
# image.yaml's job builds docker/Secondfile too, a copy of docker/Dockerfile beside its own
# .dockerignore; both copy packages/daemon, and image.yaml's push covers every path; out is the
# output with the fixture's path made `<root>`.
two_builds() {
  local root
  root=$(fixture "$1")
  sed -i 's|      - "package.json"|      - "**"|' "$root/.github/workflows/image.yaml"
  copied_file "$root" packages/daemon packages/daemon/newpkg/main.go
  printf '%b' "$2" > "$root/.dockerignore"
  cp "$root/docker/Dockerfile" "$root/docker/Secondfile"
  printf '%b' "$3" > "$root/docker/Secondfile.dockerignore"
  cat >> "$root/.github/workflows/image.yaml" <<'YAML'
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: docker/Secondfile
YAML
  run_check "$root"
  out=${out//"$root"/<root>}
}
warnings() { grep -c 'FutureWarning: Possible nested set at position 1' <<<"$out" || true; }
two_builds context-lists-warning-in-second-build '**/dist\n' '**/dist\n[[b]\n'
check "a pattern only the second build's own file holds warns" "$(is "$(warnings)" 1)"
two_builds context-lists-warning-in-one-build '**/dist\n[[a]\n' '**/dist\n'
one_warning=$out
two_builds context-lists-warning-across-builds '**/dist\n[[a]\n' '**/dist\n[[b]\n'
check "pass" "$(is "$status" 0)"
check "  printing their shared warning once" "$(is "$(warnings)" 1)"
check "  with the whole output of the builds where only the first pattern warns" "$(is "$out" "$one_warning")"
