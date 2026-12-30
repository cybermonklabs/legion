#!/usr/bin/env bash
set -euo pipefail
[[ $# == 2 ]] || { printf 'Usage: %s PRODUCT_SHA QUALIFIED_DRIVER_SHA\n' "$0" >&2; exit 2; }
W=/legion/workspaces/cybermonklabs/legion/infra-8612
T=/legion/scratch/tmp/tester/later
P=$(git -C "$W" rev-parse "$1^{commit}")
case "$P" in
  dec5ec719e74cee2dbc16d58b82b62f3326f426a|9b8f8ab8d255a1d9dadb06c56495328647d7953a|d1d5492c11b52fb200b1bd7d100c5d04a46c37f2)
    printf 'Refusing withdrawn D product %s\n' "$P" >&2
    exit 2 ;;
esac
V=$(git -C "$W" rev-parse "$2^{commit}")
D=$(mktemp -d "$T/d-claude-compat.XXXXXX")
export GIT_INDEX_FILE=$D/index
trap 'rm -rf "$D"' EXIT
git -C "$W" read-tree "$P"
blob_script=$(git -C "$W" hash-object -w "$T/main-claude-compatibility.sh")
git -C "$W" update-index --add --cacheinfo "100755,$blob_script,scripts/e2e/lib/main-claude-compatibility.sh"
C=$(git -C "$W" commit-tree "$(git -C "$W" write-tree)" -p "$P" -m $'scratch: drive unchanged main Claude compatibility suites\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
B=scratch/INFRA-8612-tester-d-claude-compat-${P:0:8}-${V:0:8}-${C:0:8}
python3 - "$P" "$C" "$B" "$D/workflow.yaml" <<'PY'
from pathlib import Path
import sys
product, commit, branch, target = sys.argv[1:]
workflow = '''name: Tester schedules
run-name: 'INFRA-8612 main Claude compatibility · PRODUCT'
on:
  push:
    branches: ['BRANCH']
permissions:
  contents: read
concurrency:
  group: ${{ github.workflow }}-${{ github.sha }}
  cancel-in-progress: false
jobs:
  main-claude-compatibility:
    runs-on: ubuntu-24.04
    cache-mode: read
    timeout-minutes: 45
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          ref: 'COMMIT'
          fetch-depth: 0
          filter: blob:none
          persist-credentials: false
      - uses: ./.github/actions/setup-bun
      - name: Prepare exact main suites against the D product
        run: |
          bash scripts/e2e/lib/main-claude-compatibility.sh 'PRODUCT' 'a8c6bf7fad6212c0382308ab2999b213a7b88ae2' "$RUNNER_TEMP/main-claude-proof"
      - name: Install isolated frozen dependencies
        run: bash "$RUNNER_TEMP/main-claude-proof/prepare-dependencies.sh"
      - name: Run only the eleven unchanged main suites
        run: |
          set -o pipefail
          bash "$RUNNER_TEMP/main-claude-proof/run-named-tests.sh" 2>&1 | tee "$RUNNER_TEMP/main-claude-proof/result.log"
      - if: always()
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
        with:
          name: tester-main-claude-compatibility
          path: |
            ${{ runner.temp }}/main-claude-proof/*.json
            ${{ runner.temp }}/main-claude-proof/*.txt
            ${{ runner.temp }}/main-claude-proof/*.sh
            ${{ runner.temp }}/main-claude-proof/result.log
          include-hidden-files: true
          retention-days: 7
'''
Path(target).write_text(workflow.replace('PRODUCT', product).replace('COMMIT', commit).replace('BRANCH', branch))
PY
blob=$(git -C "$W" hash-object -w "$D/workflow.yaml")
git -C "$W" update-index --add --cacheinfo "100644,$blob,.github/workflows/tester-schedules.yaml"
F=$(git -C "$W" commit-tree "$(git -C "$W" write-tree)" -p "$C" -m $'scratch: run only main Claude compatibility suites\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
printf 'product=%s\ndriver=%s\nfixture=%s\nworkflow=%s\nbranch=%s\n' "$P" "$V" "$C" "$F" "$B" > "$T/d-claude-compat.commit"
if [[ "${TESTER_PREPARE_ONLY:-0}" == 1 ]]; then
  printf 'Prepared only: %s at %s\n' "$B" "$F"
  exit 0
fi
git -C "$W" push origin "$F:refs/heads/$B"
printf 'Product %s with driver %s; workflow %s on %s\n' "$P" "$V" "$F" "$B"
