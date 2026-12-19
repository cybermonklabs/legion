#!/usr/bin/env bash
# undeclared-tool-stubs.sh DIR: writes into DIR, which bazel/rc/ci-test-env.bazelrc's `test:ci`
# PATH names first, a refusing program for each name of undeclared-tools.txt beside this script: the
# names declared tools of bazel/tools/defs.bzl answer to, jq's aside, and the runner programs no
# cacheable test may run. Each prints which tool to declare, or that none provides it, and exits
# 127. A cacheable test that runs one of those names without declaring the tool reaches this
# refusal instead of the runner image's own copy (the image's node, gh, yq, go, tar, psql...); a
# declared tool is earlier still on PATH (bazel/tools/with-tools.sh puts it first), so it answers
# its name. jq is the Ubuntu 24.04 archive's, a program of the platform as bash and python3 are,
# whose bytes the platform identity keys (platform-identity.sh); the jq tool is for a test that
# needs the pinned release.
# The refusals are one compiled program, copied under each name, not scripts: a test that looks
# for the real gh past the scripts on PATH (internal/daemon's RefuseScriptGH) finds the refusal.
# A test leg of a host class (test-arm64, test-x86_64) runs this before its tests; an external
# test that names no services, and a service owner that sets outside_sandbox, inherit the job's
# PATH, which does not hold DIR.
#
# Exits 2 for a usage error, a DIR it cannot write, or a program it cannot build.
set -euo pipefail

dir=${1:?usage: undeclared-tool-stubs.sh DIR}
names=$(dirname -- "${BASH_SOURCE[0]}")/undeclared-tools.txt
mkdir -p "$dir" || { echo "undeclared-tool-stubs: cannot make $dir" >&2; exit 2; }
build=$(mktemp -d)
trap 'rm -rf -- "$build"' EXIT
{
  echo '#include <stdio.h>'
  echo '#include <string.h>'
  echo 'static const char *const names[][2] = {'
  grep -v -E '^(#|$)' "$names" | while read -r name tool; do printf '  {"%s", "%s"},\n' "$name" "$tool"; done
  echo '};'
  cat <<'C'
int main(int argc, char **argv) {
  const char *name = argc > 0 ? argv[0] : "";
  const char *slash = strrchr(name, '/');
  if (slash) name = slash + 1;
  const char *tool = "?";
  for (size_t i = 0; i < sizeof names / sizeof names[0]; i++)
    if (strcmp(names[i][0], name) == 0) tool = names[i][1];
  if (strcmp(tool, "-") == 0)
    fprintf(stderr, "%s: this test runs %s, which no declared tool of bazel/tools/defs.bzl provides, so "
                    "a cacheable test may not run it: the runner's own %s is in no test's key.\n",
            name, name, name);
  else
    fprintf(stderr, "%s: this test runs %s without declaring it. Name the %s tool in the target's tools "
                    "(bazel/tools/defs.bzl): the runner's own %s is in no test's key.\n",
            name, name, tool, name);
  return 127;
}
C
} > "$build/refuse.c"
cc -O2 -s -o "$build/refuse" "$build/refuse.c" || { echo "undeclared-tool-stubs: cc could not build the refusal" >&2; exit 2; }
count=0
while read -r name _; do
  cp "$build/refuse" "$dir/$name"
  count=$((count + 1))
done < <(grep -v -E '^(#|$)' "$names")
echo "undeclared-tool-stubs: $count refusing programs in $dir"
