# shellcheck shell=bash disable=SC2154 # set by the harness that sources this file

run_step() {
  local root=$1 body=$2
  python3 - "$root/.github/workflows/image.yaml" "$body" <<'PYEOF'
import sys
path, body = sys.argv[1], sys.argv[2]
indented = "\n".join("          " + line for line in body.replace("\\n", "\n").splitlines())
text = open(path).read()
head, _, _ = text.partition("      - uses: docker/build-push-action@v6")
open(path, "w").write(f"{head}      - name: Build\n        run: |\n{indented}\n")
PYEOF
}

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

echo "case: every build shape is refused, and only a listed step is excused"
# Put each shape in a separately named step so one checker run can exercise the entire table.
# A refusal for one step cannot satisfy another step's assertions. Escaped newlines still make
# multi-line run bodies, including builds after a command that only inspects.
root=$(fixture build-shapes)
declare -a build_labels=()
declare -A build_kinds=() build_diagnostics=()
while IFS='|' read -r label certain body; do
  [ -n "$label" ] || continue
  if [[ -v 'build_kinds[$label]' ]]; then
    echo "duplicate build shape: $label" >&2
    exit 1
  fi
  build_labels+=("$label")
  build_kinds[$label]=$certain
  printf '      - name: Build %s\n        run: |\n' "$label"
  while IFS= read -r line; do
    printf '          %s\n' "$line"
  done <<<"${body//\\n/$'\n'}"
