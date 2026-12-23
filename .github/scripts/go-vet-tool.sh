#!/usr/bin/env bash
# The -vettool of the darwin vets (bazel/go/defs.bzl, go_vet_darwin), of the code-rule vet
# (go_code_rules_vet), of packages/envoy/scripts/code-rules-vet.sh and of the ci-caches.yaml fills
# that build their caches: the binary GO_VET_TOOL names (cmd/vet, or packages/envoy's
# cmd/code-rules), except that its -flags answer leaves out -tags and, when GO_VET_TOOL_INPUTS is
# set, its -V=full answer ends with that value.
#
# cmd/vet, like every multichecker, declares a -tags flag that has no effect (golang.org/x/tools,
# go/analysis/internal/analysisflags/flags.go: "no effect (deprecated)"). go vet passes each flag
# the tool declares to the tool (cmd/go/internal/vet/vetflag.go, toolFlags), and puts the flags it
# passes into the cache key of the vet of every package, the standard library and each dependency
# included (cmd/go/internal/work/exec.go, the "vetflags" line of vet). So a vet with -tags=<set>
# missed every result cached under another set: each of a module's tag sets analyzed every package
# again, and a change that added a build tag to the module missed every vet result its base had
# cached.
#
# Without -tags in the answer, go vet reads -tags as a build flag alone: it still decides which
# files each package compiles, and a package's vet key still holds its compile (files and
# dependencies) and the facts of the packages it imports, so a package that two sets build alike
# is vetted once.
set -euo pipefail
: "${GO_VET_TOOL:?go-vet-tool.sh: set GO_VET_TOOL to the vet go vet runs: \$(go env GOTOOLDIR)/vet, or a build of packages/envoy/cmd/code-rules}"
if [ "$#" -eq 1 ] && [ "$1" = -flags ]; then
  "$GO_VET_TOOL" -flags | python3 -c '
import json, sys
print(json.dumps([flag for flag in json.load(sys.stdin) if flag["Name"] != "tags"]))'
elif [ "$#" -eq 1 ] && [ "$1" = -V=full ] && [ -n "${GO_VET_TOOL_INPUTS:-}" ]; then
  # Keep the multichecker's content ID and add the inputs Go cannot see in the package's compile.
  version=$("$GO_VET_TOOL" -V=full)
  printf '%s-%s\n' "$version" "$GO_VET_TOOL_INPUTS"
else
  exec "$GO_VET_TOOL" "$@"
fi
