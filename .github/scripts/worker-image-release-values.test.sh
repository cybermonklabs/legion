#!/usr/bin/env bash
# worker-image-release-values.test.sh - Runs the step of worker-image.yaml's build job that tests
# and builds the release image (id `release`), its own `run:` text read out of the workflow, with a
# stand-in `bazel` first on PATH that records every command it is given, and holds those commands
# to what decides the image a release ships and the path of its release check:
#
#   - `bazel test` of //packages/daemon/image:probes_test and //packages/daemon/image:tar_control_test
#     passes --test_env=LEGION_RELEASE_BUILD=true, which reaches the probes' release-revision check
#     through the probe runner's passthrough;
#   - `bazel build` of //packages/daemon/image:image runs, and the step writes its OCI layout's
#     oci-layout, index.json and blobs into the archive it hands on;
#   - each of the two passes --stamp and
#     --workspace_status_command=packages/daemon/image/status/status-release.sh, the worker's
#     release status, which stamps the release's commit, contract order and version label, and
#     neither passes --nostamp, another --stamp value or another status command;
#   - each passes --jobs=4, --local_resources=cpu=4 and --local_resources=memory=8192 and runs under
#     the startup option --host_jvm_args=-Xmx3g, the bounds the release build was measured within;
#   - each passes --lockfile_mode=error and no other lockfile mode, so a MODULE.bazel.lock the
#     build would rewrite fails the release as it fails CI.
#
# Its planted cases run the same step from a copy of the workflow with one value changed, and each
# must be refused naming that value: status-ci.sh as the status command, no --stamp, no
# LEGION_RELEASE_BUILD, no memory bound, and no --lockfile_mode=error.
#
# It also runs the push job's step of id `push` the same way, with a stand-in skopeo and a
# stand-in docker, for the rule that decides whether a push moves the commit's sha- tag: a release
# (a run the build job's release_version names) writes the tag to the digest it pushed without
# reading it; any other run reads the tag first, writes it where the registry holds none, leaves
# it where it already names that digest, and keeps it where it names another, warning with both
# digests and exiting 0.
#
# Run from anywhere: bash .github/scripts/worker-image-release-values.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly workflow="${script_dir}/../workflows/worker-image.yaml"
scratch=$(mktemp -d "${TMPDIR:-/tmp}/worker-image-release-values-test.XXXXXX")
readonly scratch
trap 'rm -rf -- "$scratch"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The stand-in bazel records each command, every word of it, as one JSON line. It answers the
# step's cquery of the image's files with the layout's path under the execution root and its
# `info execution_root` with that root, and every other command with exit 0.
readonly layout_path=bazel-out/k8-fastbuild/bin/packages/daemon/image/image
mkdir -p "$scratch/bin"
cat > "$scratch/bin/bazel" <<SH
#!/usr/bin/env bash
python3 -c 'import json, sys; print(json.dumps(sys.argv[1:]))' "\$@" >> "\$BAZEL_LOG"
for word in "\$@"; do
  case \$word in
    cquery) echo "$layout_path"; exit 0 ;;
    info) echo "\$EXECUTION_ROOT"; exit 0 ;;
  esac
done
SH
chmod +x "$scratch/bin/bazel"

# step_of <workflow> <job> <id>: prints the `run:` text of the job's one step of that id, or exits
# 1 naming how many such steps the job holds.
step_of() {
  python3 - "$@" <<'PY'
import sys
import yaml

path, job, step_id = sys.argv[1:]
steps = [s for s in yaml.safe_load(open(path))["jobs"][job]["steps"] if s.get("id") == step_id]
if len(steps) != 1:
    sys.exit(f"worker-image.yaml's {job} job holds {len(steps)} steps of id {step_id}, not one")
print(steps[0]["run"])
PY
}

