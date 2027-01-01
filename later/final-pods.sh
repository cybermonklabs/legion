#!/usr/bin/env bash
# final-pods.sh: puts a qualified driver on a product commit and runs one pod matrix in kind on a dedicated scratch workflow.
set -euo pipefail
exec python3 -u - "$0" "$@" <<'PY'
import hashlib
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

USAGE = '''Usage: final-pods.sh pi|claude PRODUCT_SHA QUALIFIED_DRIVER_SHA MATRIX_FILE BASE_SHA|-
  BASE_SHA is the commit whose worker image the run builds for --base-image; - when no row needs one.
  receipt-time rows are refused: their measured workload may not go to a public runner.
  DRY_RUN=1 makes the commits and writes the workflow, and pushes nothing.'''
W = '/legion/workspaces/cybermonklabs/legion/infra-8612'
T = Path('/legion/scratch/tmp/tester/later')
QUALIFIER = T / 'remote-qualify.sh'
QUALIFIER_SHA256 = '206083bd1e591c6fe01ade5f2189f51f4a2a37349cfb780678a3369aaa440e6a'
# The public half only. The tester session holds the identity that opens the evidence.
RECIPIENT = 'age1nlrk0euwychjjvgwhmuyekf68n0fjqwf3lmmtspj697634k0a5uqwk36jt'
AGE_PACKAGE = '1.1.1-1ubuntu0.24.04.3'
CLAUDE = '2.1.355'
LIB = 'scripts/e2e/lib'
TRAILERS = '\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'
DRIVER_FILE = re.compile(r'(^|/)host-records[^/]*(/|$)')
OWN_HELPERS = {f'{LIB}/{name}' for name in ('codex-new-pod.sh', 'codex-container.Dockerfile', 'main-claude-compatibility.sh')}
BASE_ROWS = {'rollback/new-old-new', 'lost-record/unseen-post', 'upgrade/cut-command'}
# The steps of the proof patch that each row holds, refuses or reads. Every other pod row runs on an unpatched product.
HOLDS = {
    'pi': {
        'conformance/store-unavailable': 'read',
        'conformance/read-failure': 'findRow',
        'conformance/effect-before-record': 'after-confirmRow',
        'handled/before-effect': 'findRow',
        'handled/effect-before-record': 'after-confirmRow',
        'handled/record-before-answer': 'after-append',
        'handled/message-kinds': 'findRow before-hand after-confirmRow after-append',
        'handled/side-question': 'append',
        'handled/shell-command': 'before-spawn append',
    },
    'claude': {
        'conformance/store-unavailable': 'read',
        'conformance/read-failure': 'findRow',
        'conformance/effect-before-record': 'after-confirmRow',
        'conformance/replacement-fence': 'after-confirmRow',
        'conformance/queue-operation-only': 'after-confirmRow',
        'handled/before-effect': 'findRow',
        'handled/effect-before-record': 'after-confirmRow',
        'handled/record-before-answer': 'after-confirmRow after-append',
        'handled/message-kinds': 'findRow after-confirmRow after-append',
        'handled/side-question': 'findRow append after-append',
        'handled/nats-restore': 'after-confirmRow',
        'lost-record/quoted-native-line': 'read',
        'lost-record/old-pod-saves': 'findRow after-confirmRow',
    },
}

# Each working job starts with encryption and its binding, so a failure in any later step still leaves an encrypted record.
START = r'''
      - name: Install pinned encryption
        id: encryption
        run: |
          umask 077
          out=$RUNNER_TEMP/final-pods
          mkdir -p "$out/logs"
          sudo apt-get update > "$out/logs/encryption-install.log" 2>&1
          sudo apt-get install -y --no-install-recommends 'age=@@AGE_PACKAGE@@' >> "$out/logs/encryption-install.log" 2>&1
          python3 -c 'import sys; assert sys.version_info >= (3, 11)'
          age --encrypt --recipient '@@RECIPIENT@@' --output "$RUNNER_TEMP/age-recipient-check.age" /dev/null
          dpkg-query -W age > "$out/encryption-tool.txt"
          sha256sum "$(command -v age)" >> "$out/encryption-tool.txt"

      - name: Record source and workflow binding
        id: binding
        run: |
          umask 077
          printf '%s=%s\n' product "$PRODUCT_SHA" driver "$DRIVER_SHA" tested "$TESTED_SHA" base "$BASE_SHA" base_image "${BASE_IMAGE:-}" \
            host "$HOST_KIND" matrix "$MATRIX" hold_ops "$HOLD_OPS" rows "$ROWS" job "$GITHUB_JOB" workflow_commit "$GITHUB_SHA" \
            workflow_ref "$GITHUB_WORKFLOW_REF" push_ref "$GITHUB_REF" run_id "$GITHUB_RUN_ID" run_attempt "$GITHUB_RUN_ATTEMPT" \
            > "$RUNNER_TEMP/final-pods/binding.txt"
          [ "$GITHUB_EVENT_NAME" = push ]
          [ "$GITHUB_REF" = "$EXPECTED_REF" ]
'''

