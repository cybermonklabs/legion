#!/usr/bin/env bash
# The -vettool of the code-rule vet (bazel/go/defs.bzl, go_code_rules_vet): the binary
# GO_VET_TOOL names, packages/envoy's cmd/code-rules, except that its -flags answer leaves out
# -tags.
#
# cmd/code-rules, like every multichecker, declares a -tags flag that has no effect (golang.org/x/tools,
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
else
  exec "$GO_VET_TOOL" "$@"
fi
