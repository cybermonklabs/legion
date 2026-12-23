#!/usr/bin/env bash
set -euo pipefail

config="${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the job}/bazel-downloader.cfg"
case "$config" in
  /*) ;;
  *)
    echo "home-rc: RUNNER_TEMP must be an absolute path, not $RUNNER_TEMP" >&2
    exit 1
    ;;
esac

cat > "$config" << 'CFG'
rewrite (github\.com/bazelbuild/rules_jvm_external/releases/download/6\.3/rules_jvm_external-6\.3\.tar\.gz) mirror.bazel.build/$1
rewrite (github\.com/bazelbuild/rules_jvm_external/releases/download/6\.3/rules_jvm_external-6\.3\.tar\.gz) $1
CFG

{
  echo "common --repository_cache=/tmp/legion-bazel/repository-cache"
  echo "common --downloader_config=$config"
  echo "common --jobs=64"
} > "$HOME/.bazelrc"
echo "$config"
