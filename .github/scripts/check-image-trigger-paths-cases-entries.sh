# shellcheck shell=bash disable=SC2154 # set by the harness that sources this file

echo "case: a false positive the anchored layer calls certain cannot be listed at all"
# What these build is not in the step: a compose verb builds what its compose file says, and
# `earthly +target` what the Earthfile's SAVE IMAGE says, so no pinned command text could
# describe either and the list is not offered. A shape whose own text says it only inspects
# (`--print`, `--check`, `--dry-run`) is listable instead, and sits in the table above.
while IFS='|' read -r label hits body; do
  [ -n "$label" ] || continue
  root=$(fixture "unlistable-$label")
  extra_step "$root" "$body"
  run_check "$root"
  check "certain shape $label is refused" "$(is "$status" 1)"
  check "  and the list is not offered" "$(contains "$out" "This shape cannot be listed in NOT_A_BUILD_STEPS")"
  root=$(fixture "unlistable-listed-$label")
  extra_step "$root" "$body"
  step_id "$root" "Extra" "not-a-build"
  allowlist "$root" "not-a-build" "$hits" "the reviewer thought it built nothing"
  run_check "$root"
  check "  and an entry for it is refused" "$(is "$status" 1)"
  check "  saying it cannot be listed" "$(contains "$out" "cannot be:")"
done <<'UNLISTABLE'
docker-compose-run-no|'docker compose run --no-build app ./test.sh --build'|docker compose run --no-build app ./test.sh --build
earthly-test|'earthly +test'|earthly +test
UNLISTABLE

echo "case: a command the detector does not see needs no entry"
while IFS='|' read -r label body; do
  [ -n "$label" ] || continue
  root=$(fixture "unseen-$label")
  extra_step "$root" "$body"
  run_check "$root"
  check "non-build $label needs no entry" "$(is "$status" 0)"
  check "  and nothing is excused" "$(is "$(printf '%s' "$out" | grep -c 'listed in NOT_A_BUILD_STEPS')" 0)"
done <<'UNSEEN'
earthly-version|earthly --version
docker-pull-gcr-io|docker pull gcr.io/kaniko-project/executor:latest
docker-buildx-builder-buildkit|docker buildx --builder buildkit prune
docker-buildx-builder-buildkit-2|docker buildx --builder buildkit ls
docker-compose-f-compose-5|docker compose -f compose/listener.compose.yml up -d --no-build
docker-buildx-imagetools-inspect|docker buildx imagetools inspect app:ci
docker-buildx-create-use|docker buildx create --use
docker-pull-x-make|docker pull x; make build
echo-run-docker-build-2|echo "run docker build to make the image"
df-h|df -h
docker-build-f-docker-8|# docker build -f docker/Dockerfile .
docker-compose-exec-t|docker compose exec -T app npm run test
docker-compose-logs-run|docker compose logs run-worker
docker-compose-exec-app|docker compose exec app ./bin/up.sh up
UNSEEN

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
