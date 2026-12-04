#!/usr/bin/env bash
# Tests for `step-limits.py`: step inventory dispositions (in/out/work), nested and second-checkout
# local actions, step-limit checks against job limits, matrix legs, bounds and computed TSVs,
# network-client fetch mapping, bun-install audit, retry audit, real-tree dispositions, and offline
# negative controls at c49a397a.
#
# Run from anywhere: .github/scripts/step-limits.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
tool="$script_dir/step-limits.py"
fixtures="$script_dir/testdata/step-limits"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# Built at run time so this file holds no path:line text that ci_citations.py reads as a citation.
colon=':'

# fixture <name>: empty miniature repository tree. Echoes its root.
fixture() {
  local root="$work/$1"
  mkdir -p "$root/.github/workflows" "$root/.github/actions" "$root/.github/scripts"
  echo "$root"
}

# run_tool <root> <args...>: sets $out and $status.
run_tool() {
  local root="$1"
  shift
  set +e
  out=$(python3 "$tool" --root "$root" "$@" 2>&1)
  status=$?
  set -e
}

# has_text <text> <fixed string>: true/false for check, matching fixed text.
has_text() { grep -Fq -- "$2" <<<"$1" && echo true || echo false; }

echo "case: each in rule and each out rule gives its disposition"
root=$(fixture all-rules)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Rules
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: 30
    services:
      postgres:
        image: postgres:16
    steps:
      - name: s-checkout
        uses: actions/checkout@v4
      - name: s-cache
        uses: actions/cache@v4
      - name: s-cache-restore
        uses: actions/cache/restore@v4
        with:
          lookup-only: true
      - name: s-download
        uses: actions/download-artifact@v4
      - name: s-setup-go
        uses: actions/setup-go@v5
      - name: s-setup-node
        uses: actions/setup-node@v4
      - name: s-buildx
        uses: docker/setup-buildx-action@v3
      - name: s-codeql
        uses: github/codeql-action/init@v3
      - name: s-apt
        run: sudo apt-get update && sudo apt-get install -y jq
      - name: s-dpkg
        run: sudo dpkg -i pkg.deb
      - name: s-bun-install
        run: bun install --frozen-lockfile
      - name: s-bun-add
        run: bun add foo
      - name: s-playwright
        run: bunx playwright install chromium
      - name: s-npm
        run: npm ci
      - name: s-pip
        run: pip install pytest
      - name: s-uv
        run: uv sync
      - name: s-go-install
        run: go install example.com/tool@latest
      - name: s-go-mod
        run: go mod download
      - name: s-mise
        run: mise install
      - name: s-cache-save
        uses: actions/cache/save@v4
      - name: s-upload
        uses: actions/upload-artifact@v4
      - name: s-lockfile-only
        run: bun install --lockfile-only
      - name: s-docker-login
        uses: docker/login-action@v3
      - name: s-docker-build-push
        uses: docker/build-push-action@v6
      - name: s-work
        run: go test ./...
YAML
run_tool "$root" list
check "exits 0" "$(is "$status" 0)"
check "actions/checkout is in" "$(contains "$out" '^in:uses:actions/checkout	.*	s-checkout	')"
check "actions/cache is in" "$(contains "$out" '^in:uses:actions/cache	.*	s-cache	')"
check "actions/cache/restore lookup-only is in" "$(contains "$out" '^in:uses:actions/cache/restore	.*	s-cache-restore	')"
check "actions/download-artifact is in" "$(contains "$out" '^in:uses:actions/download-artifact	.*	s-download	')"
check "actions/setup-go is in" "$(contains "$out" '^in:uses:actions/setup-go	.*	s-setup-go	')"
check "actions/setup-node is in" "$(contains "$out" '^in:uses:actions/setup-node	.*	s-setup-node	')"
check "docker/setup-buildx-action is in" "$(contains "$out" '^in:uses:docker/setup-buildx-action	.*	s-buildx	')"
check "github/codeql-action/init is in" "$(contains "$out" '^in:uses:github/codeql-action/init	.*	s-codeql	')"
check "apt-get is in" "$(contains "$out" '^in:run:apt-get	.*	s-apt	')"
check "dpkg -i is in" "$(contains "$out" '^in:run:dpkg	.*	s-dpkg	')"
check "bun install is in" "$(contains "$out" '^in:run:bun-install	.*	s-bun-install	')"
check "bun add is in" "$(contains "$out" '^in:run:bun-add	.*	s-bun-add	')"
check "bunx playwright install is in" "$(contains "$out" '^in:run:playwright-install	.*	s-playwright	')"
check "npm ci is in" "$(contains "$out" '^in:run:npm-install	.*	s-npm	')"
check "pip install is in" "$(contains "$out" '^in:run:pip-install	.*	s-pip	')"
check "uv sync is in" "$(contains "$out" '^in:run:uv-install	.*	s-uv	')"
check "go install is in" "$(contains "$out" '^in:run:go-install	.*	s-go-install	')"
check "go mod download is in" "$(contains "$out" '^in:run:go-mod-download	.*	s-go-mod	')"
check "mise install is in" "$(contains "$out" '^in:run:mise-install	.*	s-mise	')"
check "actions/cache/save is out" "$(contains "$out" '^out:uses:actions/cache/save	.*	s-cache-save$')"
check "actions/upload-artifact is out" "$(contains "$out" '^out:uses:actions/upload-artifact	.*	s-upload$')"
check "bun install --lockfile-only is out" "$(contains "$out" '^out:run:bun-lockfile-only	.*	s-lockfile-only$')"
check "docker/login-action is out" "$(contains "$out" '^out:uses:docker/login-action	.*	s-docker-login$')"
check "docker/build-push-action is out" "$(contains "$out" '^out:uses:docker/build-push-action	.*	s-docker-build-push$')"
check "go test is work" "$(contains "$out" '^work	.*	s-work$')"

