#!/usr/bin/env bash
set -euo pipefail

out=${RUNNER_TEMP:?}/goose-receipt
mkdir -p "$out" "$out/cases"
project=packages/daemon/internal/core/goose
core=packages/daemon/internal/core
entry=$core/lean/entries/proofs/goose.json
label=$(jq -er .target "$entry")
base=$(git rev-parse HEAD)

# Graph-only: use a checked, real earlier ARM archive as an external repository
# override. Leave archive.lock unpinned until its two production builds agree or
# their differences meet the recorded fallback. The cold test has no override.
repo=$(mktemp -d "$RUNNER_TEMP/goose-graph-archive.XXXXXX")
registry=ghcr.io/cybermonklabs/legion/ci
sha=2f04bfae0f1293f6df5bdc88b56291aa0411c794dd5dd055449ee9378d8b87a0
bearer=$(curl -fsS 'https://ghcr.io/token?service=ghcr.io&scope=repository:cybermonklabs/legion/ci:pull' | jq -er .token)
printf 'Authorization: Bearer %s\n' "$bearer" | curl -fsSL -H @- "https://ghcr.io/v2/${registry#ghcr.io/}/blobs/sha256:$sha" -o "$repo/goose.tar.zst"
: > "$repo/REPO.bazel"
unset bearer
printf '%s  %s\n' "$sha" "$repo/goose.tar.zst" | sha256sum --check
printf 'exports_files(["goose.tar.zst"], visibility = ["//visibility:public"])\n' > "$repo/BUILD.bazel"
canonical=$(bazel mod --lockfile_mode=error dump_repo_mapping '' | jq -er .legion_goose_archive)
printf 'common --override_repository=%s=%s\n' "$canonical" "$repo" >> "$HOME/.bazelrc"

bazel query --output=label "kind('source file', deps($label))" > "$out/gate-sources.txt"
python3 - "$out/gate-sources.txt" <<'PY'
from pathlib import Path, PurePosixPath as P
import subprocess
import sys

actual = set()
for row in Path(sys.argv[1]).read_text().splitlines():
    label = row.removeprefix('@@').removeprefix('@')
    if label.startswith('//'):
        package, name = label[2:].split(':', 1)
        actual.add(str(P(package, name)))
core = P('packages/daemon/internal/core')
goose, coresource = core / 'goose', core / 'lean/Cores'
tracked = [P(name) for name in subprocess.check_output(['git', 'ls-files', '-z']).decode().split('\0') if name]
sets = {
    'production Go': [p for p in tracked if p.parent in (core, core / 'daemon', core / 'workflow') and p.suffix == '.go' and not p.name.endswith('_test.go')],
    'Cores Lean': [p for p in tracked if p.is_relative_to(coresource) and p.suffix == '.lean'],
    'translation and generated initialization': [p for p in tracked if p.is_relative_to(goose / 'Legion/Code') or p.is_relative_to(goose / 'Legion/GeneratedProof')],
    'proofs and statements': [p for p in tracked if (p.is_relative_to(goose / 'Legion/Proof') or p.is_relative_to(goose / 'Legion/Statements')) and p.suffix == '.lean'],
}
for group, paths in sets.items():
    assert paths, f'empty expected {group} input set'
    missing = set(map(str, paths)) - actual
    assert not missing, f'{group} files missing from the actual gate graph: {sorted(missing)}'
    print(f'{group}: all {len(paths)} tracked inputs are dependencies of the real gate')
PY

bazel run //tools/bazelci/cmd/ci-executed -- --workspace "$PWD" > "$out/execution.json"
tool=$(command -v bazel)
bazel-diff generate-hashes --workspacePath "$PWD" --bazelPath "$tool" --partialGraph "$out/base.json"