done >> "$root/.github/workflows/image.yaml" <<'BUILDS'
docker-build-f-docker|yes|docker build -f docker/Dockerfile .
docker-buildx-build-load|yes|docker buildx build --load -f docker/Dockerfile .
docker-buildx-b-load|yes|docker buildx b --load -f docker/Dockerfile .
docker-buildx-b|yes|docker buildx b .
docker-buildx-b-t|yes|docker buildx b -t x .
docker-buildx-b-2|yes|docker  buildx   b .
docker-buildx-bake-load|yes|docker buildx bake --load listener
docker-image-build-f|yes|docker image build -f docker/Dockerfile .
docker-builder-build-f|yes|docker builder build -f docker/Dockerfile .
docker-context-remote-build|yes|docker --context remote build -f docker/Dockerfile .
docker-h-tcp-x|yes|docker -H tcp://x:2375 build -f docker/Dockerfile .
docker-buildx-builder-mybuilder|yes|docker buildx --builder mybuilder build -f docker/Dockerfile .
sudo-docker-build-f|yes|sudo docker build -f docker/Dockerfile .
docker-buildkit-1-docker|yes|DOCKER_BUILDKIT=1 docker build -f docker/Dockerfile .
img-docker-buildx-build|yes|img=$(docker buildx build --load -q -f docker/Dockerfile .)
img-docker-buildx-build-2|yes|img=`docker buildx build --load -q -f docker/Dockerfile .`
echo-img-docker-buildx|yes|echo "IMG=$(docker buildx build --load -q -f docker/Dockerfile .)" >> $GITHUB_ENV
eval-docker-build-f|yes|eval "docker build -f docker/Dockerfile ."
bash-c-docker-buildx|yes|bash -c "docker buildx build --load -f docker/Dockerfile ."
docker-buildx-build-load-2|yes|(docker buildx build --load -f docker/Dockerfile .)
docker-compose-up-build|yes|docker compose up --build -d
docker-compose-build-listener|yes|docker-compose build listener
podman-compose-up-build|yes|podman compose up --build -d
podman-build-f-docker|yes|podman build -f docker/Dockerfile .
nerdctl-build-f-docker|yes|nerdctl build -f docker/Dockerfile .
depot-build-f-docker|yes|depot build -f docker/Dockerfile .
buildah-bud-f-docker|yes|buildah bud -f docker/Dockerfile .
buildctl-build-frontend-dockerfile|yes|buildctl build --frontend dockerfile.v0
ko-build-cmd-listener|yes|ko build ./cmd/listener
pack-build-app-path|yes|pack build app --path .
skaffold-build-file-output|yes|skaffold build --file-output out.json
earthly-docker|yes|earthly +docker
crane-append-f-layer|yes|crane append -f layer.tar -t app:ci
mvn-compile-jib-dockerbuild|yes|mvn compile jib:dockerBuild
docker-build-f-docker-2|yes|"$DOCKER" build -f docker/Dockerfile .
kaniko-executor-dockerfile-docker|yes|/kaniko/executor --dockerfile docker/Dockerfile --context .
docker-build-f-docker-3|yes|"docker" build -f docker/Dockerfile .
which-docker-build-f|yes|$(which docker) build -f docker/Dockerfile .
docker-docker-build-f|yes|${DOCKER:-docker} build -f docker/Dockerfile .
docker-docker-build-f-2|yes|"${DOCKER:-docker}" build -f docker/Dockerfile .
docker-config-tmp-a|yes|docker --config "/tmp/a b" build -f docker/Dockerfile .
docker-context-env-x|yes|docker --context ${{ env.X }} build -f docker/Dockerfile .
docker-buildx-builder-steps|yes|docker buildx --builder ${{ steps.buildx.outputs.name }} build -f docker/Dockerfile .
nerdctl-compose-build|yes|nerdctl compose build
nerdctl-compose-up-build|yes|nerdctl compose up --build
depot-bake-listener|yes|depot bake listener
buildah-from-scratch-buildah|yes|buildah from scratch && buildah commit working-container app:ci
buildctl-addr-tcp-x|yes|buildctl --addr tcp://x:1234 build --frontend dockerfile.v0
buildctl-daemonless-sh-build|yes|buildctl-daemonless.sh build --frontend dockerfile.v0
docker-buildx-build-f|yes|docker-buildx build -f docker/Dockerfile .
buildx-build-f-docker|yes|buildx build -f docker/Dockerfile .
img-build-f-docker|yes|img build -f docker/Dockerfile .
docker-commit-working-app|yes|docker commit working app:ci
docker-import-rootfs-tar|yes|docker import rootfs.tar app:ci
ko-resolve-f-config|yes|ko resolve -f config/
ko-apply-f-config|yes|ko apply -f config/
skaffold-run|yes|skaffold run
docker-compose-f-compose|yes|docker compose -f compose/listener.compose.yml up -d
docker-compose-f-compose-2|yes|docker compose -f compose/listener.compose.yml run app
docker-compose-f-compose-3|yes|docker compose -f compose/listener.compose.yml create
docker-compose-f-compose-4|yes|docker compose -f compose/listener.compose.yml watch
ko-verbose-build-cmd|yes|ko --verbose build ./cmd/listener
pack-quiet-build-app|yes|pack --quiet build app --path .
skaffold-default-repo-r|yes|skaffold --default-repo=r build
img-debug-build-f|yes|img --debug build -f docker/Dockerfile .
docker-build-f-docker-4|yes|docker "build" -f docker/Dockerfile .
finch-build-f-docker|yes|finch build -f docker/Dockerfile .
gradlew-jibdockerbuild|yes|./gradlew jibDockerBuild
df-h-then-docker|yes|df -h\ndocker buildx build --load -f docker/Dockerfile .
docker-version-then-docker|yes|docker --version\ndocker buildx build --load -f docker/Dockerfile .
sha256sum-check-sums-txt|yes|sha256sum --check sums.txt\ndocker build -f docker/Dockerfile .
kubectl-apply-dry-run|yes|kubectl apply --dry-run=client -f k8s/\ndocker build -f docker/Dockerfile .
helm-template-help-then|yes|helm template --help\ndocker build -f docker/Dockerfile .
docker-buildx-bake-print|yes|docker buildx bake --print\ndocker buildx build --load -f docker/Dockerfile .
docker-build-f-docker-5|yes|docker build -f docker/Dockerfile . && df -h
timeout-900-docker-build|yes|timeout 900 docker build -f docker/Dockerfile .
time-docker-build-f|yes|time docker build -f docker/Dockerfile .
nice-n-10-docker|yes|nice -n 10 docker build -f docker/Dockerfile .
exec-docker-build-f|yes|exec docker build -f docker/Dockerfile .
sudo-e-docker-build|yes|sudo -E docker build -f docker/Dockerfile .
command-docker-build-f|yes|command docker build -f docker/Dockerfile .
env-foo-1-docker|yes|env FOO=1 docker build -f docker/Dockerfile .
usr-bin-docker-build|yes|/usr/bin/docker build -f docker/Dockerfile .
if-docker-build-f|yes|if ! docker build -f docker/Dockerfile .; then exit 1; fi
for-t-in-a|yes|for t in a b; do docker build -f docker/Dockerfile . ; done
until-docker-build-f|yes|until docker build -f docker/Dockerfile .; do sleep 1; done
docker-build-f-docker-6|yes|{ docker build -f docker/Dockerfile . ; }
sh-euc-docker-build|yes|sh -euc "docker build -f docker/Dockerfile ."
sleep-5-then-docker|yes|sleep 5\ndocker build -f docker/Dockerfile .
echo-run-docker-build|yes|echo run docker build now
docker-compose-up-d|yes|docker compose up -d\n# we pass --no-build in CI
docker-compose-f-x|yes|docker compose -f x.yml run --rm --build app
docker-then-buildx-build|yes|docker \\\n  buildx build --load -f docker/Dockerfile .
docker-buildx-build-load-3|yes|docker buildx build --load -f docker/Dockerfile . # --help
podman-compose-up|yes|podman-compose up
docker-debug-build-f|yes|docker --debug build -f docker/Dockerfile .
docker-d-buildx-build|yes|docker -D buildx build --load -f docker/Dockerfile .
buildctl-addr-tcp-h|yes|buildctl --addr tcp://h:1234 --debug build --frontend dockerfile.v0
docker-context-ci-compose|yes|docker --context ci compose build
docker-h-ssh-builder|yes|docker -H ssh://builder compose build
podman-log-level-debug|yes|podman --log-level debug compose build
nerdctl-namespace-k8s-io|yes|nerdctl --namespace k8s.io compose build
docker-context-ci-compose-2|yes|docker --context ci compose run --build app true
docker-context-ci-compose-3|yes|docker --context ci compose up -d --build
docker-buildx-build-call|yes|docker buildx build --call build --load -f docker/Dockerfile .
docker-context-ci-compose-4|yes|docker --context ci compose up -d
docker-config-cat-f|yes|docker --config "$(cat f | head -1)" build -t x .
docker-build-build-arg|yes|docker build --build-arg NODE_VERSION=$(node --version | tr -d v) -f docker/Dockerfile .
docker-build-build-arg-2|yes|docker build --build-arg BUN_VERSION="$(bun --version | cut -d. -f1-2)" -f docker/Dockerfile .
docker-buildx-build-f-2|yes|docker "buildx" build -f docker/Dockerfile .
docker-image-build-f-2|yes|docker "image" build -f docker/Dockerfile .
podman-url-build-example|yes|podman --url build.example:8888 build -f docker/Dockerfile .
docker-compose-f-build|yes|docker compose -f build-compose.yml up -d
docker-compose-p-run|yes|docker compose -p run-tests up -d
docker-compose-profile-up|yes|docker compose --profile up-stack up -d
docker-compose-project-directory|yes|docker compose --project-directory=${{ env.COMPOSE_DIR }} -f x.yml up -d
docker-build-f-docker-7|yes|docker build -f docker/Dockerfile .\ndocker buildx bake --load listener
docker-compose-up-dry|yes|docker compose up --dry-run
docker-container-commit-c|yes|docker container commit c probe
podman-container-commit-c|yes|podman container commit c probe
earthly-docker-2|yes|earthly ./+docker
earthly-push-docker|yes|earthly --push ./+docker
earthly-github-com-o|yes|earthly github.com/o/r+test
docker-buildx-build-check|yes|docker buildx build --check=false --load -f docker/Dockerfile .
docker-compose-f-x-2|yes|docker compose -f x.yml run app true
docker-compose-f-x-3|yes|docker compose -f x.yml watch
docker-compose-f-x-4|yes|docker compose -f x.yml up -d -e X=--no-build
BUILDS
run_check "$root"
prefix='::error file=.github/workflows/image.yaml::.github/workflows/image.yaml: Build '
while IFS= read -r line; do
  [[ $line == "$prefix"* ]] || continue
  diagnostic=${line#"$prefix"}
  label=${diagnostic%% *}
  build_diagnostics[$label]=$diagnostic
done <<< "$out"
for label in "${build_labels[@]}"; do
  diagnostic=${build_diagnostics[$label]-}
  check "build shape $label is refused" "$([[ $status == 1 && -n $diagnostic ]] && echo true || echo false)"
  check "  and names the step" "$(contains "$diagnostic" "^$label builds an image in a run step")"
  check "  and prints the whole command" "$(contains "$diagnostic" "builds an image in a run step ('")"
  if [ "${build_kinds[$label]}" = "yes" ]; then
    check "  and the list is not offered for a certain build" "$(contains "$diagnostic" "This shape cannot be listed in NOT_A_BUILD_STEPS")"
  else
    check "  and the last remedy asks for an id and an entry" "$(contains "$diagnostic" "give the step an \`id:\` and add")"
  fi
done

# The continuation form cannot go in the table: its body spans two lines.
root=$(fixture build-continuation)
run_step "$root" 'docker \
  buildx build --load -f docker/Dockerfile .'
run_check "$root"
check "build shape continuation is refused" "$(is "$status" 1)"
check "  and names the step" "$(contains "$out" "Build builds an image in a run step")"