echo "case: a restore inside a local action makes the calling step in"
root=$(fixture nested-action)
mkdir -p "$root/.github/actions/outer" "$root/.github/actions/inner"
cat > "$root/.github/actions/inner/action.yml" <<'YAML'
name: Inner
runs:
  using: composite
  steps:
    - uses: actions/cache/restore@v4
YAML
cat > "$root/.github/actions/outer/action.yml" <<'YAML'
name: Outer
runs:
  using: composite
  steps:
    - uses: ./.github/actions/inner
YAML
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Nested
on: push
jobs:
  check:
    runs-on: ubuntu-24.04
    timeout-minutes: 15
    steps:
      - name: Run outer check
        uses: ./.github/actions/outer
YAML
run_tool "$root" list
check "exits 0" "$(is "$status" 0)"
check "calling step is in via nested restore" "$(contains "$out" '^in:action:outer:action:inner:uses:actions/cache/restore	.*	Run outer check	')"

echo "case: an action from a second checkout is followed"
root=$(fixture second-checkout)
mkdir -p "$root/.github/actions/install-tool"
cat > "$root/.github/actions/install-tool/action.yml" <<'YAML'
name: Install tool
runs:
  using: composite
  steps:
    - shell: bash
      run: ci_tools_fetch tool "$RUNNER_TEMP/tool"
YAML
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Fallback
on: push
jobs:
  fallback:
    runs-on: ubuntu-24.04
    timeout-minutes: 20
    steps:
      - name: Base tool install
        uses: ./base/.github/actions/install-tool
YAML
run_tool "$root" list
check "exits 0" "$(is "$status" 0)"
check "second-checkout action is followed and classed in" "$(contains "$out" '^in:action:install-tool:fetch:read:call:ci_tools_fetch	.*	Base tool install	')"

echo "case: a step with no limit fails check"
root=$(fixture no-limit)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - name: Checkout tree
        uses: actions/checkout@v4
YAML
run_tool "$root" check
check "exits 1" "$(is "$status" 1)"
check "names the step with no limit" "$(has_text "$out" "Checkout tree")"
check "says no limit" "$(has_text "$out" "no limit")"

echo "case: an 11-minute limit in a 10-minute job fails check"
root=$(fixture over-job-limit)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - name: Restore cache
        timeout-minutes: 11
        uses: actions/cache/restore@v4
YAML
run_tool "$root" check
check "exits 1" "$(is "$status" 1)"
check "names the step and both limits" "$(has_text "$out" "limit 11m is not at least 1 minute below smallest applicable job limit 10m")"

echo "case: a limit below the job's but not the computed value fails check"
root=$(fixture tsv-mismatch)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: 20
    steps:
      - id: checkout
        name: Checkout
        timeout-minutes: 5
        uses: actions/checkout@v4
      - id: restore
        name: Restore
        timeout-minutes: 3
        uses: actions/cache/restore@v4