# run_step <name> <workflow>: runs the build job's step of id release from <workflow> in a scratch
# directory, as a publishing run runs it, under the shell GitHub runs a `run:` step in, and leaves
# its exit status in $status, its output in $output and the commands the stand-in recorded in
# <scratch>/<name>/bazel.log.
run_step() {
  local dir="$scratch/$1"
  mkdir -p "$dir/execroot/$layout_path/blobs/sha256"
  printf '{"imageLayoutVersion": "1.0.0"}\n' > "$dir/execroot/$layout_path/oci-layout"
  printf '{"schemaVersion": 2, "manifests": []}\n' > "$dir/execroot/$layout_path/index.json"
  printf 'blob\n' > "$dir/execroot/$layout_path/blobs/sha256/0"
  : > "$dir/bazel.log"
  status=0
  step_of "$2" build release > "$dir/step.sh" || status=$?
  if [[ $status -ne 0 ]]; then
    output="the step could not be read"
    return
  fi
  output=$(cd "$dir" && PATH="$scratch/bin:$PATH" BAZEL_LOG="$dir/bazel.log" \
    EXECUTION_ROOT="$dir/execroot" PUBLISH=true ARCHIVE="$dir/worker-image.oci.tar" \
    RUNNER_TEMP="$dir" GITHUB_OUTPUT="$dir/output" \
    bash --noprofile --norc -eo pipefail "$dir/step.sh" 2>&1) || status=$?
}

# The push step's stand-ins, each recording its commands as JSON lines. skopeo answers `inspect
# --raw` of any reference with one manifest, whose sha256 is the digest the build job recorded, so
# the step's read-backs match, and every other command with exit 0. docker answers `buildx
# imagetools inspect` of the tag as TAG_STATE says: `absent`, with buildx's own last line for a tag
# the registry does not hold, or the digest the tag names.
readonly manifest='{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}'
hex=$(printf '%s' "$manifest" | sha256sum | cut -d' ' -f1)
other=sha256:$(printf 'another build of the commit' | sha256sum | cut -d' ' -f1)
readonly hex other
readonly image=ghcr.io/example/legion-worker
readonly built_sha=0123456789abcdef0123456789abcdef01234567
readonly tag="$image:sha-${built_sha::12}"
cat > "$scratch/bin/skopeo" <<'SH'
#!/usr/bin/env bash
python3 -c 'import json, sys; print(json.dumps(sys.argv[1:]))' "$@" >> "$SKOPEO_LOG"
if [ "$1" = inspect ]; then
  printf '%s' "$MANIFEST"
fi
SH
cat > "$scratch/bin/docker" <<'SH'
#!/usr/bin/env bash
python3 -c 'import json, sys; print(json.dumps(sys.argv[1:]))' "$@" >> "$DOCKER_LOG"
if [ "$TAG_STATE" = absent ]; then
  echo "ERROR: ${!#}: not found" >&2
  exit 1
fi
echo "$TAG_STATE"
SH
chmod +x "$scratch/bin/skopeo" "$scratch/bin/docker"

# run_push <name> <release version> <tag state>: runs the push job's step of id push from the
# workflow, with the build job's digest recorded and its archive downloaded, as a push job runs it,
# and leaves its exit status in $status, its output in $output and the stand-ins' records in
# <scratch>/<name>/{skopeo,docker}.log.
run_push() {
  local dir="$scratch/$1"
  mkdir -p "$dir/digests" "$dir/oci"
  touch "$dir/digests/$hex" "$dir/oci/worker-image.oci.tar"
  : > "$dir/skopeo.log"
  : > "$dir/docker.log"
  : > "$dir/output"
  status=0
  step_of "$workflow" push push > "$dir/step.sh" || status=$?
  if [[ $status -ne 0 ]]; then
    output="the step could not be read"
    return
  fi
  output=$(cd "$dir" && PATH="$scratch/bin:$PATH" SKOPEO_LOG="$dir/skopeo.log" \
    DOCKER_LOG="$dir/docker.log" MANIFEST="$manifest" TAG_STATE="$3" IMAGE="$image" \
    BUILT_SHA="$built_sha" RELEASE_VERSION="$2" ARCHIVE="$dir/oci/worker-image.oci.tar" \
    RUNNER_TEMP="$dir" GITHUB_OUTPUT="$dir/output" GITHUB_STEP_SUMMARY="$dir/summary" \
    bash --noprofile --norc -eo pipefail "$dir/step.sh" 2>&1) || status=$?
}

