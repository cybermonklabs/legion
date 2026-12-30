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
D=$(mktemp -d "$T/d-extra.XXXXXX")
export GIT_INDEX_FILE=$D/index
trap 'rm -rf "$D"' EXIT
git -C "$W" read-tree "$P"
git -C "$W" ls-tree -r "$V" scripts/e2e > "$D/files"
while read -r mode type blob path; do
  case "$path" in
    scripts/e2e/*host-records*|scripts/e2e/lib/codex-new-pod.sh|scripts/e2e/lib/codex-container.Dockerfile)
      git -C "$W" update-index --add --cacheinfo "$mode,$blob,$path" ;;
  esac
done < "$D/files"
blob=$(git -C "$W" hash-object -w "$T/main-claude-compatibility.sh")
git -C "$W" update-index --add --cacheinfo "100755,$blob,scripts/e2e/lib/main-claude-compatibility.sh"
C=$(git -C "$W" commit-tree "$(git -C "$W" write-tree)" -p "$P" -m $'scratch: drive actual replacement Codex containers and unchanged main Claude suites\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
B=scratch/INFRA-8612-tester-d-extra-${P:0:8}-${V:0:8}-${C:0:8}
python3 - "$P" "$C" "$B" "$D/workflow.yaml" <<'PY'
from pathlib import Path
import sys
product, commit, branch, target = sys.argv[1:]
workflow = '''name: Tester Codex replacement and Claude compatibility
run-name: 'INFRA-8612 Codex extra proofs · PRODUCT'
on:
  push:
    branches: ['BRANCH']
permissions:
  contents: read
concurrency:
  group: ${{ github.workflow }}-${{ github.sha }}
  cancel-in-progress: false
jobs:
  replacement:
    runs-on: ubuntu-24.04
    cache-mode: read
    timeout-minutes: 90
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          ref: 'COMMIT'
          fetch-depth: 0
          filter: blob:none
          persist-credentials: false
      - uses: ./.github/actions/setup-bun
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e
        with:
          go-version-file: packages/daemon/go.mod
          go-download-base-url: https://go.dev/dl
          token: ''
          cache: false
      - name: Install runner prerequisites
        run: |
          sudo apt-get update >/dev/null
          sudo apt-get install -y --no-install-recommends tmux socat postgresql-client jq >/dev/null
          python3 -c 'import sys; assert sys.version_info >= (3, 11)'
          docker version
      - run: bun install --frozen-lockfile --ignore-scripts
      - run: bun packages/contracts/scripts/gen-api.ts
      - name: Prepare isolated PostgreSQL and exact fixture binaries
        run: |
          docker run -d --name replacement-pg --cpus 2 --memory 2g --shm-size 1g -p 127.0.0.1::5432 -e POSTGRES_PASSWORD=host-records-private \\
            ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 postgres -c max_connections=400
          for _ in $(seq 180); do
            docker exec replacement-pg pg_isready -h 127.0.0.1 -U postgres && break
            sleep 0.5
          done
          docker exec replacement-pg pg_isready -h 127.0.0.1 -U postgres
          port=$(docker port replacement-pg 5432/tcp)
          echo "LEGION_TEST_PG_DSN=postgres://postgres:host-records-private@127.0.0.1:${port##*:}/postgres?sslmode=disable" >> "$GITHUB_ENV"
          b=$RUNNER_TEMP/bins; mkdir -p "$b"
          go -C packages/envoy build -o "$b/natsd" ./internal/testnats/cmd/natsd
          go -C packages/envoy build -o "$b/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
          go -C packages/envoy build -o "$b/calloutd" ./internal/testnats/cmd/calloutd
          go -C packages/envoy build -ldflags '-X main.presenceIntervalBuild=2s' -o "$b/envoy-listener" ./cmd/listener
          go -C packages/envoy build -tags testhooks -o "$b/envoy-dispatch" ./cmd/dispatch
          go -C packages/envoy build -o "$b/dev-oidc-issuer" ./cmd/dev-oidc-issuer
          go -C packages/daemon build -o "$b/legion" ./cmd/legion
          sha256sum "$b"/*
      - name: Build the same immutable container image for both starts
        run: |
          mkdir -p "$RUNNER_TEMP/codex-image-context"
          docker build --build-arg PROOF_UID="$(id -u)" --build-arg PROOF_GID="$(id -g)" \\
            --iidfile "$RUNNER_TEMP/codex-image-id" -f scripts/e2e/lib/codex-container.Dockerfile "$RUNNER_TEMP/codex-image-context"
      - name: Drive actual containers with retained and absent issue volumes
        env:
          HOST_RECORDS_PREBUILT_DIR: ${{ runner.temp }}/bins
          TMPDIR: ${{ runner.temp }}/container-cache
        run: |
          test "$(git rev-parse HEAD)" = 'COMMIT'
          mkdir -p "$TMPDIR"
          bun scripts/e2e/lib/host-records-codex-container-orchestrator.ts \\
            --image "$(cat "$RUNNER_TEMP/codex-image-id")" \\
            --helper "$GITHUB_WORKSPACE/scripts/e2e/lib/codex-new-pod.sh" \\
            --evidence-dir "$RUNNER_TEMP/codex-container-proof" --cpus 2 --memory 2g
      - name: Report and pack the replacement evidence
        if: always()
        run: |
          cd "$RUNNER_TEMP"
          jq '{verdict, complete, stackExit, stages: (.outcomes | map_values(.status)), unfollowed: .offlineUnfollowed.status, errors, containers}' codex-container-proof/main.json || true
          tar --exclude=codex-container-proof/stack/bin \\
            --exclude=codex-container-proof/stack/codex-artifacts/cli/codex \\
            --exclude=codex-container-proof/stack/codex-artifacts/cli/npm-home \\
            --exclude='codex-container-proof/*/issue/scratch/cache' \\
            -czf codex-container-proof.tgz codex-container-proof
          sha256sum codex-container-proof.tgz
      - if: always()
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
        with:
          name: tester-codex-real-replacement
          path: ${{ runner.temp }}/codex-container-proof.tgz
          if-no-files-found: error
          retention-days: 7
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
git -C "$W" update-index --add --cacheinfo "100644,$blob,.github/workflows/tester-d-extra.yaml"
F=$(git -C "$W" commit-tree "$(git -C "$W" write-tree)" -p "$C" -m $'scratch: run only replacement containers and main Claude compatibility\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
git -C "$W" push origin "$F:refs/heads/$B"
printf 'product=%s\ndriver=%s\nfixture=%s\nworkflow=%s\nbranch=%s\n' "$P" "$V" "$C" "$F" "$B" > "$T/d-extra.commit"
printf 'Product %s with driver %s; workflow %s on %s\n' "$P" "$V" "$F" "$B"