YAML
cat > "$root/limits.tsv" <<'TSV'
key	limit_minutes	rule
.github/workflows/ci.yaml::build::id:checkout::1	2	1.5x
TSV
run_tool "$root" check --limits "$root/limits.tsv"
check "exits 1" "$(is "$status" 1)"
check "refuses step whose limit differs from TSV" "$(has_text "$out" "limit 5m differs from computed 2m")"
check "refuses step absent from TSV" "$(has_text "$out" "key is not present in")"
cat > "$root/limits-match.tsv" <<'TSV'
key	limit_minutes	rule
.github/workflows/ci.yaml::build::id:checkout::1	5	1.5x
.github/workflows/ci.yaml::build::id:restore::1	3	1.5x
TSV
run_tool "$root" check --limits "$root/limits-match.tsv"
check "passes when every in-step matches TSV" "$(is "$status" 0)"

echo "case: a bounded step's limit below its bound fails check"
root=$(fixture under-bound)
cat > "$root/.github/scripts/install-frozen-bun.sh" <<'SH'
#!/usr/bin/env bash
bun install --frozen-lockfile
SH
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: 15
    steps:
      - name: Frozen install
        timeout-minutes: 3
        run: .github/scripts/install-frozen-bun.sh 90
YAML
run_tool "$root" check
check "exits 1 for 3m under 200s (4m) bound" "$(is "$status" 1)"
check "names bound minimum 4m" "$(has_text "$out" "limit 3m is below bound install-frozen-bun.sh 90 (200s -> min 4m)")"

echo "case: a job with no timeout-minutes is 360"
root=$(fixture default-360)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - name: Checkout
        timeout-minutes: 359
        uses: actions/checkout@v4
YAML
run_tool "$root" list
check "list prints 360m(default)" "$(has_text "$out" "job=360m(default)")"
run_tool "$root" check
check "359m passes in default 360m job" "$(is "$status" 0)"
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - name: Checkout
        timeout-minutes: 360
        uses: actions/checkout@v4
YAML
run_tool "$root" check
check "360m fails in default 360m job" "$(is "$status" 1)"
check "names 360m job limit" "$(has_text "$out" "smallest applicable job limit 360m")"

echo "case: a common limit must fit the smallest leg"
root=$(fixture smallest-leg)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Matrix
on: push
jobs:
  repeat:
    runs-on: ubuntu-24.04
    timeout-minutes: ${{ matrix.job_minutes }}
    strategy:
      matrix:
        lane: [web-cold, harness]
        include:
          - lane: web-cold
            job_minutes: 10
          - lane: harness
            job_minutes: 140
    steps:
      - name: Checkout
        timeout-minutes: 11
        uses: actions/checkout@v4
YAML
run_tool "$root" check
check "11m fails against 10m and 140m legs" "$(is "$status" 1)"
check "names 10m smallest leg" "$(has_text "$out" "smallest applicable job limit 10m")"

echo "case: an expression limit that cannot be resolved fails check"
root=$(fixture unresolved-expr)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Unresolved
on: workflow_dispatch
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: ${{ inputs.custom_timeout }}
    steps:
      - name: Checkout
        timeout-minutes: 2
        uses: actions/checkout@v4
YAML
run_tool "$root" list
check "list prints unresolved" "$(has_text "$out" "job=unresolved")"
run_tool "$root" check
check "check exits 1 on unresolved expression" "$(is "$status" 1)"
check "names unresolved" "$(has_text "$out" "unresolved")"

echo "case: a fetch line no rule maps fails fetches"
root=$(fixture unmapped-fetch)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: curl -fsSL https://example.com/tool.tgz -o tool.tgz
YAML
run_tool "$root" fetches
check "exits 1" "$(is "$status" 1)"
check "reports unmapped curl line" "$(has_text "$out" "FAIL:unmapped")"

echo "case: a git fetch line the table does not map fails fetches"
root=$(fixture unmapped-git-fetch)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: git fetch origin main
YAML
run_tool "$root" fetches
check "exits 1" "$(is "$status" 1)"
check "reports unmapped git fetch" "$(has_text "$out" "git fetch origin main")"

echo 'case: an unwrapped `git -C <dir> fetch` fails fetches'
root=$(fixture git-cap-c-fetch)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: git -C "$history" fetch origin main
YAML
run_tool "$root" fetches
check "exits 1" "$(is "$status" 1)"
check "reports git -C fetch" "$(has_text "$out" 'git -C "$history" fetch origin main')"

