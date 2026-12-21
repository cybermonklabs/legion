#!/usr/bin/env bash
# bazel/images/build-offline.sh: build a Dockerfile in a requires-docker test's Docker
# (bazel/sh/defs.bzl) from the images the test loaded and the files it declares, so the build's
# result, and so the test's, depends on its inputs alone. CI's test Docker cannot pull and its
# containers reach no address outside its own networks (.github/actions/setup-bazel/test-docker.sh),
# so a build step that reads a registry, a module proxy or a package mirror fails there; this
# script makes the two reads a build of this repository's Dockerfiles needs come from inputs:
#
# - Each FROM of the Dockerfile that names ghcr.io/cybermonklabs/legion/ci@sha256:<digest> is built
#   from the loaded image whose tag, one of LEGION_BUILD_BASE_TAGS, is a tag of that repository
#   ending in -<the digest's first eight hex>: the tag bazel/images/tags.bzl gives the loader of
#   the row of that digest, whose oci.pull fetches those bytes (.github/scripts/check-ci-images.sh
#   holds the three to one row). It is passed as `--build-context <reference>=docker-image://<tag>`,
#   which BuildKit reads in place of the reference, since Docker pulls a reference by digest that
#   `docker load` gave it no record of. A FROM naming any other image fails before docker runs,
#   naming the line; one naming a stage of the file or scratch names no image.
# - A `--build-context <name>=<source>` whose source names ${TEST_SRCDIR} or another variable of
#   the test's environment, written ${NAME}, is read with that variable's value (Bazel writes such
#   an argument with no expansion), and a tree that holds links (a runfiles tree of a declared
#   module tree) is copied to a tree of real files first, since BuildKit sends a link as a link.
#
# Then it runs `docker buildx build --load --provenance=false --tag <tag>`, with those contexts and
# its own arguments, from the working directory: a test's harness copy of its runfiles
# (bazel/sh/harness.sh), which holds the files the test declares, each a real file.
#
# Usage: bazel/images/build-offline.sh --tag <tag> <docker buildx build argument>... <context>
# The arguments name the Dockerfile with --file or -f. The image stays in Docker under <tag>: the
# caller removes it.
# Exit: docker's status; 1, naming the cause, when a FROM names no loaded image, a context names an
# unset variable or no directory, or the Dockerfile is missing; 2 a usage error.
# bazel/images/build-offline.test.sh tests it.
set -euo pipefail
# A failure inside $(...) (expand, context) stops that substitution, and the assignment that reads
# it stops the script.
shopt -s inherit_errexit

name=build-offline.sh
usage="usage: $name --tag <tag> <docker buildx build argument>... <context>"
fail() {
  echo "$name: $*" >&2
  exit 1
}
[ "$#" -ge 3 ] && [ "$1" = --tag ] && [ -n "$2" ] || {
  echo "$usage" >&2
  exit 2
}
tag=$2
shift 2

registry=ghcr.io/cybermonklabs/legion/ci
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/build-offline.XXXXXXXX")
trap 'rm -rf "$scratch"' EXIT

# expand <value>: the value with each ${NAME} replaced by that variable's value.
expand() {
  local value=$1 out= variable
  while [[ $value =~ ^([^$]*)\$\{([A-Za-z_][A-Za-z0-9_]*)\}(.*)$ ]]; do
    variable=${BASH_REMATCH[2]}
    [ -n "${!variable+set}" ] || fail "the build context $1 names \${$variable}, which this test's environment does not set"
    out+=${BASH_REMATCH[1]}${!variable}
    value=${BASH_REMATCH[3]}
  done
  [[ $value != *'$'* ]] || fail "the build context $1 holds a \$ that is no \${NAME} of a variable"
  printf '%s' "$out$value"
}

