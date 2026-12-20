# shellcheck shell=bash
# .github/scripts/check-image-trigger-paths-cases-not-a-build.sh
#
# The cases of check-image-trigger-paths.test.sh's part not-a-build: a step that runs a build word
# without building is refused until it is listed, a false positive the anchored layer calls certain
# cannot be listed, and a command the detector does not see needs no entry. The harness sources this
# file after its own set -euo pipefail, test-lib.sh and its fixture helpers, in a process that runs
# this part alone; it is not run on its own.
# shellcheck disable=SC2154 # out and status (run_check), check_script and work are the harness's

echo "case: a step that runs a build word without building is refused until it is listed"
# The detector is broad on purpose, so a step that runs a build word without building an image
# is refused too - and the only way out is its own entry in NOT_A_BUILD_STEPS, which is data a
# reviewer reads, not a pattern anyone can spell their way into.
while IFS='|' read -r label hits body; do
  [ -n "$label" ] || continue
  root=$(fixture "fp-$label")
  extra_step "$root" "$body"
  run_check "$root"
  check "non-build $label is refused unlisted" "$(is "$status" 1)"
  check "  and prints the matched text" "$(contains "$out" "builds an image in a run step ($hits)")"
  root=$(fixture "fp-listed-$label")
  extra_step "$root" "$body"
  step_id "$root" "Extra" "not-a-build"
  allowlist "$root" "not-a-build" "$hits" "runs a build word without building an image"
  run_check "$root"
  check "  and goes green once listed" "$(is "$status" 0)"
  check "  and the excusal names the id, hits and reason" "$(contains "$out" "job docker: step not-a-build: $hits - runs a build word without building an image")"
done <<'FALSEPOSITIVES'
docker-h-build-example|'docker -H build.example.com:2375 pull alpine'|docker -H build.example.com:2375 pull alpine
docker-config-build-docker|'docker --config build/.docker pull alpine'|docker --config build/.docker pull alpine
docker-buildx-bake-print-2|'docker buildx bake --print'|docker buildx bake --print
docker-buildx-build-check-2|'docker buildx build --check .'|docker buildx build --check .
docker-buildx-build-help|'docker buildx build --help'|docker buildx build --help
docker-buildx-build-call-2|'docker buildx build --call=check .'|docker buildx build --call=check .
docker-buildx-bake-list|'docker buildx bake --list=targets'|docker buildx bake --list=targets
docker-compose-build-dry|'docker compose build --dry-run'|docker compose build --dry-run
docker-context-build-pull|'docker --context build pull alpine'|docker --context build pull alpine
docker-h-build-corp|'docker -H build.corp pull alpine'|docker -H build.corp pull alpine
docker-run-rm-golang|'docker run --rm golang go build ./...'|docker run --rm golang go build ./...
docker-exec-app-make|'docker exec app make build'|docker exec app make build
docker-run-alpine-echo|'docker run alpine echo a b'|docker run alpine echo a b
docker-run-v-pwd|'docker run -v $PWD:/w -w /w golang go build ./...'|docker run -v "$PWD":/w -w /w golang go build ./...
docker-build-help|'docker build --help'|docker build --help
docker-buildx-build-check-3|'docker buildx build --check -f docker/Dockerfile .'|docker buildx build --check -f docker/Dockerfile .
FALSEPOSITIVES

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