# The run block below holds the whole receipt, so it must stay free of GitHub expressions: a block with one may hold 21,000 characters at most.
SOURCES = r'''
      - name: Check out the product with its driver
        id: checkout
        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          ref: '@@FIXTURE@@'
          fetch-depth: 0
          filter: blob:none
          persist-credentials: false

      - name: Bind the exact product, driver and source bytes
        id: sources
        run: |
          umask 077
          out=$RUNNER_TEMP/final-pods
          test "$(git rev-parse HEAD)" = "$TESTED_SHA"
          git ls-tree -r HEAD > "$out/source-tree.txt"
          git diff --raw --no-abbrev --no-renames "$PRODUCT_SHA" HEAD > "$out/driver-entries.txt"
          if [ -n "$HOLD_OPS" ]; then
            git rev-parse "$PRODUCT_SHA^" > "$out/held-product-parent.txt"
            git diff --raw --no-abbrev --no-renames "$PRODUCT_SHA^" "$PRODUCT_SHA" > "$out/held-product-entries.txt"
          fi
          cat > "$RUNNER_TEMP/driver-receipt.json" <<'RECEIPT'
          @@RECEIPT@@
          RECEIPT
          python3 - <<'PYBIND'
          import hashlib, json, os
          from pathlib import Path
          root = Path(os.environ["RUNNER_TEMP"])
          receipt = json.loads((root / "driver-receipt.json").read_text())
          if (receipt["product"], receipt["driver"]) != (os.environ["PRODUCT_SHA"], os.environ["DRIVER_SHA"]):
              raise SystemExit("The source receipt names another product or driver")
          expected, removed = receipt["driverSources"], set(receipt["removedProductDriverFiles"])
          changed = {line.split("\t", 1)[1] for line in (root / "final-pods/driver-entries.txt").read_text().splitlines()}
          wrong = sorted(path for path, digest in expected.items()
                         if Path(path).is_symlink() or not Path(path).is_file()
                         or hashlib.sha256(Path(path).read_bytes()).hexdigest() != digest)
          left = sorted(path for path in removed if Path(path).exists())
          outside = sorted(changed - set(expected) - removed)
          for label, paths in [("Driver bytes differ from the receipt", wrong), ("Product driver files were not removed", left),
                               ("The tested commit changes the product outside its driver", outside)]:
              if paths:
                  raise SystemExit(f"::error::{label}: {' '.join(paths)}")
          receipt.update(fixture=os.environ["TESTED_SHA"], workflow=os.environ["GITHUB_SHA"], driverSourcesCompared=len(expected))
          (root / "final-pods/preparation-receipt.json").write_text(json.dumps(receipt, indent=2) + "\n")
          PYBIND
'''

DEPENDENCIES = r'''
      - uses: ./.github/actions/setup-bun
        id: bun

      - name: Install frozen workspace dependencies
        id: dependencies
        run: |
          bun install --frozen-lockfile --ignore-scripts \
            > "$RUNNER_TEMP/final-pods/logs/install-workspace.log" 2>&1

      - name: Generate the plugin API inputs
        id: api
        run: |
          bun packages/contracts/scripts/gen-api.ts \
            > "$RUNNER_TEMP/final-pods/logs/generate-api.log" 2>&1
'''

# The qualifier selects local rows only. It proves the bundle and the types; the pod rows are checked in the next step.
QUALIFICATION = r'''
      - name: Qualify the exact driver before any driver program, host or image build
        id: qualification
        env:
          CASES: handled/after-answer
          EXTRA: ''
          BASE: ''
        run: |
          umask 077
          python3 - <<'PYQUALIFIER'
          import os
          from pathlib import Path
          (Path(os.environ["RUNNER_TEMP"]) / "final-pods-qualifier.sh").write_bytes(bytes.fromhex("@@QUALIFIER_HEX@@"))
          PYQUALIFIER
          printf '%s  %s\n' '@@QUALIFIER_SHA256@@' "$RUNNER_TEMP/final-pods-qualifier.sh" | sha256sum --check --status
          bash "$RUNNER_TEMP/final-pods-qualifier.sh"
'''

SELECTION = r'''
      - name: Check that the driver selects every row for a pod
        id: selection
        env:
          SELECT_BASE_IMAGE: @@SELECT_BASE_IMAGE@@
        run: |
          umask 077
          python3 - <<'PYSELECT'
          import json, os, subprocess
          from pathlib import Path
          root = Path(os.environ["RUNNER_TEMP"])
          host, base = os.environ["HOST_KIND"], os.environ["SELECT_BASE_IMAGE"]
          rows = os.environ["ROWS"].split()
          for row in rows:
              case, name = row.split("/")
              done = subprocess.run(
                  ["bash", "scripts/e2e/host-records-pod-kind.sh", "--host", host, "--case", case, "--schedule", name,
                   *(["--base-image", base] if base else []), "--evidence-dir", "/not-used-by-selection"],
                  env={**os.environ, "HOST_RECORDS_VALIDATE_ONLY": "1"}, stdin=subprocess.DEVNULL, capture_output=True, text=True)
              log = root / f"final-pods/logs/select-{case}-{name}.log"
              log.write_text(f"exit={done.returncode}\n{done.stdout}{done.stderr}")
              chosen = json.loads(done.stdout) if done.returncode == 0 else {"selection": {}, "schedules": []}
              found = [(item["host"], item["case"], item["name"]) for item in chosen["schedules"] if "pod" in item["placement"]]
              if chosen["selection"].get("placement") != "pod" or len(chosen["schedules"]) != 1 or found != [(host, case, name)]:
                  raise SystemExit(f"::error::The driver does not select {row} as one {host} pod row (exit {done.returncode})")
          record = json.dumps({
              "commit": os.environ["TESTED_SHA"], "placement": "pod", "host": host, "rows": rows, "baseImage": base or None,
              "baseImageIsPlaceholder": base.endswith("@sha256:" + "0" * 64), "hostStarted": False,
          }, indent=2) + "\n"
          (root / "final-pods-selection").mkdir()
          for directory in ("final-pods-selection", "final-pods"):
              (root / directory / "pod-selections.json").write_text(record)
          print(f"{len(rows)} pod rows selected; no host started")
          PYSELECT
'''

BUILD_LOGS = r'''
      - name: Collect worker build logs
        id: build-logs
        if: always() && (steps.worker.outcome == 'success' || steps.worker.outcome == 'failure')
        env:
          BUILDER: ${{ steps.buildx.outputs.name }}
          BUILD_IMAGE_ID: ${{ steps.worker.outputs.imageid }}
          BUILD_DIGEST: ${{ steps.worker.outputs.digest }}
        run: |
          umask 077
          out=$RUNNER_TEMP/final-pods
          printf 'image_id=%s\ndigest=%s\n' "$BUILD_IMAGE_ID" "$BUILD_DIGEST" > "$out/worker-build-output.txt"
          docker info > "$out/logs/docker-info.txt" 2>&1 || printf 'docker_info_exit=%s\n' "$?" >> "$out/worker-build-output.txt"
          docker buildx --builder "$BUILDER" history logs > "$out/logs/worker-build.log" 2>&1 || \
            printf 'history_logs_exit=%s\n' "$?" >> "$out/worker-build-output.txt"
'''