echo 'case: an unwrapped `git -c <name>=<value> ls-remote` fails fetches'
root=$(fixture git-low-c-lsremote)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: git -c core.sshCommand=true ls-remote origin refs/heads/main
YAML
run_tool "$root" fetches
check "exits 1" "$(is "$status" 1)"
check "reports git -c ls-remote" "$(has_text "$out" "git -c core.sshCommand=true ls-remote")"

echo "case: a subcommand of a listed client that no rule maps fails fetches"
root=$(fixture unmapped-subcommand)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: |
          crane blob ghcr.io/example/img@sha256:0000
          oras pull ghcr.io/example/img:latest
YAML
run_tool "$root" fetches
check "exits 1" "$(is "$status" 1)"
check "fails on crane blob" "$(has_text "$out" "crane blob ghcr.io/example/img")"
check "fails on oras pull" "$(has_text "$out" "oras pull ghcr.io/example/img")"

echo "case: a client named in an argument array is found"
root=$(fixture arg-array)
cat > "$root/.github/scripts/read-image.py" <<'PY'
import subprocess
CRANE_CONFIG = ("crane", "config", "--platform", "linux/amd64")
subprocess.run(CRANE_CONFIG)
PY
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: python3 .github/scripts/read-image.py
YAML
run_tool "$root" fetches
check "exits 1" "$(is "$status" 1)"
check "finds crane inside tuple array" "$(has_text "$out" 'CRANE_CONFIG = ("crane", "config"')"

echo "case: an unwrapped urlopen in a reached script fails fetches"
root=$(fixture unwrapped-urlopen)
cat > "$root/.github/scripts/fetch-meta.py" <<'PY'
import urllib.request
with urllib.request.urlopen("https://example.com/meta.json") as r:
    print(r.read())
PY
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: python3 .github/scripts/fetch-meta.py
YAML
run_tool "$root" fetches
check "exits 1" "$(is "$status" 1)"
check "reports urlopen in reached script" "$(has_text "$out" "urllib.request.urlopen")"

echo "case: a fetch( in a reached .ts script fails fetches"
root=$(fixture reached-ts-fetch)
mkdir -p "$root/scripts"
cat > "$root/scripts/read-api.ts" <<'TS'
const res = await fetch("https://example.com/data");
console.log(res.status);
TS
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: bun scripts/read-api.ts
YAML
run_tool "$root" fetches
check "exits 1" "$(is "$status" 1)"
check "reports fetch( in reached .ts script" "$(has_text "$out" "scripts/read-api.ts${colon}1")"

echo "case: a script no step reaches is not listed"
root=$(fixture unreached-script)
mkdir -p "$root/scripts"
cat > "$root/scripts/local-only.sh" <<'SH'
#!/usr/bin/env bash
curl -fsSL https://example.com/unused
SH
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: echo hello
YAML
run_tool "$root" fetches
check "exits 0" "$(is "$status" 0)"
check "does not list unreached script" "$(is "$(has_text "$out" "local-only.sh")" false)"

echo "case: a message that names a client passes only through its table row"
root=$(fixture message-needs-table)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: echo "Read it with crane digest ghcr.io/example/img"
YAML
run_tool "$root" fetches
check "exits 1 for untabled message" "$(is "$status" 1)"
check "flags the untabled message line" "$(has_text "$out" "Read it with crane digest")"

echo "case: a write of a listed client is no read"
root=$(fixture client-writes)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Release
on: workflow_dispatch
jobs:
  push:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - name: Tag and index
        run: |
          crane tag ghcr.io/example/img@sha256:0000 v1
          docker buildx imagetools create --tag ghcr.io/example/img:v1 ghcr.io/example/img@sha256:0000
YAML
run_tool "$root" fetches
check "fetches exits 0 on writes" "$(is "$status" 0)"
check "classes crane tag as write" "$(has_text "$out" "write:crane-write")"
check "classes imagetools create as write" "$(has_text "$out" "write:buildx-imagetools-create")"
run_tool "$root" list
check "write-only step is work, not in" "$(contains "$out" '^work	.*	Tag and index$')"

echo "case: an unwrapped frozen install fails bun-installs"
root=$(fixture unwrapped-bun)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: bun install --frozen-lockfile
YAML
run_tool "$root" bun-installs
check "exits 1" "$(is "$status" 1)"
check "flags unwrapped frozen install" "$(has_text "$out" "FAIL:unwrapped-frozen")"

