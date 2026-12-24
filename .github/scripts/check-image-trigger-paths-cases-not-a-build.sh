# shellcheck shell=bash disable=SC2154 # set by the harness that sources this file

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
