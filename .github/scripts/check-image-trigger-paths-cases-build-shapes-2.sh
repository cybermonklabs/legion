# shellcheck shell=bash
# .github/scripts/check-image-trigger-paths-cases-build-shapes-2.sh
#
# The cases of check-image-trigger-paths.test.sh's part build-shapes-2: the second half of the
# build-shape table, and the continuation form. The harness sources this file after its own
# set -euo pipefail, test-lib.sh and its fixture helpers, in a process that runs this part alone; it
# is not run on its own.
# shellcheck disable=SC2154 # out and status (run_check), check_script and work are the harness's

echo "case: every build shape is refused, and only a listed step is excused: the second half of the table"
refuse_build_shapes <<'BUILDS'
skaffold-default-repo-r|skaffold --default-repo=r build
img-debug-build-f|img --debug build -f docker/Dockerfile .
docker-build-f-docker-4|docker "build" -f docker/Dockerfile .
finch-build-f-docker|finch build -f docker/Dockerfile .
gradlew-jibdockerbuild|./gradlew jibDockerBuild
df-h-then-docker|df -h\ndocker buildx build --load -f docker/Dockerfile .
docker-version-then-docker|docker --version\ndocker buildx build --load -f docker/Dockerfile .
sha256sum-check-sums-txt|sha256sum --check sums.txt\ndocker build -f docker/Dockerfile .
kubectl-apply-dry-run|kubectl apply --dry-run=client -f k8s/\ndocker build -f docker/Dockerfile .
helm-template-help-then|helm template --help\ndocker build -f docker/Dockerfile .
docker-buildx-bake-print|docker buildx bake --print\ndocker buildx build --load -f docker/Dockerfile .
docker-build-f-docker-5|docker build -f docker/Dockerfile . && df -h
timeout-900-docker-build|timeout 900 docker build -f docker/Dockerfile .
time-docker-build-f|time docker build -f docker/Dockerfile .
nice-n-10-docker|nice -n 10 docker build -f docker/Dockerfile .
exec-docker-build-f|exec docker build -f docker/Dockerfile .
sudo-e-docker-build|sudo -E docker build -f docker/Dockerfile .
command-docker-build-f|command docker build -f docker/Dockerfile .
env-foo-1-docker|env FOO=1 docker build -f docker/Dockerfile .
usr-bin-docker-build|/usr/bin/docker build -f docker/Dockerfile .
if-docker-build-f|if ! docker build -f docker/Dockerfile .; then exit 1; fi
for-t-in-a|for t in a b; do docker build -f docker/Dockerfile . ; done
until-docker-build-f|until docker build -f docker/Dockerfile .; do sleep 1; done
docker-build-f-docker-6|{ docker build -f docker/Dockerfile . ; }
sh-euc-docker-build|sh -euc "docker build -f docker/Dockerfile ."
sleep-5-then-docker|sleep 5\ndocker build -f docker/Dockerfile .
echo-run-docker-build|echo run docker build now
docker-compose-up-d|docker compose up -d\n# we pass --no-build in CI
docker-compose-f-x|docker compose -f x.yml run --rm --build app
docker-then-buildx-build|docker \\\n  buildx build --load -f docker/Dockerfile .
docker-buildx-build-load-3|docker buildx build --load -f docker/Dockerfile . # --help
podman-compose-up|podman-compose up
docker-debug-build-f|docker --debug build -f docker/Dockerfile .
docker-d-buildx-build|docker -D buildx build --load -f docker/Dockerfile .
buildctl-addr-tcp-h|buildctl --addr tcp://h:1234 --debug build --frontend dockerfile.v0
docker-context-ci-compose|docker --context ci compose build
docker-h-ssh-builder|docker -H ssh://builder compose build
podman-log-level-debug|podman --log-level debug compose build
nerdctl-namespace-k8s-io|nerdctl --namespace k8s.io compose build
docker-context-ci-compose-2|docker --context ci compose run --build app true
docker-context-ci-compose-3|docker --context ci compose up -d --build
docker-buildx-build-call|docker buildx build --call build --load -f docker/Dockerfile .
docker-context-ci-compose-4|docker --context ci compose up -d
docker-config-cat-f|docker --config "$(cat f | head -1)" build -t x .
docker-build-build-arg|docker build --build-arg NODE_VERSION=$(node --version | tr -d v) -f docker/Dockerfile .
docker-build-build-arg-2|docker build --build-arg BUN_VERSION="$(bun --version | cut -d. -f1-2)" -f docker/Dockerfile .
docker-buildx-build-f-2|docker "buildx" build -f docker/Dockerfile .
docker-image-build-f-2|docker "image" build -f docker/Dockerfile .
podman-url-build-example|podman --url build.example:8888 build -f docker/Dockerfile .
docker-compose-f-build|docker compose -f build-compose.yml up -d
docker-compose-p-run|docker compose -p run-tests up -d
docker-compose-profile-up|docker compose --profile up-stack up -d
docker-compose-project-directory|docker compose --project-directory=${{ env.COMPOSE_DIR }} -f x.yml up -d
docker-build-f-docker-7|docker build -f docker/Dockerfile .\ndocker buildx bake --load listener
docker-compose-up-dry|docker compose up --dry-run
docker-container-commit-c|docker container commit c probe
podman-container-commit-c|podman container commit c probe
earthly-docker-2|earthly ./+docker
earthly-push-docker|earthly --push ./+docker
earthly-github-com-o|earthly github.com/o/r+test
docker-buildx-build-check|docker buildx build --check=false --load -f docker/Dockerfile .
docker-compose-f-x-2|docker compose -f x.yml run app true
docker-compose-f-x-3|docker compose -f x.yml watch
docker-compose-f-x-4|docker compose -f x.yml up -d -e X=--no-build
BUILDS

# The continuation form cannot go in the table: its body spans two lines.
root=$(fixture build-continuation)
run_step "$root" 'docker \
  buildx build --load -f docker/Dockerfile .'
run_check "$root"
check "build shape continuation is refused" "$(is "$status" 1)"
check "  and names the step" "$(contains "$out" "Build builds an image in a run step")"