# The raw record leaves a runner only as ciphertext. transport.json says rawEncrypted: true only after tar and age both succeeded.
SEAL = r'''
      - name: Stop what is left and capture its state
        id: capture
        if: always()
        env:
          OUTCOMES: '@@OUTCOMES@@'
        run: |
          umask 077
          out=$RUNNER_TEMP/final-pods
          mkdir -p "$out/logs" "$RUNNER_TEMP/evidence"
          printf '%s\n' $OUTCOMES > "$out/outcomes.txt"
          pkill -KILL -f -- "$RUNNER_TEMP/evidence/" || true
          docker ps -a --no-trunc > "$out/logs/remaining-containers.txt" 2>&1 || true
          for id in $(docker ps -aq 2> /dev/null || true); do
            docker inspect "$id" > "$out/logs/container-$id.json" 2>&1 || true
            docker logs "$id" > "$out/logs/container-$id.log" 2>&1 || true
          done
          df -h > "$out/logs/disk-at-exit.txt" 2>&1 || true

      - name: Encrypt the raw record
        id: encrypt
        if: always()
        run: |
          set -euo pipefail
          umask 077
          upload=$RUNNER_TEMP/final-pods-upload
          mkdir -m 700 "$upload"
          python3 - "$upload" <<'PYTRANSPORTINIT'
          import json, os, sys
          from pathlib import Path
          (Path(sys.argv[1]) / "transport.json").write_text(json.dumps({
              "schema": 1, "job": os.environ["GITHUB_JOB"], "matrix": os.environ["MATRIX"],
              "fixture": os.environ["TESTED_SHA"], "workflow": os.environ["GITHUB_SHA"],
              "product": os.environ["PRODUCT_SHA"], "driver": os.environ["DRIVER_SHA"], "base": os.environ["BASE_SHA"] or None,
              "rawEncrypted": False, "tarExit": None, "ageExit": None, "ciphertextSHA256": None, "ciphertextBytes": None,
          }, indent=2) + "\n")
          PYTRANSPORTINIT
          mkdir -p "$RUNNER_TEMP/final-pods" "$RUNNER_TEMP/evidence"
          set +e
          tar --exclude='evidence/*/stack/bin' -czf - -C "$RUNNER_TEMP" final-pods evidence 2> "$RUNNER_TEMP/final-pods-archive.stderr" \
            | age --encrypt --recipient '@@RECIPIENT@@' --output "$upload/raw-evidence.tar.gz.age.partial" 2> "$RUNNER_TEMP/final-pods-encryption.stderr"
          status=("${PIPESTATUS[@]}")
          set -e
          python3 - "$upload" "${status[0]}" "${status[1]}" <<'PYTRANSPORT'
          import hashlib, json, sys
          from pathlib import Path
          out = Path(sys.argv[1])
          transport = json.loads((out / "transport.json").read_text())
          transport.update(tarExit=int(sys.argv[2]), ageExit=int(sys.argv[3]))
          partial = out / "raw-evidence.tar.gz.age.partial"
          encrypted = transport["tarExit"] == 0 and transport["ageExit"] == 0 and partial.is_file() and not partial.is_symlink()
          if encrypted:
              try:
                  size = partial.stat().st_size
                  if size == 0:
                      encrypted = False
                  else:
                      with partial.open("rb") as stream:
                          digest = hashlib.file_digest(stream, "sha256").hexdigest()
                      partial.replace(out / "raw-evidence.tar.gz.age")
                      transport.update(rawEncrypted=True, ciphertextSHA256=digest, ciphertextBytes=size)
              except OSError:
                  encrypted = False
          if not encrypted:
              partial.unlink(missing_ok=True)
          (out / "transport.json").write_text(json.dumps(transport, indent=2) + "\n")
          raise SystemExit(0 if encrypted else 1)
          PYTRANSPORT

      - name: Upload the ciphertext and the public records
        if: always()
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
        with:
          name: final-pods-@@STEM@@-@@FIXTURE@@-${{ github.run_attempt }}-@@JOB@@
          path: |
            ${{ runner.temp }}/final-pods-upload/transport.json
            ${{ runner.temp }}/final-pods-upload/raw-evidence.tar.gz.age@@PUBLIC@@
          if-no-files-found: error
          compression-level: 0
          retention-days: 14
'''
# These name the source, the qualifier's own output and the selected rows. No host has run when they are written.
QUALIFY_PUBLIC = ['final-pods-qualifier.sh', 'final-pods-selection/pod-selections.json', *(
    f'resume-driver-qualification/{name}' for name in
    ('qualification.json', 'matrix.txt', 'selections.log', 'bundle.log', 'types.log', 'type-control.log'))]

BASE_JOB = r'''
  base-image:
    needs: qualify
    runs-on: ubuntu-24.04
    timeout-minutes: 60
    outputs:
      image: ${{ steps.archive.outputs.image }}
    steps:
@@START@@

      - name: Check out the base
        id: checkout
        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          ref: '@@BASE@@'
          fetch-depth: 0
          filter: blob:none
          persist-credentials: false

      - name: Read the base's source entries and build stamps
        id: stamps
        run: |
          test "$(git rev-parse HEAD)" = "$BASE_SHA"
          mkdir -p "$RUNNER_TEMP/base"
          git ls-tree -r HEAD > "$RUNNER_TEMP/base/source-tree.txt"
          git fetch --no-tags --filter=blob:none origin +refs/heads/main:refs/remotes/origin/main \
            > "$RUNNER_TEMP/final-pods/logs/fetch-main.log" 2>&1
          stamp=$(bash scripts/daemon-contract-order.sh --stamp --main refs/remotes/origin/main "$BASE_SHA" \
            2> "$RUNNER_TEMP/final-pods/logs/contract-order.log")
          omp_pin=$(<.omp-pin)
          printf 'contract_order=%s\nomp_version=%s\n' "$stamp" "${omp_pin##*@}" | tee "$RUNNER_TEMP/base/stamps.txt" >> "$GITHUB_OUTPUT"

      - uses: ./.github/actions/worker-notice-sources
        id: notices
        with:
          source-directory: .

      - uses: docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069
        id: buildx
        with:
          driver-opts: |
            provenance-add-gha=false
            image=docker.io/moby/buildkit@sha256:cec9f139f45e93c5c69c60f8b07cfad9f43f4ef6b6a6cd917527fea5ff2e3dea

      - name: Build the base's production worker once
        id: worker
        uses: docker/build-push-action@c3c9e263c25d99ce0380d002d59b67737d91b0dc
        env:
          BUILDX_METADATA_PROVENANCE: disabled
          DOCKER_BUILD_SUMMARY: 'false'
        with:
          context: .
          build-contexts: ${{ steps.notices.outputs.build-contexts }}
          file: packages/daemon/docker/worker.Dockerfile
          platforms: linux/amd64
          push: false
          provenance: false
          github-token: ''
          outputs: type=oci,dest=${{ runner.temp }}/base/worker.oci.tar
          labels: |
            org.opencontainers.image.revision=@@BASE@@
            dev.legion.omp-version=${{ steps.stamps.outputs.omp_version }}
          build-args: |
            LEGION_REVISION=@@BASE@@
            LEGION_CONTRACT_ORDER=${{ steps.stamps.outputs.contract_order }}

      - name: Read the base image's digest and revision
        id: archive
        run: |
          archive=$RUNNER_TEMP/base/worker.oci.tar
          digest=$(tar -xOf "$archive" index.json |
            jq -er '.manifests | select(length == 1) | .[0].digest | select(test("^sha256:[0-9a-f]{64}$"))')
          skopeo inspect --config "oci-archive:$archive" > "$RUNNER_TEMP/base/image-config.json"
          test "$(jq -r '.config.Labels["org.opencontainers.image.revision"]' "$RUNNER_TEMP/base/image-config.json")" = "$BASE_SHA"
          printf 'image=localhost:5001/legion-worker@%s\n' "$digest" | tee -a "$RUNNER_TEMP/base/stamps.txt" >> "$GITHUB_OUTPUT"

      - name: Hand the public base image to the row job
        id: base-artifact
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
        with:
          name: final-pods-base-@@BASE@@
          path: |
            ${{ runner.temp }}/base/worker.oci.tar
            ${{ runner.temp }}/base/source-tree.txt
            ${{ runner.temp }}/base/stamps.txt
            ${{ runner.temp }}/base/image-config.json
          if-no-files-found: error
          compression-level: 0
          retention-days: 3

@@BUILD_LOGS@@

@@SEAL@@
'''
BASE_STEPS = ['encryption', 'binding', 'checkout', 'stamps', 'notices', 'buildx', 'worker', 'archive', 'base-artifact', 'build-logs']

