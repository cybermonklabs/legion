#!/usr/bin/env bash
# start.sh <image>: starts the leg's userland container, one container of <image> that every
# Bazel command of the leg then runs in (bin/bazel, run.sh), and adds to $GITHUB_ENV:
#   LEGION_USERLAND          the container's name, which run.sh and bin/bazel run in;
#   LEGION_USERLAND_IMAGE    <image>, by digest;
#   LEGION_USERLAND_OPTIONS  the options the container runs with, the mounts among them.
# .github/scripts/ci-leg.sh's service step keys every test of the leg by the last two, as it keys a
# test-browser leg's by its job container (.github/ci-notes/ci-caches.md#the-host-userland).
#
# The container takes only the image's root filesystem: the programs and libraries a test runs and
# loads. It shares everything else with the runner, at the same paths, so the leg's other steps,
# which stay on the runner, and its tests see one machine: the network (the job's services and
# bazel-remote on localhost, the test Docker's published ports), the processes, the IPC namespace
# and /dev/shm, the cgroups (the test Docker's rules and the cgroup a requires-docker test joins),
# /run (the job Docker's socket, systemd's and D-Bus's, which `systemd-run --scope` reaches), /tmp
# (the Bazel repository cache), the runner's home (Bazel's output base, ~/.bazelrc, the Go caches,
# jj and bun), $RUNNER_TEMP and $GITHUB_WORKSPACE, and the tool cache setup-go installs into. It
# runs as the runner's user, in the group of /var/run/docker.sock, and privileged, as the runner's
# user is root through sudo: linux-sandbox and the requires-userns tests make user namespaces, the
# prepush recorder traces with ptrace, and a requires-docker test writes cgroup.procs.
#
# It prints the pull's and the start's seconds and the image's size, which the leg's setup time
# holds. It fails where no container can start, or where the image has no user for the runner's
# uid (a test's whoami and initdb need one), and never leaves a leg to run its tests on the runner.
#
# start.sh --pull <image> starts the pull alone, in the background, and returns: a leg runs it in
# its first steps, so the pull overlaps the leg's cache restores and installs, and the start then
# waits for what is left of it.
set -euo pipefail

pull_only=false
if [ "${1:-}" = --pull ]; then
  pull_only=true
  shift
fi
image=${1:?usage: start.sh [--pull] <image by digest>}
case $image in
  *@sha256:*) ;;
  *) echo "host-userland: $image names no digest" >&2; exit 2 ;;
esac
: "${GITHUB_ENV:?GITHUB_ENV must name the environment file of the job}"
name=legion-userland
pulling=${RUNNER_TEMP:-/tmp}/host-userland-pull

if [ "$pull_only" = true ]; then
  mkdir -p "$pulling"
  date +%s%N > "$pulling/started"
  nohup docker pull --quiet "$image" > "$pulling/log" 2>&1 &
  echo "$!" > "$pulling/pid"
  echo "host-userland: pulling $image in the background (pid $!)"
  exit 0
fi

# The directories shared at their own paths, each named once: one below another is in it already.
shared=()
share() {
  local dir=$1 held
  [ -n "$dir" ] && [ -d "$dir" ] || return 0
  dir=$(cd -- "$dir" && pwd -P)
  for held in "${shared[@]}"; do
    case $dir/ in "$held"/*) return 0 ;; esac
  done
  shared+=("$dir")
}
for dir in "$HOME" "${RUNNER_TEMP:-}" "${GITHUB_WORKSPACE:-}" "${RUNNER_TOOL_CACHE:-}" /tmp /run; do
  share "$dir"
done

options=(--privileged --network host --pid host --ipc host --cgroupns host
  --user "$(id -u):$(id -g)")
if [ -S /var/run/docker.sock ]; then
  options+=(--group-add "$(stat -c %g /var/run/docker.sock)")
fi
for dir in "${shared[@]}"; do
  options+=(--volume "$dir:$dir")
done

started=$(date +%s%N)
background=
if [ -s "$pulling/pid" ]; then
  # The background pull is no child of this step's shell, so its end is watched, not waited on.
  while kill -0 "$(cat "$pulling/pid")" 2> /dev/null; do sleep 0.2; done
  background=" (a background pull started $(((started - $(cat "$pulling/started")) / 1000000)) ms before this step: $(tr '\n' ' ' < "$pulling/log"))"
fi
docker pull --quiet "$image" > /dev/null
pulled=$(date +%s%N)
docker run --detach --name "$name" "${options[@]}" --workdir "${GITHUB_WORKSPACE:-$HOME}" \
  --entrypoint sleep "$image" infinity > /dev/null
user=$(docker exec "$name" id -un 2> /dev/null) ||
  { echo "host-userland: $image has no user for uid $(id -u), the runner's" >&2; exit 1; }
ran=$(date +%s%N)
size=$(docker image inspect --format '{{.Size}}' "$image")
{
  printf 'LEGION_USERLAND=%s\n' "$name"
  printf 'LEGION_USERLAND_IMAGE=%s\n' "$image"
  printf 'LEGION_USERLAND_OPTIONS=%s\n' "${options[*]}"
} >> "$GITHUB_ENV"
printf 'host-userland: pulled %s (%s bytes unpacked) in %d ms%s; started %s as %s in %d ms\n' \
  "$image" "$size" $(((pulled - started) / 1000000)) "$background" "$name" "$user" $(((ran - pulled) / 1000000))
printf 'host-userland: shares %s\n' "${shared[*]}"
