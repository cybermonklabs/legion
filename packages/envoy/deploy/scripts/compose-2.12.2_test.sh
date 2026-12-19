# shellcheck shell=bash
# Sourced by autodeploy_test.sh and up-dispatch_test.sh: Docker Compose 2.12.2, the oldest release
# the deploy scripts are held to, the release binary DOCKER_COMPOSE_2_12_2 names: the
# docker_compose_2_12_2 tool of bazel/tools/defs.bzl, which .github/ci-tools.yaml's
# docker-compose-2.12.2 rows pin, so no run downloads it or asks a Docker daemon for it.

# take_compose_2_12 DEST links that binary at DEST, and fails, naming the step, where the variable
# names no executable or DEST does not answer 2.12.2.
take_compose_2_12() {
  local dest=$1
  if [[ ! -x "${DOCKER_COMPOSE_2_12_2:-}" ]]; then
    printf 'DOCKER_COMPOSE_2_12_2 names no executable (%s): the target names the docker_compose_2_12_2 tool\n' \
      "${DOCKER_COMPOSE_2_12_2:-unset}" >&2
    return 1
  fi
  ln -s "$DOCKER_COMPOSE_2_12_2" "$dest" || return 1
  if [[ "$("$dest" version --short)" != 2.12.2 ]]; then
    printf 'the Compose DOCKER_COMPOSE_2_12_2 names does not answer 2.12.2\n' >&2
    return 1
  fi
}