# copies_to <name> <destination>: how many `skopeo copy` commands of run <name> wrote <destination>.
copies_to() {
  python3 - "$scratch/$1/skopeo.log" "$2" <<'PY'
import json
import sys

print(sum(1 for line in open(sys.argv[1]) if (words := json.loads(line))[:1] == ["copy"] and words[-1] == sys.argv[2]))
PY
}

# refusals <name>: prints one line for each value the commands of run <name> miss or contradict,
# and nothing when they hold every value above.
refusals() {
  python3 - "$scratch/$1/bazel.log" <<'PY'
import json
import sys

STATUS = "--workspace_status_command=packages/daemon/image/status/status-release.sh"
BOUNDS = ["--jobs=4", "--local_resources=cpu=4", "--local_resources=memory=8192"]
STARTUP = "--host_jvm_args=-Xmx3g"
LOCKFILE = "--lockfile_mode=error"
TESTS = ["//packages/daemon/image:probes_test", "//packages/daemon/image:tar_control_test"]
IMAGE = "//packages/daemon/image:image"

calls = []
for line in open(sys.argv[1]):
    words = json.loads(line)
    at = next((i for i, word in enumerate(words) if not word.startswith("-")), len(words))
    calls.append((words[:at], words[at] if at < len(words) else "", words[at + 1:]))

found = []
tests = [call for call in calls if call[1] == "test" and all(label in call[2] for label in TESTS)]
builds = [call for call in calls if call[1] == "build" and IMAGE in call[2]]
if not tests:
    found.append(f"no `bazel test` of {' and '.join(TESTS)}")
if not builds:
    found.append(f"no `bazel build` of {IMAGE}")
for startup, command, args in tests:
    if "--test_env=LEGION_RELEASE_BUILD=true" not in args:
        found.append("`bazel test` passes no --test_env=LEGION_RELEASE_BUILD=true")
for startup, command, args in tests + builds:
    if "--stamp" not in args:
        found.append(f"`bazel {command}` passes no --stamp")
    for arg in args:
        if arg == "--nostamp" or (arg.startswith("--stamp=") and arg != "--stamp=true"):
            found.append(f"`bazel {command}` passes {arg}")
        if arg.startswith("--workspace_status_command=") and arg != STATUS:
            found.append(f"`bazel {command}` passes {arg}, not {STATUS}")
        if arg.startswith("--lockfile_mode=") and arg != LOCKFILE:
            found.append(f"`bazel {command}` passes {arg}, not {LOCKFILE}")
    if LOCKFILE not in args:
        found.append(f"`bazel {command}` passes no {LOCKFILE}")
    if STATUS not in args:
        found.append(f"`bazel {command}` passes no {STATUS}")
    for bound in BOUNDS:
        if bound not in args:
            found.append(f"`bazel {command}` passes no {bound}")
    if STARTUP not in startup:
        found.append(f"`bazel {command}` runs without the startup option {STARTUP}")
print("\n".join(found))
PY
}

# planted <name> <old> <new>: a copy of the workflow with every <old> replaced by <new>, at least
# one, so a case cannot pass by changing nothing. Prints the copy's path.
planted() {
  python3 - "$workflow" "$scratch/$1.yaml" "$2" "$3" <<'PY'
import sys

source, copy, old, new = sys.argv[1:]
text = open(source).read()
if old not in text:
    sys.exit(f"{source} holds no {old!r} to plant over")
open(copy, "w").write(text.replace(old, new))
PY
  echo "$scratch/$1.yaml"
}

echo "case: worker-image.yaml's release step"
run_step real "$workflow"
check "the step exits 0 ($output)" "$(is "$status" 0)"
found=$(refusals real)
check "its commands hold every value${found:+, but: $found}" "$(is "$found" "")"
listing=$(tar -tf "$scratch/real/worker-image.oci.tar" 2> /dev/null | sort | tr '\n' ' ' || true)
check "its archive holds the layout's oci-layout, index.json and blobs (found: $listing)" \
  "$(is "$listing" "blobs/ blobs/sha256/ blobs/sha256/0 index.json oci-layout ")"

