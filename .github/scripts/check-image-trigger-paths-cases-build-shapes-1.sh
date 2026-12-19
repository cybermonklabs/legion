# shellcheck shell=bash
# .github/scripts/check-image-trigger-paths-cases-build-shapes-1.sh
#
# The cases of check-image-trigger-paths.test.sh's part build-shapes-1: every run-step command that
# builds an image is refused, and only a listed step is excused: the first half of the table. The
# harness sources this file after its own set -euo pipefail, test-lib.sh and its fixture helpers, in
# a process that runs this part alone; it is not run on its own.
# shellcheck disable=SC2154 # out and status (run_check), check_script and work are the harness's

echo "case: every build shape is refused, and only a listed step is excused"
# A table, not single literals: every row is a real invocation, asserting the refusal, that the
# step is named and that the matched text is printed, so no row can pass on the zero-build
# guard. `\n` in a body is a newline: a build under a wrapper, or after an inspecting command,
# is the shape that hid an escape hatch in every pattern-based veto this replaced.
refuse_build_shapes <<'BUILDS'
docker-build-f-docker|docker build -f docker/Dockerfile .
docker-buildx-build-load|docker buildx build --load -f docker/Dockerfile .
docker-buildx-b-load|docker buildx b --load -f docker/Dockerfile .
docker-buildx-b|docker buildx b .
docker-buildx-b-t|docker buildx b -t x .
docker-buildx-b-2|docker  buildx   b .
docker-buildx-bake-load|docker buildx bake --load listener
docker-image-build-f|docker image build -f docker/Dockerfile .
docker-builder-build-f|docker builder build -f docker/Dockerfile .
docker-context-remote-build|docker --context remote build -f docker/Dockerfile .
docker-h-tcp-x|docker -H tcp://x:2375 build -f docker/Dockerfile .
docker-buildx-builder-mybuilder|docker buildx --builder mybuilder build -f docker/Dockerfile .
sudo-docker-build-f|sudo docker build -f docker/Dockerfile .
docker-buildkit-1-docker|DOCKER_BUILDKIT=1 docker build -f docker/Dockerfile .
img-docker-buildx-build|img=$(docker buildx build --load -q -f docker/Dockerfile .)
img-docker-buildx-build-2|img=`docker buildx build --load -q -f docker/Dockerfile .`
echo-img-docker-buildx|echo "IMG=$(docker buildx build --load -q -f docker/Dockerfile .)" >> $GITHUB_ENV
eval-docker-build-f|eval "docker build -f docker/Dockerfile ."
bash-c-docker-buildx|bash -c "docker buildx build --load -f docker/Dockerfile ."
docker-buildx-build-load-2|(docker buildx build --load -f docker/Dockerfile .)
docker-compose-up-build|docker compose up --build -d
docker-compose-build-listener|docker-compose build listener
podman-compose-up-build|podman compose up --build -d
podman-build-f-docker|podman build -f docker/Dockerfile .
nerdctl-build-f-docker|nerdctl build -f docker/Dockerfile .
depot-build-f-docker|depot build -f docker/Dockerfile .
buildah-bud-f-docker|buildah bud -f docker/Dockerfile .
buildctl-build-frontend-dockerfile|buildctl build --frontend dockerfile.v0
ko-build-cmd-listener|ko build ./cmd/listener
pack-build-app-path|pack build app --path .
skaffold-build-file-output|skaffold build --file-output out.json
earthly-docker|earthly +docker
crane-append-f-layer|crane append -f layer.tar -t app:ci
mvn-compile-jib-dockerbuild|mvn compile jib:dockerBuild
docker-build-f-docker-2|"$DOCKER" build -f docker/Dockerfile .
kaniko-executor-dockerfile-docker|/kaniko/executor --dockerfile docker/Dockerfile --context .
docker-build-f-docker-3|"docker" build -f docker/Dockerfile .
which-docker-build-f|$(which docker) build -f docker/Dockerfile .
docker-docker-build-f|${DOCKER:-docker} build -f docker/Dockerfile .
docker-docker-build-f-2|"${DOCKER:-docker}" build -f docker/Dockerfile .
docker-config-tmp-a|docker --config "/tmp/a b" build -f docker/Dockerfile .
docker-context-env-x|docker --context ${{ env.X }} build -f docker/Dockerfile .
docker-buildx-builder-steps|docker buildx --builder ${{ steps.buildx.outputs.name }} build -f docker/Dockerfile .
nerdctl-compose-build|nerdctl compose build
nerdctl-compose-up-build|nerdctl compose up --build
depot-bake-listener|depot bake listener
buildah-from-scratch-buildah|buildah from scratch && buildah commit working-container app:ci
buildctl-addr-tcp-x|buildctl --addr tcp://x:1234 build --frontend dockerfile.v0
buildctl-daemonless-sh-build|buildctl-daemonless.sh build --frontend dockerfile.v0
docker-buildx-build-f|docker-buildx build -f docker/Dockerfile .
buildx-build-f-docker|buildx build -f docker/Dockerfile .
img-build-f-docker|img build -f docker/Dockerfile .
docker-commit-working-app|docker commit working app:ci
docker-import-rootfs-tar|docker import rootfs.tar app:ci
ko-resolve-f-config|ko resolve -f config/
ko-apply-f-config|ko apply -f config/
skaffold-run|skaffold run
docker-compose-f-compose|docker compose -f compose/listener.compose.yml up -d
docker-compose-f-compose-2|docker compose -f compose/listener.compose.yml run app
docker-compose-f-compose-3|docker compose -f compose/listener.compose.yml create
docker-compose-f-compose-4|docker compose -f compose/listener.compose.yml watch
ko-verbose-build-cmd|ko --verbose build ./cmd/listener
pack-quiet-build-app|pack --quiet build app --path .
BUILDS
