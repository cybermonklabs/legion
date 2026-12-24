# shellcheck shell=bash disable=SC2154 # set by the harness that sources this file

echo "case: P2 - a certain build cannot be listed, whatever its entry says"
root=$(fixture unlistable-buildx-load)
extra_step "$root" "docker buildx build --load --file docker/Dockerfile ."
step_id "$root" "Extra" "really-builds"
allowlist "$root" "really-builds" "'docker buildx build --load --file docker/Dockerfile .'" "the reviewer called it harmless"
run_check "$root"
check "the entry is refused" "$(is "$status" 1)"
check "  and says why it cannot be listed" "$(contains "$out" "cannot be:")"
check "  and names the shape" "$(contains "$out" "is certainly a build, or a compose verb that builds from a file this step only names")"

root=$(fixture unlistable-not-offered)
extra_step "$root" "docker buildx build --load --file docker/Dockerfile ."
run_check "$root"
check "an unlisted certain build is refused" "$(is "$status" 1)"
check "  and the list is not offered" "$(contains "$out" "This shape cannot be listed in NOT_A_BUILD_STEPS")"

echo "case: P2 - a compose entry cannot outlive the compose file gaining build:"
# The step names a file it does not contain, so its own text cannot say whether it builds. An
# entry for it would stay green after x.yml grows a `build:`, so there is no entry to make.
root=$(fixture unlistable-compose-up)
extra_step "$root" "docker compose -f x.yml up -d"
step_id "$root" "Extra" "starts-services"
allowlist "$root" "starts-services" "'docker compose -f x.yml up -d'" "x.yml has no build: today"
run_check "$root"
check "the compose entry is refused" "$(is "$status" 1)"
check "  and --no-build is the remedy" "$(contains "$out" "Remove the entry; add --no-build")"

echo "case: P2 - an earthly entry is refused: its image comes from the Earthfile"
root=$(fixture unlistable-earthly)
extra_step "$root" "earthly +test"
step_id "$root" "Extra" "runs-tests"
allowlist "$root" "runs-tests" "'earthly +test'" "+test runs tests"
run_check "$root"
check "the earthly entry is refused" "$(is "$status" 1)"
check "  and says it cannot be listed" "$(contains "$out" "cannot be:")"

echo "case: P3 - an inner step under a caller with no id cannot be listed"
root=$(fixture composite-caller-without-id)
mkdir -p "$root/.github/actions/helper"
cat > "$root/.github/actions/helper/action.yml" <<'YAML'
name: Helper
runs:
  using: composite
  steps:
    - id: compiles-only
      shell: bash
      run: docker run --rm golang go build ./...