GET_BASE = r'''
      - name: Get the base image that this run built
        id: base
        uses: actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c
        with:
          name: final-pods-base-@@BASE@@
          path: ${{ runner.temp }}/base

      - name: Keep the base's pins and source entries with the evidence
        run: |
          mkdir -p "$RUNNER_TEMP/final-pods/base"
          cp "$RUNNER_TEMP"/base/*.txt "$RUNNER_TEMP/base/image-config.json" "$RUNNER_TEMP/final-pods/base/"

'''

# The driver loads --base-image with one `docker exec NODE crictl pull IMAGE`, so the node needs a registry it can reach at that moment.
# This docker prepares the node inside that one call and passes every call on unchanged. A failed preparation fails the row before any proof.
BASE_PULL = 'docker exec "$kind_node" crictl pull "$1"'
SERVE_BASE = r'''          docker run -d --name base-registry -p 127.0.0.1:5001:5000 -e OTEL_TRACES_EXPORTER=none \
            docker.io/library/registry@sha256:b16f50434f3fc0f545c4b340b166b0d80f229c027859729bff1407396d006586 \
            > "$out/logs/base-registry-start.log" 2>&1
          for _ in $(seq 60); do curl -fsS http://127.0.0.1:5001/v2/ > /dev/null 2>&1 && break; sleep 0.5; done
          skopeo copy --preserve-digests --dest-tls-verify=false \
            "oci-archive:$RUNNER_TEMP/base/worker.oci.tar" docker://127.0.0.1:5001/legion-worker:base \
            > "$out/logs/base-registry.log" 2>&1
          curl -fsSI -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
            "http://127.0.0.1:5001/v2/legion-worker/manifests/${BASE_IMAGE##*@}" >> "$out/logs/base-registry.log" 2>&1
          rm -f "$RUNNER_TEMP/base/worker.oci.tar"
          mkdir -p "$RUNNER_TEMP/base-bin"
          {
            printf '#!/usr/bin/env bash\nset -euo pipefail\nreal=%q image=%q log=%q\n' \
              "$(command -v docker)" "$BASE_IMAGE" "$out/logs/base-registry.log"
            cat <<'DOCKER'
          if [ "$#" = 5 ] && [ "$1 $3 $4 $5" = "exec crictl pull $image" ]; then
            {
              attached=$("$real" inspect -f '{{json .NetworkSettings.Networks.kind}}' base-registry)
              if [ "$attached" = null ]; then "$real" network connect kind base-registry; fi
              certs=/etc/containerd/certs.d/localhost:5001
              "$real" exec "$2" mkdir -p "$certs"
              printf '[host."http://base-registry:5000"]\n' | "$real" exec -i "$2" cp /dev/stdin "$certs/hosts.toml"
              printf '%s node %s is ready to pull %s\n' "$(date -u +%FT%TZ)" "$2" "$5"
            } >> "$log" 2>&1
          fi
          exec "$real" "$@"
          DOCKER
          } > "$RUNNER_TEMP/base-bin/docker"
          chmod 0755 "$RUNNER_TEMP/base-bin/docker"
          export PATH=$RUNNER_TEMP/base-bin:$PATH
          trap 'docker logs base-registry > "$out/logs/base-registry-requests.log" 2>&1 || true' EXIT
'''