echo "case: a lockfile-only check passes bun-installs"
root=$(fixture lockfile-only-bun)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Lint
on: push
jobs:
  lint:
    runs-on: ubuntu-24.04
    steps:
      - run: bun install --lockfile-only
YAML
run_tool "$root" bun-installs
check "exits 0" "$(is "$status" 0)"
check "classes as lockfile-only" "$(has_text "$out" "lockfile-only")"

echo "case: a retry around a test fails retries"
root=$(fixture retry-test)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Test
on: push
jobs:
  test:
    runs-on: ubuntu-24.04
    steps:
      - name: Flaky loop
        run: |
          for attempt in 1 2 3; do
            go test ./... && break
          done
      - name: Gh read test
        run: gh_read bun test scripts/foo
YAML
run_tool "$root" retries
check "exits 1" "$(is "$status" 1)"
check "flags attempt loop around go test" "$(contains "$out" '^FAIL:test-retry	attempt-loop	.*go test')"
check "flags gh_read around bun test" "$(contains "$out" '^FAIL:test-retry	gh_read	.*bun test')"

# ---------------------------------------------------------------------------
# Rows on the real working tree (computed once for speed)
# ---------------------------------------------------------------------------
run_tool "$repo_root" list
real_list="$out"
real_list_status="$status"

echo "case: install-gotestsum's step is in through ci_tools_fetch"
check "real list exits 0" "$(is "$real_list_status" 0)"
check "install-gotestsum step is in via ci_tools_fetch" \
  "$(contains "$real_list" '^in:action:install-gotestsum:fetch:read:call:ci_tools_fetch	\.github/workflows/ci-job-envoy-go\.yaml::')"

echo "case: install-elan's and install-model-tools' steps are in through their install.sh"
check "install-elan is in through install.sh" \
  "$(contains "$real_list" '^in:action:install-elan:script:\.github/actions/install-elan/install\.sh:fetch:read:call:ci_tools_fetch	')"
check "install-model-tools is in through install.sh" \
  "$(contains "$real_list" '^in:action:install-model-tools:script:\.github/actions/install-model-tools/install\.sh:fetch:read:call:ci_tools_fetch	')"

echo "case: the stage step of ci-tools-proof.sh is in"
check "stage step of ci-job-tool-fallback.yaml is in" \
  "$(contains "$real_list" '^in:script:\.github/scripts/ci-tools-proof\.sh:.*	\.github/workflows/ci-job-tool-fallback\.yaml::tool-fallback::.*	Stage the correct bytes of every row a case serves, before the fault	')"

echo "case: a publish step's skopeo inspect read is in"
check "image-candidate push step is in" \
  "$(contains "$real_list" '^in:fetch:unmapped	\.github/workflows/image-candidate\.yaml::listener::.*	Push the candidate	')"
check "release-envoy-listener push step is in" \
  "$(contains "$real_list" '^in:fetch:unmapped	\.github/workflows/release-envoy-listener\.yaml::docker_push::.*	Push the archive by its digest	')"

echo "case: browser-image's crane manifest step is in"
check "browser-image Tag and record step is in" \
  "$(contains "$real_list" '^in:fetch:unmapped	\.github/workflows/browser-image\.yaml::build::.*	Tag and record the image this run leaves	')"

echo "case: release-envoy-listener's buildx imagetools inspect steps are in"
check "image_index Create the image index step is in" \
  "$(contains "$real_list" '^in:fetch:unmapped	\.github/workflows/release-envoy-listener\.yaml::image_index::.*	Create the image index	')"
check "release_publish Determine latest step is in" \
  "$(contains "$real_list" '^in:fetch:unmapped	\.github/workflows/release-envoy-listener\.yaml::release_publish::.*	Determine latest	')"

echo "case: a step that runs release-push.sh is in"
check "release.yaml step running release-push.sh is in" \
  "$(contains "$real_list" '^in:script:\.github/scripts/release-push\.sh:.*	\.github/workflows/release\.yaml::')"

echo "case: a script reached through source is followed"
root=$(fixture sourced-script)
cat > "$root/.github/scripts/lib-fetch.sh" <<'SH'
#!/usr/bin/env bash
do_fetch() {
  ci_tools_fetch tool "$1"
}
SH
cat > "$root/.github/scripts/entry.sh" <<'SH'
#!/usr/bin/env bash
source "$(dirname "$0")/lib-fetch.sh"
do_fetch /tmp/out
SH
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - name: Run entry
        run: .github/scripts/entry.sh
