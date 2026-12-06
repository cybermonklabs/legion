#!/usr/bin/env bash
# What a job of the manual filter-controls workflow (.github/workflows/ci.yaml on its disposable
# branch) runs its controls on, written to $OUT/facts.txt and printed before any control runs: the
# runner, the Go, the Python and its PyYAML, git and, in the router job, Bun; the source commit in
# source/ and the SHA-256 of the source programs the controls run; and, in the a-reads job,
# c458711cf8's roles_test.go, which the old-line copies are made from. It refuses, naming each, a
# runner that is not native linux/arm64, a Go other than the one source/packages/daemon/go.mod
# names, a python3 without PyYAML, a source/ at another commit or with a changed tracked file, a
# c458711cf8 that names another commit or another roles_test.go, and a Bun other than the one
# source/.bun-version names. It writes source/'s `git status --porcelain`, untracked files too, to
# $OUT/source-status-before.txt, which judge.py holds the status after the controls to.
# Usage: facts.sh a-reads|router, with SOURCE_SHA and OUT in the env, and OLD_SHA and OLD_ROLES_BLOB
# for a-reads.
set -uo pipefail
job=$1
src=$GITHUB_WORKSPACE/source
roles=packages/daemon/internal/prompts/roles_test.go
facts=$OUT/facts.txt
problems=()
note() { printf '%s\n' "$*" >> "$facts"; }
: > "$facts"

kernel=$(uname -s)
machine=$(uname -m)
note "job: $job"
note "uname -s, uname -m: $kernel $machine"
note "runner image: ${ImageOS:-unknown} ${ImageVersion:-unknown}"
note "nproc: $(nproc)"
[ "$kernel/$machine" = Linux/aarch64 ] || problems+=("the host is $kernel/$machine, not Linux/aarch64")

want_go=go$(sed -n 's/^go //p' "$src/packages/daemon/go.mod")
if go_bin=$(command -v go); then
  note "go: $go_bin"
  note "go version: $(go version)"
  for name in GOROOT GOVERSION GOOS GOARCH GOHOSTOS GOHOSTARCH CGO_ENABLED GOTOOLCHAIN GOFLAGS GOPROXY GOCACHE GOMODCACHE; do
    note "go env $name: $(go env "$name")"
  done
  note "sha256 of \$(go env GOROOT)/bin/go: $(sha256sum "$(go env GOROOT)/bin/go" | cut -d ' ' -f 1)"
  [ "$(go env GOVERSION)" = "$want_go" ] ||
    problems+=("go is $(go env GOVERSION), not $want_go, which source/packages/daemon/go.mod names")
  [ "$(go env GOHOSTOS)/$(go env GOHOSTARCH)" = linux/arm64 ] ||
    problems+=("go's host is $(go env GOHOSTOS)/$(go env GOHOSTARCH), not linux/arm64")
else
  problems+=("no go is on PATH")
fi

if python=$(command -v python3); then
  note "python3: $python ($(readlink -f "$python"))"
  note "python3 --version: $(python3 --version 2>&1)"
  note "sha256 of $(readlink -f "$python"): $(sha256sum "$(readlink -f "$python")" | cut -d ' ' -f 1)"
  if pyyaml=$(python3 -c 'import yaml; print(yaml.__version__, yaml.__file__)' 2>&1); then
    note "PyYAML: $pyyaml"
  else
    problems+=("python3 cannot import yaml: $pyyaml")
  fi
else
  problems+=("no python3 is on PATH")
fi
note "git --version: $(git --version)"

if [ "$job" = router ]; then
  want_bun=$(tr -d '[:space:]' < "$src/.bun-version")
  if bun_bin=$(command -v bun); then
    revision=$(bun --revision 2>&1)
    note "bun: $bun_bin ($(readlink -f "$bun_bin"))"
    note "bun --revision: $revision"
    note "sha256 of $(readlink -f "$bun_bin"): $(sha256sum "$(readlink -f "$bun_bin")" | cut -d ' ' -f 1)"
    [ "${revision%%+*}" = "$want_bun" ] || problems+=("bun is $revision, not $want_bun, which source/.bun-version names")
  else
    problems+=("no bun is on PATH")
  fi