WORKFLOW = r'''name: Tester final pod schedules
run-name: 'INFRA-8612 final pods · @@STEM@@ · @@PRODUCT@@'

on:
  push:
    branches: ['@@BRANCH@@']

permissions:
  contents: read

cache-mode: read

concurrency:
  group: ${{ github.workflow }}-${{ github.sha }}
  cancel-in-progress: false

defaults:
  run:
    shell: bash

env:
  TESTED_SHA: '@@FIXTURE@@'
  PRODUCT_SHA: '@@PRODUCT@@'
  DRIVER_SHA: '@@DRIVER@@'
  BASE_SHA: '@@BASE@@'
  EXPECTED_REF: 'refs/heads/@@BRANCH@@'
  HOST_KIND: '@@HOST@@'
  HOLD_OPS: '@@HOLD_OPS@@'
  ROWS: '@@ROWS@@'
  MATRIX: '@@STEM@@'

jobs:
  qualify:
    runs-on: ubuntu-24.04
    timeout-minutes: 20
    steps:
@@START@@

@@SOURCES@@

@@DEPENDENCIES@@

@@QUALIFICATION@@

@@QUALIFY_SELECTION@@

@@QUALIFY_SEAL@@

@@BASE_JOB@@  pods:
    needs: [@@BEFORE_PODS@@]
    runs-on: ubuntu-24.04
    timeout-minutes: 340
    env:
      BASE_IMAGE: @@BASE_IMAGE@@
      IMAGE: 'host-records-worker:@@FIXTURE@@'
    steps:
@@START@@

@@SOURCES@@

      - name: Free unused runner disk
        id: disk
        run: |
          df -h / > "$RUNNER_TEMP/final-pods/logs/disk-before.txt"
          sudo rm -rf -- \
            /usr/share/dotnet \
            /usr/local/lib/android \
            /opt/ghc \
            /usr/local/.ghcup \
            /opt/hostedtoolcache/CodeQL
          df -h / > "$RUNNER_TEMP/final-pods/logs/disk-after.txt"

      - name: Install missing proof prerequisites
        id: prerequisites
        run: |
          packages=()
          command -v tmux >/dev/null 2>&1 || packages+=(tmux)
          command -v socat >/dev/null 2>&1 || packages+=(socat)
          command -v psql >/dev/null 2>&1 || packages+=(postgresql-client)
          command -v zstd >/dev/null 2>&1 || packages+=(zstd)
          if [ "${#packages[@]}" -ne 0 ]; then
            sudo apt-get install -y --no-install-recommends "${packages[@]}" \
              > "$RUNNER_TEMP/final-pods/logs/runner-packages.log" 2>&1
          fi

@@DEPENDENCIES@@

@@PODS_SELECTION@@

@@GET_BASE@@      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e
        id: go
        with:
          go-version-file: packages/daemon/go.mod
          go-download-base-url: https://go.dev/dl
          token: ''
          cache: false

      - name: Build the driver's programs
        id: programs
        run: |
          b=$RUNNER_TEMP/bins; mkdir -p "$b"
          {
            go -C packages/envoy build -o "$b/natsd" ./internal/testnats/cmd/natsd
            go -C packages/envoy build -o "$b/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
            go -C packages/envoy build -ldflags '-X main.presenceIntervalBuild=2s' -o "$b/envoy-listener" ./cmd/listener
            go -C packages/envoy build -tags testhooks -o "$b/envoy-dispatch" ./cmd/dispatch
            go -C packages/envoy build -o "$b/dev-oidc-issuer" ./cmd/dev-oidc-issuer
            go -C packages/daemon build -o "$b/legion" ./cmd/legion
          } > "$RUNNER_TEMP/final-pods/logs/build-programs.log" 2>&1
          sha256sum "$b"/* > "$RUNNER_TEMP/final-pods/programs.sha256"

      - name: Read the build stamps
        id: stamps
        run: |
          git fetch --no-tags --filter=blob:none origin +refs/heads/main:refs/remotes/origin/main \
            > "$RUNNER_TEMP/final-pods/logs/fetch-main.log" 2>&1
          git rev-parse refs/remotes/origin/main > "$RUNNER_TEMP/final-pods/main-sha.txt"
          stamp=$(bash scripts/daemon-contract-order.sh --stamp --main refs/remotes/origin/main "$TESTED_SHA" \
            2> "$RUNNER_TEMP/final-pods/logs/contract-order.log")
          omp_pin=$(<.omp-pin)
          printf 'contract_order=%s\nomp_version=%s\n' "$stamp" "${omp_pin##*@}" | tee "$RUNNER_TEMP/final-pods/stamps.txt" >> "$GITHUB_OUTPUT"

      - uses: ./.github/actions/worker-notice-sources
        id: notices
        with:
          source-directory: .

      - uses: docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069
        id: buildx
        with:
          driver-opts: |
            provenance-add-gha=false
            image=docker.io/moby/buildkit@sha256:cec9f139f45e93c5c69c60f8b07cfad9f43f4ef6b6a6cd917527fea5ff2e3dea

      - name: Build and load the production worker once
        id: worker
        uses: docker/build-push-action@c3c9e263c25d99ce0380d002d59b67737d91b0dc
        env:
          BUILDX_METADATA_PROVENANCE: disabled
          DOCKER_BUILD_SUMMARY: 'false'
        with:
          context: .
          build-contexts: ${{ steps.notices.outputs.build-contexts }}
          file: packages/daemon/docker/worker.Dockerfile
          platforms: linux/amd64
          load: true
          push: false
          provenance: false
          github-token: ''
          tags: ${{ env.IMAGE }}
          labels: |
            org.opencontainers.image.revision=${{ env.TESTED_SHA }}
            dev.legion.omp-version=${{ steps.stamps.outputs.omp_version }}
          build-args: |
            LEGION_REVISION=${{ env.TESTED_SHA }}
            LEGION_CONTRACT_ORDER=${{ steps.stamps.outputs.contract_order }}

      - name: Use the worker kubectl when the runner has none
        id: kubectl
        run: |
          if ! command -v kubectl >/dev/null 2>&1; then
            bin="$RUNNER_TEMP/host-records-bin"
            mkdir -p "$bin"
            container=$(docker create "$IMAGE")
            trap 'docker rm "$container" >/dev/null' EXIT
            docker cp "$container:/usr/local/bin/kubectl" "$bin/kubectl"
            chmod 0755 "$bin/kubectl"
            printf '%s\n' "$bin" >> "$GITHUB_PATH"
          fi

      - name: Read the built image's pins and packed plugin
        id: image
        run: |
          out=$RUNNER_TEMP/final-pods/image
          mkdir -p "$out"
          case $HOST_KIND in
            pi) bundle=/opt/legion/pi-envoy/dist/envoy.js ;;
            claude) bundle=/opt/legion/claude-envoy/dist/envoy-channel.js ;;
          esac
          docker image inspect "$IMAGE" > "$out/inspect.json"
          docker run --rm --entrypoint cat "$IMAGE" /opt/legion/claude-code/package.json > "$out/claude-code-package.json"
          docker run --rm --entrypoint /opt/omp/bin/omp "$IMAGE" --version > "$out/omp-version.txt"
          docker run --rm --entrypoint cat "$IMAGE" "$bundle" > "$RUNNER_TEMP/bundle.js"
          seam=absent
          if grep -qF LEGION_HOST_RECORDS_PROOF_DIR "$RUNNER_TEMP/bundle.js"; then seam=present; fi
          printf 'bundle=%s\nsha256=%s\nproof_seam=%s\n' "$bundle" "$(sha256sum < "$RUNNER_TEMP/bundle.js" | cut -d' ' -f1)" "$seam" > "$out/plugin.txt"
          if [ -n "$HOLD_OPS" ]; then
            [ "$seam" = present ] || { echo '::error::The held image packs a plugin without the proof seam'; exit 1; }
            for op in $HOLD_OPS; do
              grep -qE "[\"'\`]$op[\"'\`]" "$RUNNER_TEMP/bundle.js" || { echo "::error::The packed plugin has no $op step"; exit 1; }
            done
          fi

      - name: Drive each row on real pods
        id: rows
        timeout-minutes: 270
        env:
          LEGION_E2E_LOCAL_IMAGE: ${{ env.IMAGE }}
          HOST_RECORDS_PREBUILT_DIR: ${{ runner.temp }}/bins
        run: |
          status=0
          out=$RUNNER_TEMP/final-pods
          mkdir -p "$RUNNER_TEMP/evidence"
@@SERVE_BASE@@          for row in $ROWS; do
            name=${row//\//-}
            dir=$RUNNER_TEMP/evidence/$name
            log=$out/logs/$name.log
            started=$(date -u +%FT%TZ)
            code=0
            timeout --kill-after=3m 60m bash scripts/e2e/host-records-pod-kind.sh \
              --host "$HOST_KIND" --case "${row%%/*}" --schedule "${row#*/}" \
              ${BASE_IMAGE:+--base-image "$BASE_IMAGE"} --evidence-dir "$dir" \
              < /dev/null > "$log" 2>&1 || code=$?
            verdict=$(jq -r .verdict "$dir/report.json" 2> /dev/null || true)
            case $verdict in
              pass|fail|refused|first-half) ;;
              *) verdict=none ;;
            esac
            case $code:$verdict in
              0:pass) reason=passed ;;
              0:*) reason=no-pass-report ;;
              2:*) reason=refused ;;
              124:*) reason=time-limit ;;
              137:*) reason=killed ;;
              *:none) reason=no-report ;;
              *) reason=failed ;;
            esac
            printf '%s exit=%s verdict=%s reason=%s started=%s ended=%s\n' \
              "$row" "$code" "$verdict" "$reason" "$started" "$(date -u +%FT%TZ)" | tee -a "$out/cases.txt"
            [ "$reason" = passed ] || status=1
            if [ -d "$dir" ]; then
              find "$dir" -name pods.json -exec jq -c --arg row "$row" \
                '{row: $row, file: input_filename, pods: map({generation, uid, pod, image, imageID})}' {} + \
                >> "$out/pods.jsonl" 2>> "$out/logs/pods-summary.log" || true
              rm -rf -- "$dir/stack/bin"
            fi
          done
          exit "$status"

@@BUILD_LOGS@@

@@PODS_SEAL@@

  required:
    if: always()
    needs: [@@WORKING_JOBS@@]
    runs-on: ubuntu-24.04
    timeout-minutes: 2
    steps:
      - name: Require every job
        env:
          RESULTS: ${{ join(needs.*.result, ' ') }}
        run: |
          printf 'results: %s\n' "$RESULTS"
          for result in $RESULTS; do [ "$result" = success ] || exit 1; done
'''
QUALIFY_STEPS = ['encryption', 'binding', 'checkout', 'sources', 'bun', 'dependencies', 'api', 'qualification', 'selection']
PODS_STEPS = ['encryption', 'binding', 'checkout', 'sources', 'disk', 'prerequisites', 'bun', 'dependencies', 'api', 'selection', 'go',
              'programs', 'stamps', 'notices', 'buildx', 'worker', 'kubectl', 'image', 'rows', 'build-logs']