# Touch one tracked input at a time. These are commits only inside the disposable
# runner checkout, so targets.py receives the same base/HEAD relationship as a PR.
cases=(
  "$core/core.go" "$core/daemon/table.go" "$core/workflow/step.go"
  "$core/lean/Cores/Daemon/Table.lean" "$entry"
  "$project/Legion/Code/github_com/sjawhar/legion/daemon/internal/core.lean"
  "$project/Legion/GeneratedProof/github_com/sjawhar/legion/daemon/internal/core.lean"
  "$project/Legion/Proof/Daemon/Budget.lean" "$project/Legion/Statements/Daemon/Table.lean"
  "$project/archive.bzl" "$project/archive.lock" "$project/archive-inputs.sh" "$project/archive-publish.sh"
  "$project/functions.tsv" "$project/GooseCheck.lean" "$project/gate.sh" "$project/update.sh"
  "$project/lake-manifest.json" "$project/lakefile.toml" "$project/lean-toolchain" "$project/perennial.patch"
  "$project/BUILD.bazel" .github/workflows/image-publish.yaml .github/actions/setup-bazel/go-version.sh
  go.work packages/daemon/go.mod packages/daemon/go.sum
  README.md "$core/daemon/table_test.go"
)
fingerprint=$project/archive-fingerprint.py
if jq -e --arg helper "$fingerprint" '.inputs.files | index($helper) != null' "$project/archive.lock" >/dev/null; then
  cases+=("$fingerprint")
fi

printf 'file\tgraph\tarm64-leg\n' > "$out/graph-receipt.tsv"
for path in "${cases[@]}"; do
  dir=$out/cases/${path//\//_}
  mkdir -p "$dir"
  git switch --detach "$base" >/dev/null 2>&1
  [[ -f $path ]]
  if [[ $path == "$project/BUILD.bazel" ]]; then
    python3 -c 'from pathlib import Path; import sys; p = Path(sys.argv[1]); s = p.read_text(); mark = "        \"exclusive\","; assert s.count(mark) == 1; p.write_text(s.replace(mark, mark + "\n        \"graph-probe\","))' "$path"
  else
    printf '\n' >> "$path"
  fi
  git -c user.name='Goose graph probe' -c user.email='goose-graph-probe@example.invalid' commit -qm "Probe $path" -- "$path"
  echo "Checking $path"
  bazel-diff generate-hashes --workspacePath "$PWD" --bazelPath "$tool" --partialGraph --baseHashes "$out/base.json" \
    --partialGraphRebuildPattern go.mod --partialGraphRebuildPattern go.sum --partialGraphRebuildPattern go.work.sum "$out/head.json" > "$dir/hash.log" 2>&1 || { cat "$dir/hash.log"; exit 1; }
  bazel-diff get-impacted-targets --startingHashes "$out/base.json" --finalHashes "$out/head.json" --output "$out/hits.txt"
  tr -s ' \t' '\n' < "$out/hits.txt" > "$dir/impacted.txt"
  reached=no
  if grep -Fxq -e "$label" -e "@@$label" -e "@$label" "$dir/impacted.txt"; then reached=yes; fi
  env -u GITHUB_OUTPUT CI_DAILY_PAIR=false CI_LEG_FRESH=false GITHUB_EVENT_NAME=pull_request \
    .github/scripts/ci-targets/targets.py select --route pull_request --execution "$out/execution.json" \
    --impacted "$dir/impacted.txt" --base "$base" --out "$dir" > "$dir/select.log" 2>&1 || { cat "$dir/select.log"; exit 1; }
  leg=$(.github/scripts/ci-ok-goose.sh select "$dir" pull_request '')
  printf '%s\t%s\t%s\n' "$path" "$reached" "${leg#goose-leg=}" | tee -a "$out/graph-receipt.tsv"
  case "$path" in
    README.md|*_test.go) [[ $reached == no && $leg == goose-leg=none ]] ;;
    *) [[ $reached == yes && $leg =~ ^goose-leg=[0-9]+$ ]] ;;
  esac
done