echo "case: status-ci.sh as the release's status command"
run_step status-ci "$(planted status-ci packages/daemon/image/status/status-release.sh packages/daemon/image/status/status-ci.sh)"
check "is refused, naming status-ci.sh" \
  "$(contains "$(refusals status-ci)" 'passes --workspace_status_command=packages/daemon/image/status/status-ci.sh, not')"

echo "case: no --stamp"
run_step no-stamp "$(planted no-stamp '--stamp ' '')"
check "is refused, naming --stamp" "$(contains "$(refusals no-stamp)" 'passes no --stamp$')"

echo "case: no LEGION_RELEASE_BUILD"
run_step no-release-build "$(planted no-release-build ' --test_env=LEGION_RELEASE_BUILD=true' '')"
check "is refused, naming LEGION_RELEASE_BUILD" \
  "$(contains "$(refusals no-release-build)" 'passes no --test_env=LEGION_RELEASE_BUILD=true')"

echo "case: no memory bound"
run_step no-memory "$(planted no-memory ' --local_resources=memory=8192' '')"
check "is refused, naming the memory bound" \
  "$(contains "$(refusals no-memory)" 'passes no --local_resources=memory=8192')"

echo "case: no --lockfile_mode=error"
run_step no-lockfile "$(planted no-lockfile ' --lockfile_mode=error' '')"
check "is refused, naming the lockfile mode" \
  "$(contains "$(refusals no-lockfile)" 'passes no --lockfile_mode=error')"

# Each push case pushes the archive by its digest first; the cases differ in what the step does
# with the commit's tag after that.
echo "case: a push that is no release, where the registry holds no tag of the commit"
run_push absent "" absent
check "the step exits 0 ($output)" "$(is "$status" 0)"
check "pushes the archive by its digest" "$(is "$(copies_to absent "docker://$image@sha256:$hex")" 1)"
check "reads the tag before it writes it" "$(contains "$(cat "$scratch/absent/docker.log")" "\"$tag\"")"
check "writes the tag" "$(is "$(copies_to absent "docker://$tag")" 1)"
check "prints no ::warning:: line" "$(is "$(contains "$output" '^::warning::')" false)"
check "hands on the pushed digest and its reference" \
  "$(is "$(cat "$scratch/absent/output")" "digest=sha256:$hex"$'\n'"ref=$image@sha256:$hex")"

echo "case: a push that is no release, where the tag already names the digest it pushed"
run_push same "" "sha256:$hex"
check "the step exits 0 ($output)" "$(is "$status" 0)"
check "leaves the tag" "$(is "$(copies_to same "docker://$tag")" 0)"
check "prints no ::warning:: line" "$(is "$(contains "$output" '^::warning::')" false)"

echo "case: a push that is no release, where the tag names another digest"
run_push other "" "$other"
check "the step exits 0 ($output)" "$(is "$status" 0)"
check "keeps the tag" "$(is "$(copies_to other "docker://$tag")" 0)"
check "prints one ::warning:: line naming both digests" \
  "$(is "$(grep '^::warning::' <<<"$output" | grep -F -- "$other" | grep -cF -- "sha256:$hex" || true)" 1)"
check "still hands on the pushed digest" "$(contains "$(cat "$scratch/other/output")" "^digest=sha256:$hex\$")"

echo "case: a release push, where the tag names another digest"
run_push release 1.2.3 "$other"
check "the step exits 0 ($output)" "$(is "$status" 0)"
check "moves the tag to the digest it pushed" "$(is "$(copies_to release "docker://$tag")" 1)"
check "reads no tag first, so no failed read can fail a release" "$(is "$(cat "$scratch/release/docker.log")" "")"
check "prints no ::warning:: line" "$(is "$(contains "$output" '^::warning::')" false)"

summary "worker-image.yaml's release values"