def fail(message):
    raise SystemExit(f'final-pods: {message}')


def run(argv, data=None, env=None):
    given = {'input': data} if data is not None else {'stdin': subprocess.DEVNULL}
    done = subprocess.run(argv, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env, **given)
    if done.returncode != 0:
        fail(f'{" ".join(argv[:6])} ended with {done.returncode}: {done.stderr.strip()}')
    return done.stdout


def git(*args, data=None, env=None):
    return run(['git', '-C', W, *args], data, env)


def commit(value, label):
    if re.fullmatch(r'[0-9a-f]{40}', value) is None:
        fail(f'{label} must be a full lower-case commit SHA, not {value}')
    return git('rev-parse', '--verify', f'{value}^{{commit}}').strip()


def blobs(specs):
    '''Reads every COMMIT:PATH or object id in one git call: a call costs about a second here, and a product has over a hundred sources.'''
    done = subprocess.run(['git', '-C', W, 'cat-file', '--batch'], input=''.join(f'{spec}\n' for spec in specs).encode(),
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if done.returncode != 0:
        fail(f'git cat-file ended with {done.returncode}: {done.stderr.decode().strip()}')
    stream, found = io.BytesIO(done.stdout), {}
    for spec in specs:
        head = stream.readline().decode().rstrip('\n')
        entry = re.fullmatch(r'[0-9a-f]{40} blob ([0-9]+)', head)
        if entry is None:
            fail(f'git has no file {spec}: {head}')
        content = stream.read(int(entry[1]) + 1)
        if len(content) != int(entry[1]) + 1:
            fail(f'git cut {spec} short')
        found[spec] = content[:-1]
    return found


def pod_schedule(source, row):
    case, name = row.split('/')
    found = re.search(rf'case:\s*"{case}",\s*name:\s*"{name}",\s*placement:\s*\[([^\]]*)\]', source)
    return found is not None and '"pod"' in found[1]


def seal(job, steps, public=()):
    '''The last steps of one working job. OUTCOMES names each step's result; `public` adds files that hold no raw evidence.'''
    return SEAL.replace('@@JOB@@', job) \
        .replace('@@OUTCOMES@@', ' '.join(f'{step}=${{{{ steps.{step}.outcome }}}}' for step in steps)) \
        .replace('@@PUBLIC@@', ''.join(f'\n            ${{{{ runner.temp }}}}/{path}' for path in public))


launcher = Path(sys.argv[1]).resolve()
args = sys.argv[2:]
if len(args) != 5 or args[0] not in HOLDS:
    print(USAGE, file=sys.stderr)
    raise SystemExit(2)
host = args[0]
product, driver = commit(args[1], 'PRODUCT_SHA'), commit(args[2], 'QUALIFIED_DRIVER_SHA')
matrix = Path(args[3]).resolve()
base = '' if args[4] == '-' else commit(args[4], 'BASE_SHA')
stem = matrix.stem
rows = matrix.read_text().split()
if re.fullmatch(r'[a-z0-9-]+', stem) is None or not rows or len(rows) != len(set(rows)):
    fail(f'{matrix} must have a plain name and hold distinct rows')
if any(re.fullmatch(r'[a-z0-9-]+/[a-z0-9-]+', row) is None for row in rows):
    fail(f'{matrix} must hold one case/schedule in each line')
measured = [row for row in rows if row.startswith('receipt-time/')]
if measured:
    fail(f'{" ".join(measured)}: the measured workload may not go to a public runner; use the heavy receipt route')
qualifier = QUALIFIER.read_bytes()
if hashlib.sha256(qualifier).hexdigest() != QUALIFIER_SHA256:
    fail(f'{QUALIFIER} is not the qualifier with SHA-256 {QUALIFIER_SHA256}')

# Every problem that the sources show is named at once, before a commit is made.
problems = []
package = {'pi': 'packages/pi-envoy', 'claude': 'packages/claude-envoy'}[host]
product_files = set(git('ls-tree', '-r', '--name-only', product).splitlines())
source_specs = [f'{product}:{path}' for path in sorted(product_files)
                if re.match(rf'{package}/(src|extensions|hooks)/.*\.ts$', path)]
options_spec, host_spec, schedules_spec, agent_spec = (
    f'{driver}:{LIB}/host-records-{name}.ts' for name in ('options', 'host', 'pi-schedules', 'pi-agent'))
runner_spec, omp_spec = f'{driver}:scripts/e2e/host-records-pod-kind.sh', f'{product}:.omp-pin'
pin_spec, kind_spec = f'{product}:packages/daemon/docker/claude-code/package.json', f'{product}:{LIB}/kind-sandbox.sh'
read = {spec: content.decode() for spec, content in blobs(
    [options_spec, host_spec, *([schedules_spec, agent_spec, runner_spec, omp_spec] if host == 'pi' else [pin_spec]),
     *([kind_spec] if base else []), *source_specs]).items()}
options = read[options_spec]
schedules = options if host == 'claude' else read[schedules_spec]
pod_cases = re.search(r'const podCases = \[(.*?)\];', options, re.S)
if pod_cases is None:
    fail('the driver has no podCases list')
for row in rows:
    if not pod_schedule(schedules, row):
        problems.append(f'{row} has no pod placement for {host} in this driver')
    elif f'"{row.split("/")[0]}"' not in pod_cases[1]:
        problems.append(f'{row}: podCases of host-records-options.ts leaves out its case, so the driver refuses it in a pod')
if 'taskScope: true' not in read[host_spec]:
    problems.append("the driver sends no taskScope in the launcher's start command")
if host == 'pi':
    if 'OMP_SESSION_EXCLUSIVE: "1"' not in read[agent_spec]:
        problems.append('the driver starts Oh My Pi without OMP_SESSION_EXCLUSIVE=1')
    # Release 18 prints omp/18.18.6 for 18.18.6-sami.<date>, so a runner that compares the whole pin refuses that image. Release 19.9.0 prints the whole version.
    omp_version = read[omp_spec].strip().rpartition('@')[2]
    if omp_version.startswith('18.') and '-' in omp_version and re.search(r'omp_version=\$\{omp_version##\*@\}\n\s*tr [^\n]* -e "\$omp_version" ', read[runner_spec]):
        problems.append(f"host-records-pod-kind.sh compares what `omp --version` prints ({omp_version.split('-')[0]}) with the whole pin "
                        f'({omp_version}), so every Pi row ends with exit 2 after the image build')
if host == 'claude':
    pinned = json.loads(read[pin_spec])['dependencies']['@anthropic-ai/claude-code']
    if pinned != CLAUDE:
        problems.append(f'the product pins Claude Code {pinned}, not {CLAUDE}')

held_rows = [row for row in rows if row in HOLDS[host]]
hold_ops = sorted({op for row in held_rows for op in HOLDS[host][row].split()})
sources = ''.join(read[spec] for spec in source_specs)
has_seam = 'LEGION_HOST_RECORDS_PROOF_DIR' in sources
if held_rows and not has_seam:
    problems.append(f'the product has no proof seam in {package}; these rows need the held product: {" ".join(held_rows)}')
elif held_rows:
    absent = [op for op in hold_ops if re.search(rf'\(\s*"{op}"', sources) is None]
    if absent:
        problems.append(f'the proof patch of the product has no step {" ".join(absent)}; {" ".join(held_rows)} need them')

base_rows = [row for row in rows if row in BASE_ROWS]
if base_rows and not base:
    problems.append(f'BASE_SHA is needed by {" ".join(base_rows)}')
if base and not base_rows:
    problems.append('no row starts on a base image; pass - as BASE_SHA')
if base and BASE_PULL not in read[kind_spec]:
    problems.append(f'kind-sandbox.sh of the product no longer loads an image with {BASE_PULL}, the call that the base registry is prepared in')

# The driver's files replace the product's own: a driver file that only the product has is removed, and nothing else changes.
entries = {}
for line in git('ls-tree', '-r', driver, '--', 'scripts/e2e').splitlines():
    path = line.split('\t')[1]
    if DRIVER_FILE.search(path) or path in OWN_HELPERS:
        entries[path] = line
removed = sorted(path for path in product_files
                 if path.startswith('scripts/e2e/') and DRIVER_FILE.search(path) and path not in entries)
wanted = git('grep', '-hoE', r'from "\.\./\.\./\.\./packages/[^"]+"', driver, '--', f'{LIB}/host-records*.ts')
for target in sorted({line.split('../../../')[1].rstrip('"') for line in wanted.splitlines()}):
    if not {target, f'{target}.ts', f'{target}/index.ts'} & product_files:
        problems.append(f'the driver imports {target}, which the product does not have')
if problems:
    fail('refused, nothing made or pushed:\n  - ' + '\n  - '.join(problems))

objects = {path: line.split()[2] for path, line in entries.items()}
contents = blobs(sorted(set(objects.values())))
receipt = {
    'host': host, 'matrix': stem, 'rows': rows, 'product': product, 'driver': driver, 'base': base or None, 'holdOps': hold_ops,
    'rawRecipient': RECIPIENT, 'agePackage': AGE_PACKAGE,
    'launcherSHA256': hashlib.sha256(launcher.read_bytes()).hexdigest(), 'runnerQualifierSHA256': QUALIFIER_SHA256,
    'sourceHashRecipe': 'SHA-256 of the exact git blob bytes of each driver file; launcher and qualifier hash their exact file bytes',
    'driverSources': {path: hashlib.sha256(contents[blob]).hexdigest() for path, blob in sorted(objects.items())},
    'removedProductDriverFiles': removed,
}

# A driver qualified on another product can still fit this one; every file that the overlay leaves apart is printed for the caller to judge.
apart = [path for path in git('diff', '--name-only', '--no-renames', product, driver).splitlines()
         if path not in entries and path not in removed]
print(f'{len(entries)} driver files replace the product\'s; {len(removed)} of its own are removed' + ''.join(f'\n  {path}' for path in removed))
print(f'{len(apart)} files outside the overlay differ between {product} and the driver commit' + ''.join(f'\n  {path}' for path in apart))
if held_rows:
    print(f'Held product {product} over {git("rev-parse", f"{product}^").strip()}; held steps: {" ".join(hold_ops)}')
elif has_seam:
    print(f'Note: no row of {stem} needs a hold, yet {product} is a held product, not the final one')

with tempfile.TemporaryDirectory(prefix='final-pods.', dir=T) as work:
    index = dict(os.environ, GIT_INDEX_FILE=f'{work}/index')
    git('read-tree', product, env=index)
    git('update-index', '--index-info', env=index,
        data=''.join(f'{line}\n' for line in [*(f'0 {"0" * 40}\t{path}' for path in removed), *entries.values()]))
    fixture = git('commit-tree', git('write-tree', env=index).strip(), '-p', product, '-m',
                  f'scratch: drive {stem} on real pods with the qualified driver{TRAILERS}').strip()
    branch = f'scratch/INFRA-8612-tester-pods-{stem}-{fixture[:12]}'
    before_pods = ['qualify', *(['base-image'] if base else [])]
    # Blocks that hold marks of their own come first.
    blocks = {
        'BASE_JOB': f'{BASE_JOB.strip(chr(10))}\n\n' if base else '',
        'GET_BASE': GET_BASE.lstrip('\n') if base else '',
        'SERVE_BASE': SERVE_BASE if base else '',
        'QUALIFY_SELECTION': SELECTION.replace('@@SELECT_BASE_IMAGE@@', f"'localhost:5001/legion-worker@sha256:{'0' * 64}'" if base else "''"),
        'PODS_SELECTION': SELECTION.replace('@@SELECT_BASE_IMAGE@@', '${{ env.BASE_IMAGE }}'),
        'QUALIFY_SEAL': seal('qualify', QUALIFY_STEPS, QUALIFY_PUBLIC),
        'SEAL': seal('base-image', BASE_STEPS),
        'PODS_SEAL': seal('pods', [*PODS_STEPS, *(['base'] if base else [])]),
        'START': START, 'SOURCES': SOURCES, 'DEPENDENCIES': DEPENDENCIES, 'QUALIFICATION': QUALIFICATION, 'BUILD_LOGS': BUILD_LOGS,
    }
    values = {
        'BEFORE_PODS': ', '.join(before_pods), 'WORKING_JOBS': ', '.join([*before_pods, 'pods']),
        'BASE_IMAGE': '${{ needs.base-image.outputs.image }}' if base else "''",
        'RECEIPT': json.dumps(receipt, indent=1).replace('\n', f'\n{" " * 10}'),
        'QUALIFIER_HEX': qualifier.hex(), 'QUALIFIER_SHA256': QUALIFIER_SHA256, 'RECIPIENT': RECIPIENT, 'AGE_PACKAGE': AGE_PACKAGE,
        'STEM': stem, 'BRANCH': branch, 'HOST': host, 'PRODUCT': product, 'DRIVER': driver, 'FIXTURE': fixture,
        'BASE': base, 'HOLD_OPS': ' '.join(hold_ops), 'ROWS': ' '.join(rows),
    }
    text = WORKFLOW
    for name, value in blocks.items():
        text = text.replace(f'@@{name}@@', value if name in ('BASE_JOB', 'GET_BASE', 'SERVE_BASE') else value.strip('\n'))
    for name, value in values.items():
        text = text.replace(f'@@{name}@@', value)
    if '@@' in text:
        fail(f'the workflow keeps an unfilled mark: {text[text.index("@@"):][:60]}')
    blob = git('hash-object', '-w', '--stdin', data=text).strip()
    git('update-index', '--add', '--cacheinfo', f'100644,{blob},.github/workflows/tester-final-pods.yaml', env=index)
    workflow = git('commit-tree', git('write-tree', env=index).strip(), '-p', fixture, '-m',
                   f'scratch: run only {stem} in kind{TRAILERS}').strip()

out = T / 'final-pods' / f'{stem}-{fixture[:12]}'
out.mkdir(parents=True)
(out / 'workflow.yaml').write_text(text)
(out / 'binding.json').write_text(json.dumps({
    'host': host, 'matrix': str(matrix), 'rows': rows, 'product': product, 'driver': driver, 'fixture': fixture,
    'workflow': workflow, 'workflowSHA256': hashlib.sha256(text.encode()).hexdigest(), 'branch': branch, 'base': base or None,
    'hold_ops': hold_ops, 'product_has_proof_seam': has_seam, 'differs_outside_overlay': apart, 'driver_files': len(entries),
    'launcherSHA256': receipt['launcherSHA256'], 'qualifierSHA256': QUALIFIER_SHA256, 'recipient': RECIPIENT, 'agePackage': AGE_PACKAGE,
    'driverSources': receipt['driverSources'], 'removedProductDriverFiles': removed,
}, indent=2) + '\n')
print(f'{stem}: {len(rows)} rows, fixture {fixture}, workflow {workflow}\n{out}')
push = ['git', '-C', W, 'push', 'origin', f'{workflow}:refs/heads/{branch}']
if os.environ.get('DRY_RUN') == '1':
    print('Not pushed. To launch exactly this commit:\n' + ' '.join(push))
else:
    run(push)
    print(f'Pushed {branch}')
PY