YAML
run_tool "$root" list
check "sourced helper makes calling step in" "$(contains "$out" '^in:script:\.github/scripts/lib-fetch\.sh:fetch:read:call:ci_tools_fetch	.*	Run entry	')"
check "on real tree check-pr-text.sh sources gh-read.sh and is in" \
  "$(contains "$real_list" '^in:script:\.github/scripts/check-pr-text\.sh:.*	\.github/workflows/pr-title\.yaml::')"

echo "case: a test file is not followed"
root=$(fixture ignore-test-file)
cat > "$root/.github/scripts/sample.test.sh" <<'SH'
#!/usr/bin/env bash
curl -fsSL https://example.com/fake
SH
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Test
on: push
jobs:
  test:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - name: Run harness
        run: .github/scripts/sample.test.sh
YAML
run_tool "$root" list
check "test harness step is work, not in" "$(contains "$out" '^work	.*	Run harness$')"
run_tool "$root" fetches
check "test file curl is not listed by fetches" "$(is "$status" 0)"
check "on real tree ci-job-test.yaml check-ci-images.test.sh step is work" \
  "$(contains "$real_list" '^work	\.github/workflows/ci-job-test\.yaml::test::.*	Test the CI image check$')"

# ---------------------------------------------------------------------------
# Offline negative controls on committed c49a397a fixtures
# ---------------------------------------------------------------------------
parent_root="$fixtures/c49a397a"
run_tool "$parent_root" fetches
parent_fetches="$out"
parent_fetches_status="$status"

echo "case: a direct docker pull in a workflow fails fetches"
check "c49a397a fetches exits 1" "$(is "$parent_fetches_status" 1)"
check "names dispatch-browser.yaml direct docker pull" \
  "$(contains "$parent_fetches" "^FAIL:unmapped	\.github/workflows/dispatch-browser\.yaml${colon}[0-9][0-9]*	.*docker pull ghcr\.io/")"

echo "case: the signing key's curl in a workflow fails fetches"
check "names ci-job-daemon-go.yaml signing key curl" \
  "$(contains "$parent_fetches" "^FAIL:unmapped	\.github/workflows/ci-job-daemon-go\.yaml${colon}[0-9][0-9]*	.*curl -fsSL --retry 3 --retry-all-errors -o /etc/apt/keyrings/pgdg\.asc")"

echo "case: a skopeo inspect loop that tries a denial again fails fetches"
check "names image-candidate.yaml skopeo inspect --raw" \
  "$(contains "$parent_fetches" "^FAIL:unmapped	\.github/workflows/image-candidate\.yaml${colon}[0-9][0-9]*	.*skopeo inspect --raw")"
check "names release-envoy-listener.yaml skopeo inspect --raw" \
  "$(contains "$parent_fetches" "^FAIL:unmapped	\.github/workflows/release-envoy-listener\.yaml${colon}[0-9][0-9]*	.*skopeo inspect --raw")"

echo "case: a bare crane manifest fails fetches"
check "names browser-image.yaml crane manifest" \
  "$(contains "$parent_fetches" "^FAIL:unmapped	\.github/workflows/browser-image\.yaml${colon}[0-9][0-9]*	.*crane manifest")"

echo "case: a bare buildx imagetools inspect fails fetches"
check "names release-envoy-listener.yaml buildx imagetools inspect" \
  "$(contains "$parent_fetches" "^FAIL:unmapped	\.github/workflows/release-envoy-listener\.yaml${colon}[0-9][0-9]*	.*docker buildx imagetools inspect")"
echo "case: the real tree at the parent fails check"
run_tool "$parent_root" check
check "check exits 1 at c49a397a" "$(is "$status" 1)"
check "names Pull test container images of ci-job-envoy-go.yaml#envoy-go-legs" \
  "$(has_text "$out" ".github/workflows/ci-job-envoy-go.yaml#envoy-go-legs")"
check "names Pull test container images of ci-job-envoy-go.yaml#envoy-go-alone" \
  "$(has_text "$out" ".github/workflows/ci-job-envoy-go.yaml#envoy-go-alone")"
check "names Pull test container images of ci-job-envoy-go.yaml#envoy-go-natslive" \
  "$(has_text "$out" ".github/workflows/ci-job-envoy-go.yaml#envoy-go-natslive")"
check "names Pull test container images display name" \
  "$(has_text "$out" "(Pull test container images)")"

summary "step-limits.py"