YAML
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(text + "      - name: Helper\n        uses: ./.github/actions/helper\n")
PYEOF
allowlist "$root" "compiles-only" "'docker run --rm golang go build ./...'" "an entry written for a job-level step"
run_check "$root"
check "the inner step does not answer to the bare id" "$(is "$status" 1)"
check "  and the remedy asks for the calling step's id" "$(contains "$out" "give the CALLING step an \`id:\`")"
check "  and the entry matches nothing" "$(contains "$out" "which matches 0 steps that build")"

echo "case: P3 - one composite used twice is two keys"
root=$(fixture composite-used-twice)
mkdir -p "$root/.github/actions/helper"
cat > "$root/.github/actions/helper/action.yml" <<'YAML'
name: Helper
runs:
  using: composite
  steps:
    - id: compiles-only
      shell: bash
      run: docker run --rm golang go build ./...
YAML
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(
    text
    + "      - name: First\n        id: first\n        uses: ./.github/actions/helper\n"
    + "      - name: Second\n        id: second\n        uses: ./.github/actions/helper\n"
)
PYEOF
allowlist "$root" "first/compiles-only" "'docker run --rm golang go build ./...'" "compiles a Go binary"
run_check "$root"
check "the second use is still refused" "$(is "$status" 1)"
check "  while the first is excused" "$(contains "$out" "step first/compiles-only:")"

echo "case: B1 - docker/build-push-action accepts call:, so a lint has a remedy it can take"
# `docker buildx build --check` is refused and cannot be reworded, so the remedy the check
# prints has to work: `call` picks the frontend method and names no path.
root=$(fixture build-action-call-check)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(
    text
    + "      - name: Lint\n        uses: docker/build-push-action@v6\n        with:\n"
    + "          context: .\n          file: docker/Dockerfile\n          call: check\n"
)
PYEOF
run_check "$root"
check "a call: check step is accepted" "$(is "$status" 0)"
check "  and is read as a build, not waved through" "$(contains "$out" "2 image build(s)")"

root=$(fixture build-action-call-check-uncovered)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
text = text.replace('      - "packages/app/**"\n', "")
open(path, "w").write(
    text
    + "      - name: Lint\n        uses: docker/build-push-action@v6\n        with:\n"
    + "          context: .\n          file: docker/Dockerfile\n          call: build\n"
)
PYEOF
run_check "$root"
check "a call: build step reads the same context and file" "$(is "$status" 1)"
check "  so an uncovered input is caught through it" "$(contains "$out" "packages/app")"

echo "case: B2 - a command whose own text says it only inspects can be listed"
root=$(fixture inspecting-listable)
extra_step "$root" "docker buildx build --check -f docker/Dockerfile ."
step_id "$root" "Extra" "lints-only"
allowlist "$root" "lints-only" "'docker buildx build --check -f docker/Dockerfile .'" "lints the Dockerfile, builds nothing"
run_check "$root"
check "the lint is excused once listed" "$(is "$status" 0)"

root=$(fixture inspecting-swapped-to-build)
extra_step "$root" "docker buildx build --load -f docker/Dockerfile ."
step_id "$root" "Extra" "lints-only"
allowlist "$root" "lints-only" "'docker buildx build --check -f docker/Dockerfile .'" "lints the Dockerfile, builds nothing"
run_check "$root"
check "swapping --check for --load is refused" "$(is "$status" 1)"
check "  and cannot be listed either" "$(contains "$out" "cannot be:")"

echo "case: B2 - inspecting does not reach a compose verb or earthly"
# Their build lives in a file the step only names, so no flag on the step can vouch for it.
root=$(fixture inspecting-compose-up)
extra_step "$root" "docker compose up --dry-run"
step_id "$root" "Extra" "dry-run-only"
allowlist "$root" "dry-run-only" "'docker compose up --dry-run'" "only a dry run"
run_check "$root"
check "compose up --dry-run stays unlistable" "$(is "$status" 1)"
check "  and says so" "$(contains "$out" "cannot be:")"

echo "case: a container-to-image command is certain, so no entry can excuse it"
while IFS='|' read -r label hits body; do
  [ -n "$label" ] || continue
  root=$(fixture "certain-$label")
  extra_step "$root" "$body"
  step_id "$root" "Extra" "makes-an-image"
  allowlist "$root" "makes-an-image" "$hits" "the reviewer called it harmless"
  run_check "$root"
  check "an entry for $label is refused" "$(is "$status" 1)"
  check "  saying it cannot be listed" "$(contains "$out" "cannot be:")"
done <<'CERTAIN'
docker-commit|'docker commit working app:ci'|docker commit working app:ci
docker-import|'docker import rootfs.tar app:ci'|docker import rootfs.tar app:ci
buildah-commit|'buildah commit working app:ci'|buildah commit working app:ci
CERTAIN

echo "case: an entry names one step, and only that step"
root=$(fixture listed-one-step-only)
extra_step "$root" "docker run --rm golang go build ./..."
step_id "$root" "Extra" "listed"
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(text + "      - name: Another\n        run: |\n          docker run --rm golang go build ./...\n")
PYEOF
allowlist "$root" "listed" "'docker run --rm golang go build ./...'" "a listed step"
run_check "$root"
check "the same command in an unlisted step is still refused" "$(is "$status" 1)"
check "  and it is the unlisted step that is named" "$(contains "$out" "Another builds an image in a run step")"
check "  and the listed step is excused" "$(contains "$out" "job docker: step listed:")"

echo "case: a compose refusal names the remedy that verb actually takes"
# Compose accepts --no-build on `up` and `create` only, so offering it for `run` or `watch`
# would be a remedy the tool rejects with "unknown flag".
root=$(fixture compose-remedy-up)
extra_step "$root" "docker compose -f compose/listener.compose.yml up -d"
run_check "$root"
check "compose up is offered --no-build" "$(contains "$out" "add --no-build")"

root=$(fixture compose-remedy-create)
extra_step "$root" "docker compose -f compose/listener.compose.yml create"
run_check "$root"
check "compose create is offered --no-build" "$(contains "$out" "add --no-build")"

# The second clause is an addition, not an alternative: building the image elsewhere does not
# stop `compose up` from building, so offering it on its own would be a remedy that still fails.
check "  and build-push-action is offered as an addition, not an alternative" \
  "$(contains "$out" "add --no-build, and build the image with docker/build-push-action if a service needs one")"

root=$(fixture compose-remedy-up-applied)
extra_step "$root" "docker compose -f compose/listener.compose.yml up -d --no-build"
run_check "$root"
check "  the printed remedy, written literally, is accepted for up" "$(is "$status" 0)"

root=$(fixture compose-remedy-create-applied)
extra_step "$root" "docker compose -f compose/listener.compose.yml create --no-build"
run_check "$root"
check "  and for create" "$(is "$status" 0)"

# `compose run` is offered a rewrite, and the rewrite is then run through the check: a remedy
# that still fails is no remedy. `compose watch` has none - it rebuilds by design and `--no-up`
# does not stop it - so it is named as an exception instead of being promised something.
root=$(fixture compose-remedy-run)
extra_step "$root" "docker compose -f compose/listener.compose.yml run --rm app pytest"
run_check "$root"
check "compose run is not offered --no-build"   "$(contains "$out" "\`--no-build\` is not a flag of \`compose run\`")"
check "  and is offered the exec rewrite"   "$(contains "$out" "docker compose up -d --no-build <service> && docker compose exec -T <service> <command>")"
check "  and running the built image" "$(contains "$out" "docker run --rm <image> <command>")"

root=$(fixture compose-remedy-run-applied-exec)
extra_step "$root" "docker compose -f compose/listener.compose.yml up -d --no-build app && docker compose -f compose/listener.compose.yml exec -T app pytest"
run_check "$root"
check "  the exec rewrite, written literally, is accepted" "$(is "$status" 0)"

root=$(fixture compose-remedy-run-applied-docker-run)
extra_step "$root" "docker run --rm app:ci pytest"
run_check "$root"
check "  running the built image is accepted" "$(is "$status" 0)"

root=$(fixture compose-remedy-watch)
extra_step "$root" "docker compose -f compose/listener.compose.yml watch"
run_check "$root"
check "compose watch is told there is no accepted remedy"   "$(contains "$out" "there is none this check accepts: \`compose watch\` rebuilds by design")"

root=$(fixture compose-remedy-watch-no-up)
extra_step "$root" "docker compose -f compose/listener.compose.yml watch --no-up"
run_check "$root"
check "  and --no-up does not stop it" "$(is "$status" 1)"

echo "case: --no-build must be a flag of the compose command, not a word in a value"
root=$(fixture compose-no-build-in-value)
extra_step "$root" "docker compose -f x.yml up -d -e X=--no-build"
run_check "$root"
check "a --no-build inside a value does not excuse the build" "$(is "$status" 1)"

echo "case: a compose subcommand that is not a build keeps its own remedy out of the way"
root=$(fixture compose-exec-run)
extra_step "$root" "docker compose exec app go run ./cmd/x"
run_check "$root"
check "compose exec running a go program is not a build" "$(is "$status" 0)"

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