fi

head=$(git -C "$src" rev-parse HEAD 2>&1)
note "source/ HEAD: $head"
note "source/ tree: $(git -C "$src" rev-parse 'HEAD^{tree}' 2>&1)"
[ "$head" = "$SOURCE_SHA" ] || problems+=("source/ is at $head, not $SOURCE_SHA")
changed=$(git -C "$src" status --porcelain --untracked-files=no 2>&1)
note "source/ git status --porcelain --untracked-files=no: ${changed:-(nothing)}"
[ -z "$changed" ] || problems+=("source/ has changed tracked files: $(tr '\n' ' ' <<< "$changed")")
git -C "$src" status --porcelain > "$OUT/source-status-before.txt" 2>&1 ||
  problems+=("git status cannot read source/: $(cat "$OUT/source-status-before.txt")")
note "source/ git status --porcelain, untracked files too: $(wc -l < "$OUT/source-status-before.txt") lines (source-status-before.txt)"
note "sha256 of the source programs the controls run:"
(cd "$src" && sha256sum .github/workflows/ci.yaml .github/scripts/check-ci-filters.sh \
  .github/scripts/check-ci-filters.test.sh .github/scripts/ci-filters-generate.sh \
  .github/scripts/ci_filter_coverage.py .github/scripts/ci_filter_sources.py .github/scripts/ci_job_reads.py \
  .github/scripts/workflow_paths.py .github/scripts/check-test-reach.sh .github/scripts/check-test-reach.test.sh \
  .github/scripts/ci-router-outputs.test.sh .github/scripts/ci_router_outputs.py .github/scripts/ci-scope.sh \
  .github/scripts/lane-verdicts.py .github/scripts/test-lib.sh .github/ci-gates/tool-fallback-arm.py "$roles") \
  >> "$facts" 2>&1 || problems+=("a source program the controls run is missing")

if [ "$job" = a-reads ]; then
  old=$(git -C "$src" rev-parse --verify -q 'c458711cf8^{commit}') || old=
  blob=$(git -C "$src" rev-parse --verify -q "c458711cf8:$roles") || blob=
  note "c458711cf8 in source/: ${old:-not there}"
  note "c458711cf8:$roles: blob ${blob:-not there}, sha256 $(git -C "$src" show "c458711cf8:$roles" 2>/dev/null | sha256sum | cut -d ' ' -f 1)"
  note "its //ci:reads lines: $(git -C "$src" show "c458711cf8:$roles" 2>/dev/null | grep -n '^//ci:reads ' | cut -d : -f 1 | tr '\n' ' ')"
  [ "$old" = "$OLD_SHA" ] || problems+=("c458711cf8 names ${old:-no commit} in source/, not $OLD_SHA")
  [ "$blob" = "$OLD_ROLES_BLOB" ] || problems+=("c458711cf8:$roles is ${blob:-no blob}, not $OLD_ROLES_BLOB")
fi

note "sha256 of this job's helpers:"
(cd "$(dirname "$0")" && sha256sum areads-r3.sh arouter-r6.sh aciok-strategy.sh facts.sh judge.py) >> "$facts" 2>&1
note "the scratch scripts the copies come from, by SHA-256: areads-r3.sh 92cdd5906bb939ebe5b3a8af2854f8402b4db2798c2cca1c70c33adcc43ccf2d"
note "  and arouter-r6.sh 971e1918008b15de93cb30f480232018a320c78a5449445fb3205105ad881793, each with its repository path"
note "  made an argument and nothing else changed; aciok-extra.sh ce85db13c06c106125ed66aae9ec66d749fb5793f088cbc2b535c8e902e8083a,"
note "  whose lines 48 to 55 (816b53bee846a9d437bb7ac840c45fdf4b82efb2f1606775d75a11582ba5d77f) aciok-strategy.sh holds unchanged"
for problem in "${problems[@]}"; do note "refused: $problem"; done
cat "$facts"
if [ "${#problems[@]}" -gt 0 ]; then
  printf '::error::%s\n' "${problems[@]}"
  exit 1
fi
