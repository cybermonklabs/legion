# shellcheck shell=bash
# .github/scripts/check-image-trigger-paths-cases-entries.sh
#
# The cases of check-image-trigger-paths.test.sh's part entries: how a NOT_A_BUILD_STEPS entry
# names, pins and excuses one step, and the remedy each compose refusal names. The harness sources
# this file after its own set -euo pipefail, test-lib.sh and its fixture helpers, in a process that
# runs this part alone; it is not run on its own.
# shellcheck disable=SC2154 # out and status (run_check), check_script and work are the harness's

echo "case: an entry names a step by its id, pinned to the command a reviewer read"
root=$(fixture listed-by-id)
extra_step "$root" "docker run --rm golang go build ./..."
step_id "$root" "Extra" "compiles-only"
allowlist "$root" "compiles-only" "'docker run --rm golang go build ./...'" "compiles a Go binary in a container"
run_check "$root"
check "a listed step is excused" "$(is "$status" 0)"
check "  and the excusal names the id, the command and the reason" \
  "$(contains "$out" "listed in NOT_A_BUILD_STEPS: .github/workflows/image.yaml: job docker: step compiles-only: 'docker run --rm golang go build ./...' - compiles a Go binary in a container")"

echo "case: a step with no id cannot be listed, and its refusal says to give it one"
root=$(fixture listed-needs-an-id)
extra_step "$root" "docker run --rm golang go build ./..."
allowlist "$root" "compiles-only" "'docker run --rm golang go build ./...'" "would excuse it if ids did not matter"
run_check "$root"
check "a step without an id is still refused" "$(is "$status" 1)"
check "  and the remedy asks for an id" "$(contains "$out" "give the step an \`id:\`")"
check "  and the entry matching nothing fails too" "$(contains "$out" "which matches 0 steps that build")"

echo "case: T1 - two unnamed steps are two steps, not one"
root=$(fixture listed-two-unnamed)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(
    text
    + "      - run: docker run --rm golang go build ./...\n"
    + "      - run: docker build -f docker/Dockerfile .\n"
)
PYEOF
run_check "$root"
check "both unnamed steps are refused" "$(is "$status" 1)"
check "  the compiling one" "$(contains "$out" "'docker run --rm golang go build ./...'")"
check "  and the real build" "$(contains "$out" "'docker build -f docker/Dockerfile .'")"

echo "case: T2 - two steps sharing a name are told apart by id"
root=$(fixture listed-duplicate-names)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(
    text
    + "      - name: Extra\n        id: compiles-only\n        run: docker run --rm golang go build ./...\n"
    + "      - name: Extra\n        id: really-builds\n        run: docker build -f docker/Dockerfile .\n"
)
PYEOF
allowlist "$root" "compiles-only" "'docker run --rm golang go build ./...'" "compiles a Go binary in a container"
run_check "$root"
check "the twin that builds is still refused" "$(is "$status" 1)"
check "  and it is the build that is named" "$(contains "$out" "'docker build -f docker/Dockerfile .'")"
check "  while its namesake is excused" "$(contains "$out" "step compiles-only: 'docker run --rm golang go build ./...'")"

echo "case: T3 - a listed step that grows a build is refused, not carried by its entry"
root=$(fixture listed-drifted)
extra_step "$root" 'docker run --rm golang go build ./...\ndocker buildx build --load -f docker/Dockerfile .'
step_id "$root" "Extra" "compiles-only"
allowlist "$root" "compiles-only" "'docker run --rm golang go build ./...'" "compiles a Go binary in a container"
run_check "$root"
check "a drifted step is refused" "$(is "$status" 1)"
check "  and the entry cannot cover a certain build" "$(contains "$out" "cannot be:")"
check "  naming both commands" "$(contains "$out" "'docker run --rm golang go build ./...', 'docker buildx build --load -f docker/Dockerfile .'")"

echo "case: a deleted step's entry fails even when another step takes its name"
root=$(fixture listed-stale-by-deletion)
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(
    text + "      - name: Extra\n        id: successor\n        run: docker run --rm golang go build ./...\n"
)
PYEOF
allowlist "$root" "compiles-only" "'docker run --rm golang go build ./...'" "the step this described was deleted"
run_check "$root"
check "the stale entry fails" "$(is "$status" 1)"
check "  and names the id it cannot find" "$(contains "$out" "step id 'compiles-only', which matches 0 steps that build")"
check "  and the successor is refused on its own" "$(contains "$out" "Extra builds an image in a run step")"

echo "case: a listed step that stops reading as a build fails its entry"
root=$(fixture listed-no-longer-a-build)
extra_step "$root" "docker pull debian:trixie-slim"
step_id "$root" "Extra" "compiles-only"
allowlist "$root" "compiles-only" "'docker run --rm golang go build ./...'" "no longer runs any build word"
run_check "$root"
check "the entry with nothing left to excuse fails" "$(is "$status" 1)"
check "  and says to remove it or correct the id" "$(contains "$out" "remove it or correct the id")"

echo "case: an inner step of a local composite is keyed under the calling step's id"
root=$(fixture listed-composite-inner)
mkdir -p "$root/.github/actions/helper"
cat > "$root/.github/actions/helper/action.yml" <<'YAML'
name: Helper
runs:
  using: composite
  steps:
    - id: compiles
      shell: bash
      run: docker run --rm golang go build ./...
YAML
python3 - "$root/.github/workflows/image.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
open(path, "w").write(text + "      - name: Helper\n        id: helper\n        uses: ./.github/actions/helper\n")
PYEOF
run_check "$root"
check "the inner step is refused before it is listed" "$(is "$status" 1)"
allowlist "$root" "helper/compiles" "'docker run --rm golang go build ./...'" "compiles a Go binary in a container"
run_check "$root"
check "  and excused once listed under caller/inner" "$(is "$status" 0)"
check "  with the joined id in the log" "$(contains "$out" "step helper/compiles:")"

echo "case: every command in a step is reported, not just the first"
root=$(fixture listed-every-hit)
extra_step "$root" 'docker run --rm golang go build ./...\ndocker buildx build --load -f docker/Dockerfile .'
run_check "$root"
check "the refusal lists both commands" "$(contains "$out" "('docker run --rm golang go build ./...', 'docker buildx build --load -f docker/Dockerfile .')")"

echo "case: P1 - an entry pins the whole command, not the span the regex matched"
# An entry pins the WHOLE command as the detector reads it, so editing any part of a hitting
# command re-opens the review. The matched span would not: it is `docker buildx build` in both
# `docker buildx build --check .` and `docker buildx build --load -t x .`.
root=$(fixture pinned-full-text)
extra_step "$root" "docker run --rm golang go build ./..."
step_id "$root" "Extra" "compiles-only"
allowlist "$root" "compiles-only" "'docker run --rm golang go build ./...'" "compiles a Go binary in a container"
run_check "$root"
check "the reviewed command is excused" "$(is "$status" 0)"

root=$(fixture pinned-full-text-edited)
extra_step "$root" "docker run --rm golang go build ./cmd/..."
step_id "$root" "Extra" "compiles-only"
allowlist "$root" "compiles-only" "'docker run --rm golang go build ./...'" "compiles a Go binary in a container"
run_check "$root"
check "an edited command is no longer described by the entry" "$(is "$status" 1)"
check "  and the message names what was reviewed" "$(contains "$out" "reviewed as running 'docker run --rm golang go build ./...'")"
check "  and what it runs now" "$(contains "$out" "now runs 'docker run --rm golang go build ./cmd/...'")"

echo "case: P1 - a repeated command is reported twice, not folded into one"
root=$(fixture pinned-not-deduplicated)
extra_step "$root" 'docker run --rm golang go build ./...\ndocker run --rm golang go build ./...'
run_check "$root"
check "both lines are printed" "$(contains "$out" "('docker run --rm golang go build ./...', 'docker run --rm golang go build ./...')")"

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