# context <name>=<source>: the argument with its source expanded and, where it is a tree holding
# links, copied to real files.
context() {
  local argument=$1 context_name source real copy
  context_name=${argument%%=*}
  [ -n "$context_name" ] && [ "$context_name" != "$argument" ] || fail "--build-context $argument is not <name>=<source>"
  source=$(expand "${argument#*=}") || exit 1
  case $source in
    *://*) printf '%s=%s' "$context_name" "$source"; return ;;
  esac
  real=$(realpath -e -- "$source") || fail "the build context $argument names $source, which is no file or directory"
  if [ -d "$real" ] && [ -n "$(find "$real" -type l -print -quit)" ]; then
    copy=$(mktemp -d "$scratch/context.XXXXXXXX")
    cp -RL -- "$real/." "$copy/"
    real=$copy
  fi
  printf '%s=%s' "$context_name" "$real"
}

args=()
value=
dockerfile=
while [ "$#" -gt 0 ]; do
  case $1 in
    --build-context)
      [ "$#" -ge 2 ] || fail "--build-context takes <name>=<source>"
      value=$(context "$2") || exit 1
      args+=(--build-context "$value")
      shift 2
      ;;
    --build-context=*)
      value=$(context "${1#*=}") || exit 1
      args+=(--build-context "$value")
      shift
      ;;
    --file | -f)
      [ "$#" -ge 2 ] || fail "$1 takes the Dockerfile"
      dockerfile=$2
      args+=("$1" "$2")
      shift 2
      ;;
    --file=*)
      dockerfile=${1#*=}
      args+=("$1")
      shift
      ;;
    *)
      args+=("$1")
      shift
      ;;
  esac
done
[ -n "$dockerfile" ] || fail "the arguments name no Dockerfile (--file)"
[ -f "$dockerfile" ] || fail "the Dockerfile $dockerfile is missing from $PWD"

# The stages the file names, then each FROM: a stage or scratch names no image, and an image of
# the package by digest is built from its loaded tag.
read -r -a loaded <<<"${LEGION_BUILD_BASE_TAGS:-}"
stages=" scratch "
bases=()
line_number=0
while IFS= read -r line || [ -n "$line" ]; do
  line_number=$((line_number + 1))
  [[ $line =~ ^[[:space:]]*[Ff][Rr][Oo][Mm][[:space:]]+(--[^[:space:]]+[[:space:]]+)*([^[:space:]]+)([[:space:]]+[Aa][Ss][[:space:]]+([^[:space:]]+))?[[:space:]]*$ ]] || continue
  reference=${BASH_REMATCH[2]}
  stage=${BASH_REMATCH[4]}
  where="$dockerfile:$line_number: FROM $reference"
  if [[ $stages == *" ${reference,,} "* ]]; then
    :
  elif [[ $reference =~ ^${registry//./\\.}@sha256:([0-9a-f]{64})$ ]]; then
    short=${BASH_REMATCH[1]:0:8}
    match=
    for candidate in "${loaded[@]}"; do
      [[ $candidate == "$registry:"*"-$short" ]] && match=$candidate
    done
    [ -n "$match" ] || fail "$where names an image no loader of this test loaded: LEGION_BUILD_BASE_TAGS (${LEGION_BUILD_BASE_TAGS:-empty}) holds no tag of $registry ending in -$short; name the loader of that row in the target's images (bazel/images)"
    docker image inspect "$match" >/dev/null 2>&1 || fail "$where is to be built from $match, which this Docker does not hold: the test's images load it (bazel/tools/with-tools.sh) before the test runs"
    bases+=(--build-context "$reference=docker-image://$match")
  else
    fail "$where names an image this build cannot read: the test's Docker pulls nothing, so a FROM names a stage of the file, scratch, or $registry by digest, whose row's loader the test loads"
  fi
  [ -z "$stage" ] || stages+="${stage,,} "
done <"$dockerfile"

docker buildx build --load --provenance=false --tag "$tag" "${bases[@]}" "${args[@]}"
echo "$name: built $tag from $dockerfile, with ${#bases[@]} base image(s) read from loaded tags ($((${#bases[@]} / 2)) FROM line(s))"
