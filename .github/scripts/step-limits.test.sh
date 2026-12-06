#!/usr/bin/env bash
# Tests for `step-limits.py`: step inventory dispositions (in/out/work), nested and second-checkout
# local actions, step-limit checks against job limits, matrix legs, bounds and computed TSVs,
# network-client fetch mapping, bun-install audit, retry audit, the reads that make a step in and
# e2e.yaml's legs on committed trees, list over the real tree, offline negative controls at
# c49a397a, the second paths and their guards (`pairs`, on a committed tree of its own and on copies
# of it with one rule broken, at c49a397a, and once over the real tree), and the
# reading: the join of captured runs, `limits` and `audit` over them, laid out as a `read` cache.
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

# with_sl [args...]: run the Python program on stdin with the owning modules imported normally.
# `sl` is step_limits_sizing; `bounds`, `inventory` and `api` are the corresponding modules.
with_sl() {
  PYTHONDONTWRITEBYTECODE=1 python3 -c '
import sys
from pathlib import Path

sys.path.insert(0, sys.argv[1])
import step_limits_bounds as bounds
import step_limits_inventory as inventory
import step_limits_read as api
import step_limits_sizing as sl
program = sys.stdin.read()
sys.argv = sys.argv[1:]
exec(compile(program, "<stdin>", "exec"), globals())
' "$script_dir" "$@"
}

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

echo "case: a fetch in a heredoc an interpreter runs makes its step in, and one in a data heredoc does not"
root=$(fixture heredocs)
cat > "$root/.github/scripts/read-label.sh" <<'SH'
#!/usr/bin/env bash
PYTHONDONTWRITEBYTECODE=1 python3 - "$1" <<'PY'
import sys
import urllib.request
urllib.request.urlopen(sys.argv[1])
PY
SH
cat > "$root/.github/scripts/write-help.sh" <<'SH'
#!/usr/bin/env bash
cat > help.txt <<EOF
Read it again with curl -fsSL https://example.com/help
EOF
SH
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Heredocs
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - name: Read the label
        run: .github/scripts/read-label.sh https://example.com/label
      - name: Write the help
        run: .github/scripts/write-help.sh
YAML
run_tool "$root" list
check "the step whose script hands python3 a program that reads the network is in" \
  "$(contains "$out" '^in:script:\.github/scripts/read-label\.sh:fetch:unmapped	.*	Read the label	')"
check "the step whose script writes a heredoc that names curl is work" "$(contains "$out" '^work	.*	Write the help$')"

echo 'case: a here-string or a <<NAME inside quotes starts no heredoc'
root=$(fixture no-heredoc)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Not heredocs
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - name: After a here-string
        run: |
          tr a b <<< foo
          curl -fsSL https://example.com/a -o a
      - name: After an output delimiter
        run: |
          echo "notes<<NOTES" >> "$GITHUB_OUTPUT"
          curl -fsSL https://example.com/b -o b
YAML
run_tool "$root" list
check "the line after a here-string is read" "$(contains "$out" '^in:fetch:unmapped	.*	After a here-string	')"
check "the line after a quoted <<NAME is read" "$(contains "$out" '^in:fetch:unmapped	.*	After an output delimiter	')"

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

echo "case: a step whose only limit is its command's bound fails check"
root=$(fixture bound-only)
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
        run: .github/scripts/install-frozen-bun.sh 90
YAML
run_tool "$root" list
check "list prints the command's bound" "$(contains "$out" '	Frozen install	limit=bound:4m(200s)	job=15m$')"
run_tool "$root" check
check "check exits 1" "$(is "$status" 1)"
check "it names the step as one with no limit, its command's bound none of its own" \
  "$(has_text "$out" "(Frozen install) [.github/workflows/ci.yaml::build::run:.github/scripts/install-frozen-bun.sh 90::1]: no limit (job limit 15m); its command's bound (install-frozen-bun.sh 90) is none of its own")"

echo "case: a timeout-minutes of 0 is no limit"
root=$(fixture zero-limit)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - name: Checkout tree
        timeout-minutes: 0
        uses: actions/checkout@v4
YAML
run_tool "$root" check
check "check exits 1" "$(is "$status" 1)"
check "it refuses the 0" "$(has_text "$out" "(Checkout tree) [.github/workflows/ci.yaml::build::uses:actions/checkout::1]: step timeout-minutes is unresolved")"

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

echo "case: a matrix of include alone makes each entry a leg"
root=$(fixture include-legs)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Matrix
on: push
jobs:
  harness:
    name: harness / ${{ matrix.leg }}
    runs-on: ubuntu-24.04
    timeout-minutes: ${{ matrix.t }}
    strategy:
      matrix:
        include:
          - leg: live-rig-smoke
            t: 18
          - leg: pane-drivers
            t: 40
    steps:
      - uses: actions/checkout@v4
        timeout-minutes: 20
YAML
run_tool "$root" list
check "both entries' job limits are listed" "$(has_text "$out" "job=18m,40m")"
run_tool "$root" check
check "20 minutes does not fit the 18-minute leg" "$(has_text "$out" "smallest applicable job limit 18m")"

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

echo 'case: a `git clone` of a remote into a local path fails fetches'
root=$(fixture clone-into-path)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: |
          git clone --branch main "$remote" /tmp/dir
          git clone /srv/mirror.git /tmp/copy
YAML
run_tool "$root" fetches
check "exits 1" "$(is "$status" 1)"
check "fails on the clone of the remote" "$(contains "$out" '^FAIL:unmapped	.*	git clone --branch main "\$remote" /tmp/dir$')"
check "classes the clone of a local path as local" "$(contains "$out" '^no-network:local-clone	.*	git clone /srv/mirror\.git /tmp/copy$')"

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
check "fails on crane blob" "$(contains "$out" '^FAIL:unmapped	.*	crane blob ghcr\.io/example/img')"
check "fails on oras pull" "$(contains "$out" '^FAIL:unmapped	.*	oras pull ghcr\.io/example/img')"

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
check "classes as lockfile-only" "$(contains "$out" "^lockfile-only	\.github/workflows/ci\.yaml${colon}[0-9]*	- run: bun install --lockfile-only$")"

echo "case: bun-installs reads nothing Python cached under __pycache__"
root=$(fixture pycache)
mkdir -p "$root/.github/scripts/__pycache__"
printf 'bun install --frozen-lockfile\n' > "$root/.github/scripts/__pycache__/helper.cpython-313.pyc"
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: echo hello
YAML
run_tool "$root" bun-installs
check "exits 0" "$(is "$status" 0)"
check "lists nothing of the cache" "$(is "$(has_text "$out" "__pycache__")" false)"
check "and counts no install" "$(contains "$out" '^# 0 unwrapped frozen bun installs (0 total)$')"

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

echo "case: a retry around a test in an action's script fails retries"
root=$(fixture retry-action-script)
mkdir -p "$root/.github/actions/check"
cat > "$root/.github/actions/check/check.sh" <<'SH'
#!/usr/bin/env bash
for attempt in 1 2 3; do
  bun test && break
done
SH
run_tool "$root" retries
check "exits 1" "$(is "$status" 1)"
check "flags the attempt loop of the action's script around bun test" \
  "$(contains "$out" "^FAIL:test-retry	attempt-loop	\.github/actions/check/check\.sh${colon}2	.*bun test")"

echo "case: a test retry is detected when its counter is not named attempt"
root=$(fixture retry-counter)
cat > "$root/.github/scripts/retry.sh" <<'SH'
#!/usr/bin/env bash
for retry in 1 2 3; do
  go test ./... && break
done
SH
run_tool "$root" retries
check "rejects the loop that repeats go test after failure" "$(is "$status" 1)"

echo "case: a loop of any form that repeats a test on its status fails retries, and one that does not passes"
root=$(fixture retry-forms)
cat > "$root/.github/scripts/until.sh" <<'SH'
#!/usr/bin/env bash
until bun test; do sleep 1; done
SH
cat > "$root/.github/scripts/status.sh" <<'SH'
#!/usr/bin/env bash
while true; do
  if .github/scripts/x.test.sh; then
    break
  fi
done
SH
cat > "$root/.github/scripts/retry.py" <<'PY'
import subprocess
for n in range(3):
    if subprocess.run(["go", "test", "./..."]).returncode == 0:
        break
PY
run_tool "$root" retries
check "exits 1" "$(is "$status" 1)"
check "flags the until loop whose condition is the test" \
  "$(contains "$out" "^FAIL:test-retry	attempt-loop	\.github/scripts/until\.sh${colon}2	")"
check "flags the while loop that breaks when the test passes" \
  "$(contains "$out" "^FAIL:test-retry	attempt-loop	\.github/scripts/status\.sh${colon}2	")"
check "flags the Python loop that breaks when its go test passes" \
  "$(contains "$out" "^FAIL:test-retry	attempt-loop	\.github/scripts/retry\.py${colon}2	")"
root=$(fixture retry-forms-not)
cat > "$root/.github/scripts/each.sh" <<'SH'
#!/usr/bin/env bash
for pkg in a b; do
  go test "./$pkg" || failed=1
done
for n in 1 2 3; do
  curl -fsS https://example.com/x && break
done
for f in *.test.sh; do [ -x "$f" ] || continue; "./$f"; done
SH
cat > "$root/.github/scripts/names.py" <<'PY'
for script in scripts:
    if script.endswith(".test.sh"):
        continue
PY
run_tool "$root" retries
check "passes a loop that runs each test once, a fetch's retry, and a loop that only names a test" \
  "$(is "$status|$(has_text "$out" FAIL)" '0|false')"

echo "case: a test retry written on a step's one-line run fails retries"
# The same loops as above, but as a workflow step's or a composite action step's `run:` value on
# the key's own line, the form a short step takes.
root=$(fixture retry-one-line-run)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Test
on: push
jobs:
  test:
    runs-on: ubuntu-24.04
    steps:
      - name: Flaky loop
        run: until bun test; do sleep 1; done
      - run: for retry in 1 2 3; do go test ./... && break; done
YAML
mkdir -p "$root/.github/actions/check"
cat > "$root/.github/actions/check/action.yml" <<'YAML'
name: Check
runs:
  using: composite
  steps:
    - shell: bash
      run: while ! .github/scripts/x.test.sh; do sleep 1; done
YAML
run_tool "$root" retries
check "exits 1" "$(is "$status" 1)"
check "flags the workflow step's until loop" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/workflows/ci\.yaml${colon}8	")"
check "flags the workflow step's for loop that breaks when go test passes" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/workflows/ci\.yaml${colon}9	")"
check "flags the action step's while loop" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/actions/check/action\.yml${colon}6	")"

echo "case: a test retry that starts after another command on its line fails retries"
# The loops above start their line. A loop after `cd <dir> &&`, after `set -e;`, inside a
# subshell, or inside `bash -c` under a `timeout` is the same retry construct, and the form a step
# takes when it must first change directory or bound the whole loop. The loops that run each test
# once, or repeat a fetch, after the same prefixes pass.
root=$(fixture retry-after-a-command)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Test
on: push
jobs:
  test:
    runs-on: ubuntu-24.04
    steps:
      - run: cd packages/x && until bun test; do sleep 1; done
      - run: |
          set -e; for n in 1 2 3; do go test ./... && break; done
      - run: |
          (while ! .github/scripts/x.test.sh; do sleep 1; done)
      - run: timeout 600 bash -c 'until bun test; do sleep 1; done'
      - run: cd packages/x && for f in a b; do go test ./$f; done
      - run: cd packages/x && until curl -fsS https://example.com/x; do sleep 1; done
YAML
cat > "$root/.github/scripts/again.sh" <<'SH'
#!/usr/bin/env bash
cd packages/x && until go test ./...; do sleep 1; done
SH
run_tool "$root" retries
check "exits 1" "$(is "$status" 1)"
check "flags the loop after cd on a one-line run" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/workflows/ci\.yaml${colon}7	")"
check "flags the loop after set -e in a block" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/workflows/ci\.yaml${colon}9	")"
check "flags the loop in a subshell" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/workflows/ci\.yaml${colon}11	")"
check "flags the loop inside bash -c" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/workflows/ci\.yaml${colon}12	")"
check "flags the loop after cd in a script" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/scripts/again\.sh${colon}2	")"
check "passes the loop that runs each test once and the fetch retry" \
  "$(is "$(grep -c -E "^FAIL:.*ci\.yaml${colon}(13|14)	" <<<"$out" || true)" 0)"

echo "case: a loop that repeats gotestsum, playwright test or vitest on its status fails retries, and one that names gotestsum as a tool passes"
# The three test commands beside go test, bun test and a *.test.sh, each repeated on a step's
# one-line run: until it passes, or until it passes and breaks, and gotestsum also under timeout.
# A gotestsum among a list's words or as another command's argument names a tool and runs no test.
root=$(fixture retry-test-runners)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Test
on: push
jobs:
  test:
    runs-on: ubuntu-24.04
    steps:
      - run: until gotestsum --format testname -- ./...; do sleep 1; done
      - run: for n in 1 2 3; do bunx playwright test && break; done
      - run: while ! bunx vitest run; do sleep 1; done
      - run: until timeout 600 gotestsum -- ./...; do sleep 1; done
YAML
run_tool "$root" retries
check "exits 1" "$(is "$status" 1)"
check "flags the until loop whose condition is gotestsum" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/workflows/ci\.yaml${colon}7	")"
check "flags the for loop that breaks when playwright test passes" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/workflows/ci\.yaml${colon}8	")"
check "flags the while loop whose condition is vitest" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/workflows/ci\.yaml${colon}9	")"
check "flags the until loop whose condition is gotestsum under timeout" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	\.github/workflows/ci\.yaml${colon}10	")"
root=$(fixture retry-tool-name)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Install
on: push
jobs:
  install:
    runs-on: ubuntu-24.04
    steps:
      - run: for t in crane gotestsum jj; do install_tool "$t" && break; done
      - run: for t in crane jj; do install_tool gotestsum && break; done
      - run: until download gotestsum; do sleep 1; done
YAML
run_tool "$root" retries
check "passes the loops that name gotestsum as a list's word or another command's argument" \
  "$(is "$status|$(has_text "$out" FAIL)" '0|false')"

echo "case: a test retry in a script outside .github that a step runs fails retries"
# The audit reads such a script because a step reaches it, as fetches does.
root=$(fixture retry-reached-script)
mkdir -p "$root/scripts"
cat > "$root/scripts/again.sh" <<'SH'
#!/usr/bin/env bash
until go test ./...; do sleep 1; done
SH
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Test
on: push
jobs:
  test:
    runs-on: ubuntu-24.04
    steps:
      - run: scripts/again.sh
YAML
run_tool "$root" retries
check "exits 1" "$(is "$status" 1)"
check "flags the until loop of the reached script" \
  "$(contains "$out" "^FAIL:test-retry	[^	]*	scripts/again\.sh${colon}2	")"

# ---------------------------------------------------------------------------
# List over the real tree, the read and leg rules on committed trees, fetch ladders, script reach
# ---------------------------------------------------------------------------
echo "case: list reads every workflow of the real working tree"
run_tool "$repo_root" list
check "real list exits 0" "$(is "$status" 0)"

# testdata/step-limits/README.md names each file of reads/: one step for each kind of read that
# makes its step in, under a name of the tree's own.
run_tool "$fixtures/reads" list
reads_list="$out"
reads_list_status="$status"

echo "case: an action whose step runs a script beside it is in through that script's fetch"
check "list of the reads tree exits 0" "$(is "$reads_list_status" 0)"
check "the step is in through install.sh's ci_tools_fetch" \
  "$(contains "$reads_list" '^in:action:install-tool:script:\.github/actions/install-tool/install\.sh:fetch:read:call:ci_tools_fetch	.*	Install the tool from its script	')"

echo "case: a read the explicit table maps for its file makes its step in"
check "image-candidate.yaml's skopeo inspect read" \
  "$(contains "$reads_list" '^in:fetch:read:impl:skopeo-inspect	\.github/workflows/image-candidate\.yaml::candidate::.*	Read back the candidate manifest	')"
check "release-envoy-listener.yaml's skopeo inspect read" \
  "$(contains "$reads_list" '^in:fetch:read:impl:skopeo-inspect	\.github/workflows/release-envoy-listener\.yaml::push::.*	Read back the archive manifest	')"
check "release-envoy-listener.yaml's buildx imagetools inspect read" \
  "$(contains "$reads_list" '^in:fetch:read:impl:buildx-inspect	\.github/workflows/release-envoy-listener\.yaml::index::.*	Read back the index	')"
check "check-ci-images.sh's urlopen, in the program it hands python3" \
  "$(contains "$reads_list" '^in:script:\.github/scripts/check-ci-images\.sh:fetch:read:impl:registry_read_py	.*	Check the image package	')"

echo "case: a registry read through registry_read or release-push.sh registry-read makes its step in"
check "a step's own registry_read" \
  "$(contains "$reads_list" '^in:fetch:read:call:registry_read	.*	Read the manifest through registry_read	')"
check "a step's release-push.sh registry-read" \
  "$(contains "$reads_list" '^in:fetch:read:call:registry_read	.*	Read the latest index through release-push\.sh	')"

echo "case: a git read through gh_read in a script a step runs makes the step in"
check "the script named from \$GITHUB_WORKSPACE is reached, and its gh_read is a read" \
  "$(contains "$reads_list" '^in:script:\.github/scripts/read-tags\.sh:fetch:read:call:gh_read	.*	Read the tags through gh_read	')"

echo "case: e2e.yaml's legs are the hosted rows of .github/e2e-scripts.json, and a step's if: on matrix.apt holds it to its own legs"
# testdata/step-limits/README.md names the five rows of e2e-legs/: no apt word, tmux, or postgresql-client.
run_tool "$fixtures/e2e-legs" list
check "exits 0" "$(is "$status" 0)"
check "a step with no if: is held to the limit of every leg" \
  "$(contains "$out" '^in:uses:actions/checkout	\.github/workflows/e2e\.yaml::proof::.*	Check out the tree	limit=[^	]*	job=10m,20m,25m,35m,75m$')"
check "the step on contains(matrix.apt, 'tmux') is held to the tmux leg's 20m" \
  "$(contains "$out" '^in:run:apt-get	\.github/workflows/e2e\.yaml::proof::.*	Add tmux	limit=[^	]*	job=20m$')"
check "the step on matrix.apt != '' && matrix.apt != 'tmux' is held to the postgresql-client legs' 25m and 35m" \
  "$(contains "$out" "^in:run:apt-get	\.github/workflows/e2e\.yaml::proof::.*	Add the leg's other packages	limit=[^	]*	job=25m,35m$")"

echo "case: a step that fetches through ci_tools_fetch is bounded by a ladder for each source it can try"
ladders=$(with_sl "$repo_root" <<'PY'
import sys

import yaml

root = Path(sys.argv[1])
tools = {row["name"]: row for row in yaml.safe_load(open(root / ".github/ci-tools.yaml", encoding="utf-8"))["tools"]}
print(bounds.row_ladders(root, "crane", "fallback") == (tools["crane"]["max_time"],) * 3
      and bounds.row_ladders(root, "bun-linux-x64", "fallback") == (tools["bun-linux-x64"]["max_time"],))
ladder = 130 + tools["crane"]["max_time"]
for uses, inputs, ladders in (("./.github/actions/install-crane", None, 4), ("./base/.github/actions/install-jj", None, 7),
                              ("./.github/actions/install-model-tools", {"java": "false"}, 8),
                              ("./.github/actions/install-model-tools", {"java": "true"}, 16)):
    bound = bounds.match_bound(root, uses, "", inputs)
    print(bound.bound_seconds == ladders * ladder and bound.case == "other work")
bun = bounds.match_bound(root, "./.github/actions/setup-bun", "")
print(bun.bound_seconds == ladder and bun.case == "other work")
stage = bounds.match_bound(root, "", ".github/scripts/ci-tools-proof.sh stage")
print(stage.bound_seconds == 33 * ladder and stage.case == "other work")
PY
)
check "a ghcr-mirror second source has three ladders and an npm second source has one, each its row's max_time" \
  "$(is "$(sed -n 1p <<<"$ladders")" True)"
check "install-crane: one primary ladder and three mirror ladders" \
  "$(is "$(sed -n 2p <<<"$ladders")" True)"
check "install-jj from a second checkout: mise's four ladders and jj's three" \
  "$(is "$(sed -n 3p <<<"$ladders")" True)"
check "install-model-tools: two rows of four ladders, and four with java" "$(is "$(sed -n 4,5p <<<"$ladders" | sort -u)" True)"
check "setup-bun: npm's ladder alone, oven-sh/setup-bun's own retry being the step's other work" \
  "$(is "$(sed -n 6p <<<"$ladders")" True)"
check "ci-tools-proof.sh stage: 33 ladders over its 11 rows" "$(is "$(sed -n 7p <<<"$ladders")" True)"

echo "case: fetch bounds read each row's max_time rather than one shared constant"
row_times=$(with_sl "$repo_root" <<'PY'
import sys

root = Path(sys.argv[1])
tools = bounds._tool_rows(root)
tools["crane"]["max_time"] = 17
tools["crane-aarch64"]["max_time"] = 23
tools["uv"]["max_time"] = 31
print(bounds.match_bound(root, "./.github/actions/install-crane", "").bound_seconds == 4 * (130 + 23))
print(bounds.match_bound(root, "./.github/actions/install-uv", "").bound_seconds == 2 * (130 + 31))
# Stage reads x64 crane and primary-only uv; mirror fills both crane architectures but not uv.
print(bounds.match_bound(root, "", "ci-tools-proof.sh stage").bound_seconds == 6270 - 4 * (60 - 17) - (60 - 31))
print(bounds.match_bound(root, "", "mirror-ci-tools.sh").bound_seconds == 3990 - (60 - 17) - (60 - 23))
PY
)
check "install-crane covers its slower architecture, uv uses its own row, and stage and mirror use each row" \
  "$(is "$(sort -u <<<"$row_times")" True)"

echo "case: of the rows a fetch may take, the one whose ladders take longest bounds it, whatever their max_times sum to"
mixed=$(with_sl "$repo_root" <<'PY'
import sys

root = Path(sys.argv[1])
tools = bounds._tool_rows(root)
# crane: its primary and three ghcr-mirror ladders of 30 s, 4 x (130 + 30) = 640 s; crane-aarch64: one npm ladder
# of 150 s, 130 + 150 = 280 s, though its 150 s are more than crane's 4 x 30 s.
tools["crane"]["max_time"] = 30
tools["crane-aarch64"].update(primary="", second_source="npm", max_time=150)
print(bounds.match_bound(root, "./.github/actions/install-crane", "").bound_seconds)
PY
)
check "install-crane takes crane's four ladders, 640 s, not crane-aarch64's one of 280 s" "$(is "$mixed" 640)"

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

echo "case: at the head, the five files those controls name hold no unmapped fetch line"
run_tool "$repo_root" fetches
for file in dispatch-browser ci-job-daemon-go image-candidate release-envoy-listener browser-image; do
  check "fetches at the head names no unmapped line of $file.yaml" \
    "$(is "$(contains "$out" "^FAIL:unmapped	\.github/workflows/$file\.yaml${colon}")" false)"
done
check "and maps image-candidate.yaml's skopeo read, which c49a397a left unmapped" \
  "$(contains "$out" "^read:impl:skopeo-inspect	\.github/workflows/image-candidate\.yaml${colon}[0-9]*	")"

echo "case: the real tree at the parent fails check"
run_tool "$parent_root" check
check "check exits 1 at c49a397a" "$(is "$status" 1)"
for job in envoy-go-legs envoy-go-alone envoy-go-natslive; do
  check "names Pull test container images of job $job in the envoy-go file" \
    "$(contains "$out" "^FAIL: \.github/workflows/ci-job-envoy-go\.yaml#$job step [0-9]* (Pull test container images) \[")"
done

# ---------------------------------------------------------------------------
# The second paths: pairs on the tree pairs/ and on copies of it with one rule broken, at c49a397a,
# and once over the real tree
# ---------------------------------------------------------------------------
# testdata/step-limits/README.md describes pairs/: a guarded second path of each kind, in jobs with
# and without a container, and each kind of tool-fallback install with what reads its outcome. The
# cases hold pairs to that tree's step names, numbers and limits, and to none of the real tree's.
pairs_root="$fixtures/pairs"
paths_file='.github/workflows/second-paths.yaml'
fallback_job='.github/workflows/ci-job-tool-fallback.yaml::tool-fallback'
arm_job='.github/workflows/ci-job-tool-fallback-arm.yaml::tool-fallback-arm'
two_builds='\.github/workflows/ci-job-dispatch-two-builds\.yaml'
browser='\.github/workflows/dispatch-browser\.yaml'
# Each first read of an artifact at c49a397a that a second read follows, as <job>:<artifact>.
browser_reads="shard:binaries shard:dashboard alone:binaries alone:dashboard multiprocess:dashboard embedder:dashboard visual:dashboard"
fails_job='read by: nothing: it does not continue on error, so the job fails when it fails'

# tsv <field>...: the fields joined by tabs, as pairs prints a line.
tsv() {
  local IFS=$'\t'
  echo "$*"
}

# has_line <text> <line>: true/false for check; whether a line of the text is the line, whole.
has_line() { grep -Fxq -- "$2" <<<"$1" && echo true || echo false; }

# pairs_variant <name> <workflow file>: a copy of pairs/ whose workflow file has its jobs changed by
# the Python statements on stdin, which change `jobs`; echoes the copy's root.
pairs_variant() {
  local root="$work/$1"
  cp -R "$pairs_root" "$root"
  python3 -c '
import sys

import yaml

path = sys.argv[1]
change = sys.stdin.read()
with open(path, encoding="utf-8") as fh:
    doc = yaml.safe_load(fh)
exec(change, {"jobs": doc["jobs"]})
with open(path, "w", encoding="utf-8") as fh:
    yaml.safe_dump(doc, fh, sort_keys=False, width=1000)
' "$root/.github/workflows/$2"
  echo "$root"
}

echo "case: pairs over the real tree passes"
run_tool "$repo_root" pairs
check "pairs exits 0 at the head" "$(is "$status" 0)"

echo "case: pairs lists each guarded second path with the name and limit of its first step and of its guard"
run_tool "$pairs_root" pairs
pairs_out="$out"
check "pairs exits 0 on pairs/" "$(is "$status" 0)"
check "the checkout, the guard written in its step that looks for its name and limit, and the second checkout after a step of its own" \
  "$(has_line "$pairs_out" "$(tsv pair "$paths_file::checkout" "first=step 1 (Check out the change, first try) limit=2m" "guard=step 2 (Read whether the first checkout was cut at its limit) looks for 'Check out the change, first try' after 2m" "second=step 4 (Check out again, after a first attempt that did not complete) limit=2m")")"
check "the tools' read, the guard that runs first-try-cut.sh with its name and limit, and the second read through dispatch-browser-fetch-artifact.sh" \
  "$(has_line "$pairs_out" "$(tsv pair "$paths_file::runner" "first=step 1 (Download the tools, first read) limit=3m" "guard=step 2 (Read whether the tools' first read was cut at its limit) looks for 'Download the tools, first read' after 3m" "second=step 3 (Download the tools again, after a first attempt that did not complete) limit=4m")")"
check "in the job whose container mounts the runner's home, the binaries' read, its guard and its second read" \
  "$(has_line "$pairs_out" "$(tsv pair "$paths_file::boxed" "first=step 1 (Download the binaries, first read) limit=3m" "guard=step 2 (Read whether the binaries' first read was cut at its limit) looks for 'Download the binaries, first read' after 3m" "second=step 3 (Download the binaries again, after a first attempt that did not complete) limit=4m")")"
check "and the dashboard's, whose second read is actions/download-artifact again" \
  "$(has_line "$pairs_out" "$(tsv pair "$paths_file::boxed" "first=step 4 (Download the dashboard, first read) limit=2m" "guard=step 5 (Read whether the dashboard's first read was cut at its limit) looks for 'Download the dashboard, first read' after 2m" "second=step 6 (Download the dashboard again, after a first attempt that did not complete) limit=3m")")"

echo "case: pairs lists each tool-fallback install with what reads its outcome"
check "the head's install with an id is read by its own report step" \
  "$(has_line "$pairs_out" "$(tsv install "$fallback_job" "step 1 (Run ./.github/actions/install-jj) id=jj-primary" "limit=21m" "read by: step 2 (Read the jj-primary case)")")"
check "the merge base's crane install, with nowhere to go, is read by the control" \
  "$(has_line "$pairs_out" "$(tsv install "$fallback_job" "step 3 (Run ./base/.github/actions/install-crane) id=base-crane" "limit=13m" "read by: step 5 (Check both installs with nowhere to go failed, and failed in their own time)")")"
check "and so is the merge base's setup-bun" \
  "$(has_line "$pairs_out" "$(tsv install "$fallback_job" "step 4 (Run ./base/.github/actions/setup-bun) id=base-bun" "limit=4m" "read by: step 5 (Check both installs with nowhere to go failed, and failed in their own time)")")"
check "the head's helm install, which must pass, is read by nothing and fails the job when it fails" \
  "$(has_line "$pairs_out" "$(tsv install "$fallback_job" "step 6 (Run ./.github/actions/install-helm)" "limit=14m" "$fails_job")")"
check "the arm file's two setup-bun installs are read by nothing and fail the job when they fail" \
  "$(is "$(has_line "$pairs_out" "$(tsv install "$arm_job" "step 1 (Run ./.github/actions/setup-bun)" "limit=3m" "$fails_job")") $(has_line "$pairs_out" "$(tsv install "$arm_job" "step 3 (Run ./.github/actions/setup-bun)" "limit=3m" "$fails_job")")" "true true")"
check "and nothing else: no reader holds a timed install to another limit than its own" \
  "$(is "$(grep -c '' <<<"$pairs_out")|$(sed -n '$p' <<<"$pairs_out")" "11|# 4 pair(s) of a first step and a second path to its source, 6 tool-fallback install(s), 0 failure(s)")"

echo "case: a reader that holds a timed install to another limit than its own fails pairs"
# pairs/ with two installs' own limits raised by one minute: one a report step reads, one the
# control reads.
root=$(pairs_variant pairs-reader-limits ci-job-tool-fallback.yaml <<'PY'
for step in jobs["tool-fallback"]["steps"]:
    if step.get("id") in ("jj-primary", "base-bun"):
        step["timeout-minutes"] += 1
PY
)
run_tool "$root" pairs
check "pairs exits 1" "$(is "$status" 1)"
check "names the report step that reads jj-primary against the limit it no longer has" \
  "$(has_line "$out" "FAIL: $fallback_job step 2 (Read the jj-primary case): holds $fallback_job step 1 (Run ./.github/actions/install-jj) to the bound of a limit of 21 minutes (its --limit-minutes), and that install's own limit is 22m: the bound a timed install is read against follows its own limit")"
check "names the control, through BUN_LIMIT_MINUTES" \
  "$(has_line "$out" "FAIL: $fallback_job step 5 (Check both installs with nowhere to go failed, and failed in their own time): holds $fallback_job step 4 (Run ./base/.github/actions/setup-bun) to the bound of a limit of 4 minutes (its env's BUN_LIMIT_MINUTES), and that install's own limit is 5m: the bound a timed install is read against follows its own limit")"
check "and nothing else" "$(is "$(grep -c '^FAIL: ' <<<"$out" || true)" 2)"

echo "case: a second path on its first step's outcome alone fails pairs, and so does a step of that path"
# pairs/ with the guards of its checkout and runner jobs taken away, and what ran on a guard's cut
# run on the first step's outcome: != 'success' in the one, == 'failure' in the other.
root=$(pairs_variant pairs-outcome second-paths.yaml <<'PY'
for job, first, condition in (("checkout", "checkout", "steps.checkout.outcome != 'success'"),
                              ("runner", "tools", "steps.tools.outcome == 'failure'")):
    steps = jobs[job]["steps"]
    steps[:] = [step for step in steps if step.get("id") != f"{first}-cut"]
    for step in steps:
        if step.get("if") == f"steps.{first}-cut.outputs.cut == 'true'":
            step["if"] = condition
PY
)
run_tool "$root" pairs
check "pairs exits 1" "$(is "$status" 1)"
check "names the second checkout, run on the first checkout's outcome" \
  "$(has_line "$out" "FAIL: $paths_file::checkout step 3 (Check out again, after a first attempt that did not complete): a second path to the source of $paths_file::checkout step 1 (Check out the change, first try), run on \"steps.checkout.outcome != 'success'\": the first step's outcome alone, not a guard's cut")"
check "names the step before it, run on the same outcome" \
  "$(has_line "$out" "FAIL: $paths_file::checkout step 2 (End what the first checkout left): a step of the second path to the source of $paths_file::checkout step 1 (Check out the change, first try), run on \"steps.checkout.outcome != 'success'\": the first step's outcome alone, not a guard's cut")"
check "names the second read, run on the first read's failure" \
  "$(has_line "$out" "FAIL: $paths_file::runner step 2 (Download the tools again, after a first attempt that did not complete): a second path to the source of $paths_file::runner step 1 (Download the tools, first read), run on \"steps.tools.outcome == 'failure'\": the first step's outcome alone, not a guard's cut")"
check "and nothing else, the guarded reads of the container job passing" "$(is "$(grep -c '^FAIL: ' <<<"$out" || true)" 3)"

echo "case: a second path on outcome alone fails pairs at c49a397a"
run_tool "$parent_root" pairs
check "pairs exits 1 at c49a397a" "$(is "$status" 1)"
for job in dispatch-two-builds dispatch-two-builds-same; do
  check "names the second checkout of $job, run on the first checkout's outcome" \
    "$(contains "$out" "^FAIL: $two_builds::$job step [0-9]* (Check out again, after a first attempt that did not complete): a second path to the source of .*, run on \"steps\.checkout\.outcome != 'success'\": the first step's outcome alone, not a guard's cut$")"
done
for read in $browser_reads; do
  job=${read%%:*}
  what=${read#*:}
  check "names the second $what read of $job, run on the first read's outcome" \
    "$(contains "$out" "^FAIL: $browser::$job step [0-9]* (Download the $what again, after a first attempt that did not complete): a second path to the source of .*, run on \"steps\.$what\.outcome != 'success'\": the first step's outcome alone, not a guard's cut$")"
done
check "it names those 9 second paths and no other" "$(is "$(grep -c ': a second path to the source of ' <<<"$out" || true)" 9)"

echo "case: a guard whose step name or limit is not its first step's fails pairs"
root=$(fixture guard-mismatch)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Guards
on: push
jobs:
  reads:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - id: tools
        name: Download the tools, first read
        uses: actions/download-artifact@v4
        timeout-minutes: 2
        continue-on-error: true
        with:
          name: tools
          path: out/tools-1
      - id: tools-cut
        if: steps.tools.outcome != 'success'
        run: .github/scripts/first-try-cut.sh 'Download the tools, first try' 2
      - name: Download the tools again
        if: steps.tools-cut.outputs.cut == 'true'
        timeout-minutes: 2
        run: .github/scripts/dispatch-browser-fetch-artifact.sh out/tools-2 tools
      - id: docs
        name: Download the docs, first read
        uses: actions/download-artifact@v4
        timeout-minutes: 2
        continue-on-error: true
        with:
          name: docs
          path: out/docs-1
      - id: docs-cut
        if: steps.docs.outcome != 'success'
        run: .github/scripts/first-try-cut.sh 'Download the docs, first read' 3
      - name: Download the docs again
        if: steps.docs-cut.outputs.cut == 'true'
        timeout-minutes: 2
        run: .github/scripts/dispatch-browser-fetch-artifact.sh out/docs-2 docs
  checkout:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - id: checkout
        name: Check out, first try
        uses: actions/checkout@v4
        timeout-minutes: 2
        continue-on-error: true
      - id: checkout-cut
        if: steps.checkout.outcome != 'success'
        env:
          FIRST_STEP: Check out, first try
          FIRST_STEP_MINUTES: 1
        run: echo "the read is written in the step"
      - name: Check out again
        if: steps.checkout-cut.outputs.cut == 'true'
        uses: actions/checkout@v4
        timeout-minutes: 2
YAML
run_tool "$root" pairs
check "pairs exits 1" "$(is "$status" 1)"
check "names the guard that looks for another step's name" \
  "$(has_text "$out" "FAIL: .github/workflows/ci.yaml::reads step 2 (Run .github/scripts/first-try-cut.sh 'Download the tools, first try' 2): the guard looks for 'Download the tools, first try' after 2 minutes, and its first step is 'Download the tools, first read' with a limit of 2m")"
check "names the guard that looks for another limit" \
  "$(has_text "$out" "FAIL: .github/workflows/ci.yaml::reads step 5 (Run .github/scripts/first-try-cut.sh 'Download the docs, first read' 3): the guard looks for 'Download the docs, first read' after 3 minutes, and its first step is 'Download the docs, first read' with a limit of 2m")"
check "names the guard written in its step, whose env names another limit" \
  "$(has_text "$out" "FAIL: .github/workflows/ci.yaml::checkout step 2 (Run echo \"the read is written in the step\"): the guard looks for 'Check out, first try' after 1 minutes, and its first step is 'Check out, first try' with a limit of 2m")"
check "and nothing else" "$(is "$(grep -c '^FAIL: ' <<<"$out" || true)" 3)"

echo "case: two guarded first steps with one display name fail pairs"
# pairs/ with the names of its first reads taken away: each unnamed read takes its action's display
# name, and its guard looks for that name.
root=$(pairs_variant pairs-one-name second-paths.yaml <<'PY'
import re

for job in ("runner", "boxed"):
    for step in jobs[job]["steps"]:
        if step.get("name", "").endswith(", first read"):
            del step["name"]
        elif "first-try-cut.sh" in step.get("run", ""):
            step["run"] = re.sub(r"'[^']*, first read'", "'Run actions/download-artifact@v4'", step["run"])
PY
)
run_tool "$root" pairs
check "pairs exits 1" "$(is "$status" 1)"
check "names the binaries' read of the container job by the dashboard read's step" \
  "$(has_line "$out" "FAIL: $paths_file::boxed step 1 (Run actions/download-artifact@v4): a guarded first step whose display name is also that of step(s) 4 of its job, whose timeout its guard cannot tell from its own")"
check "and the dashboard's read by the binaries read's step" \
  "$(has_line "$out" "FAIL: $paths_file::boxed step 4 (Run actions/download-artifact@v4): a guarded first step whose display name is also that of step(s) 1 of its job, whose timeout its guard cannot tell from its own")"
check "the job with one read passes, its guard looking for the action's display name" \
  "$(has_line "$out" "$(tsv pair "$paths_file::runner" "first=step 1 (Run actions/download-artifact@v4) limit=3m" "guard=step 2 (Read whether the tools' first read was cut at its limit) looks for 'Run actions/download-artifact@v4' after 3m" "second=step 3 (Download the tools again, after a first attempt that did not complete) limit=4m")")"
check "and nothing else" "$(is "$(grep -c '^FAIL: ' <<<"$out" || true)" 2)"

echo "case: a guard in a container job with no runner mount fails pairs"
# pairs/ with the container job's mount of the runner's home taken away.
root=$(pairs_variant pairs-no-mount second-paths.yaml <<'PY'
del jobs["boxed"]["container"]["volumes"]
PY
)
run_tool "$root" pairs
check "pairs exits 1" "$(is "$status" 1)"
check "names the guard of the binaries' first read" \
  "$(has_line "$out" "FAIL: $paths_file::boxed step 2 (Read whether the binaries' first read was cut at its limit): a guard in a job with a container: that does not mount the runner's home (/home/runner/actions-runner:/home/runner/actions-runner:ro), so it finds no trace")"
check "and the guard of the dashboard's" \
  "$(has_line "$out" "FAIL: $paths_file::boxed step 5 (Read whether the dashboard's first read was cut at its limit): a guard in a job with a container: that does not mount the runner's home (/home/runner/actions-runner:/home/runner/actions-runner:ro), so it finds no trace")"
check "and nothing else, the jobs with no container passing" "$(is "$(grep -c '^FAIL: ' <<<"$out" || true)" 2)"

# ---------------------------------------------------------------------------
# The reading: the join, limits and audit, over captured runs laid out as a read cache
# ---------------------------------------------------------------------------
# testdata/step-limits/README.md names each capture. make-cache.py writes the runs a case names
# into a cache as `read` keeps one, through step_limits_read.py's own cache writers, so limits and audit
# read them by the code that reads a real reading. A stand-in gh first on PATH answers each call as
# GitHub answers for a log it no longer holds, and records it: a case reads the cache alone but for
# the logs it leaves out. The imports write no bytecode beside the modules.
export PYTHONDONTWRITEBYTECODE=1
t0=2026-12-04T17:00:00Z
h_changes=cbfe6ae44b6ef48abf0ad95725b206ba8dde0dc2
h_rerun=cc0bdda12255e27caa98c829c5e2e5f4e6c685cd
h_merge=f8b63c4310df60a77c2e707868c0753ba52c17a5
h_race=12794450944cd910ac944df1e63db5abd90e779f
h_lanes=64c769290f4b0ed37aae6d8d619306517e0510b5
h_repeat=1bd630798f334e6485bb7220d896cf6a07f6f4df
h_codeql=3b929cbf22e22a9b24349300366eba2216c9398e

cat > "$work/make-cache.py" <<'PY'
"""Lay fixture runs of testdata/step-limits/ out as a `read` cache, through step_limits_read.py's own writers."""
import argparse
import hashlib
import json
import sys
from datetime import timedelta
from pathlib import Path

ap = argparse.ArgumentParser()
ap.add_argument("--scripts", required=True)
ap.add_argument("--fixtures", required=True)
ap.add_argument("--cache", required=True)
ap.add_argument("--end", required=True)
ap.add_argument("--days", type=float, required=True)
ap.add_argument("--files", action="append", default=[], help="the reading's --files: its key")
ap.add_argument("--heads", default=None, help="the files at each head, in place of the fixtures' heads/")
ap.add_argument("--unread", action="append", default=[], help="a file a page of whose runs stayed unread")
ap.add_argument("--no-log", action="append", default=[], help="a job whose log the cache does not hold")
ap.add_argument("--listed", action="append", default=[], help="a file of the reading whose window held no run")
ap.add_argument("--merge", action="append", default=[],
                help="RUN=SHA: the run's referenced workflows name the merge commit SHA, as a pull_request run's do")
ap.add_argument("--runs-file", default=None, help="the reading's --runs file: its key")
ap.add_argument("runs", nargs="*", type=int)
args = ap.parse_args()

sys.path.insert(0, args.scripts)
import step_limits_read as api

fixtures = Path(args.fixtures)
heads = Path(args.heads) if args.heads else fixtures / "heads"
cache = Path(args.cache)
end = api._utc(args.end)
gh = api.ActionsReader(cache, lambda message: None)


def documents(text):
    """The JSON documents of `gh api --paginate`'s output, one after another."""
    decoder, docs, i = json.JSONDecoder(), [], 0
    while i < len(text):
        if text[i].isspace():
            i += 1
            continue
        doc, i = decoder.raw_decode(text, i)
        docs.append(doc)
    return docs


def workflows(head):
    return sorted((heads / head / ".github/workflows").glob("*.y*ml"))


merges = dict(m.split("=", 1) for m in args.merge)
runs = {}
for run_id in args.runs:
    run = json.loads((fixtures / "runs" / f"{run_id}.json").read_text())
    run["file"] = Path(run["path"]).name
    if str(run_id) in merges:
        run["referenced_workflows"] = [{"path": f"cybermonklabs/legion/.github/workflows/{run['file']}@{sha}",
                                        "sha": sha, "ref": "refs/pull/0/merge"}
                                       for sha in merges[str(run_id)].split(",")]
    # As `read` lists a run: the commit whose files it ran.
    run["revision"] = api.run_revision(run)
    runs[run_id] = run
tops = sorted(({run["file"] for run in runs.values()} | set(args.listed)) or {Path(n).name for n in args.files})
called = sorted({p.name for run in runs.values() if run["revision"] for p in workflows(run["revision"])} - set(tops))
files = {name: api.ReadFile(name, True, [], [], [name]) for name in tops}
files.update({name: api.ReadFile(name, False, [], tops, tops) for name in called})
reading = api.Reading(gh, files, end - timedelta(days=args.days), end, lambda message: None)

for run_id, run in runs.items():
    f = files[run["file"]]
    f.listed += 1
    f.runs.append(run_id)
    reading.runs[run_id] = run
    # The plan's GraphQL capture asks no check run's id or times: they are the REST job's of that id.
    jobs = {job["id"]: job for page in documents((fixtures / "jobs" / f"{run_id}.json").read_text())
            for job in page["jobs"]}
    pages = sorted((fixtures / "steps").glob(f"{run_id}-*.json"), key=lambda p: int(p.stem.split("-")[1]))
    checks = steps = 0
    after = None
    for n, page in enumerate(pages, start=1):
        conn = json.loads(page.read_text())["data"]["node"]["checkSuite"]["checkRuns"]
        for node in conn["nodes"]:
            job = jobs[node["databaseId"]]
            node.update(id=job["node_id"], startedAt=job["started_at"], completedAt=job["completed_at"],
                        conclusion=(job["conclusion"] or "").upper() or None)
            checks += 1
            steps += len(node["steps"]["nodes"])
        node = {"databaseId": run_id, "checkSuite": {"checkRuns": conn}}
        if n == 1:
            query, variables = api._steps_query(100), {"ids": [run["node_id"]]}
            body, kind = {"data": {"nodes": [node]}}, "steps"
        else:
            page_of = type("PageOf", (), {"run": run})()
            query, variables, _ = api._continuation_query([("checks", page_of, None, after, 100)])
            body, kind = {"data": {"c0": node}}, "steps-more"
        gh._keep(gh.answer_name(gh.graphql_key(query, variables)), json.dumps(body).encode(),
                 {"kind": kind, "request": {"query": query, "variables": variables}, "runs": [run_id]})
        after = conn["pageInfo"]["endCursor"]
    reading.results[run_id] = {"steps": "read", "check_runs": checks, "step_count": steps}
    f.read += 1
    f.check_runs += checks
    f.steps += steps

for head in sorted({run["revision"] for run in runs.values() if run["revision"]}):
    oids = {}
    for p in workflows(head):
        data = p.read_bytes()
        oid = hashlib.sha1(b"blob %d\0" % len(data) + data).hexdigest()
        oids[p.name] = oid
        if oid not in reading.blobs:
            query = api._blobs_query([oid])
            name = gh.answer_name(gh.graphql_key(query, {}))
            body = {"data": {"repository": {f"b{oid}": {"text": data.decode(), "isTruncated": False}}}}
            gh._keep(name, json.dumps(body).encode(),
                     {"kind": "blob", "request": {"query": query, "variables": {}}, "blobs": [oid]})
            reading.blobs[oid] = name
    reading.heads[head] = {"workflows": oids, "missing": [], "gone": False}

for p in sorted((fixtures / "job-logs").glob("*.txt")):
    if p.stem not in args.no_log:
        gh._keep(gh.log_name(int(p.stem)), p.read_bytes(),
                 {"kind": "log", "request": f"{api.ACTIONS_API}/jobs/{p.stem}/logs", "job": int(p.stem)})

for name in args.unread:
    files[name].unread.append("HTTP 502 on a page of its runs, 6 tries")
names = sorted(Path(n).name for n in args.files) or None
only = api.read_run_ids(Path(args.runs_file)) if args.runs_file else None
reading.save(cache / "state.json", api.reading_key(end, args.days, names, only), args.days, names)
PY

mkdir -p "$work/bin"
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$GH_CALLS"
printf 'HTTP/2.0 410 Gone\r\nContent-Type: application/json\r\n\r\n{"message":"Gone"}'
exit 1
SH
chmod +x "$work/bin/gh"
export GH_CALLS="$work/gh-calls"

# make_cache <cache> <days> [make-cache.py options] <run>...: a reading of those runs, ending at $t0
# unless the options name another --end, in the cache $work/<cache>.
make_cache() {
  local cache="$1" days="$2"
  shift 2
  python3 "$work/make-cache.py" --scripts "$script_dir" --fixtures "$fixtures" --cache "$work/$cache" --end "$t0" \
    --days "$days" "$@"
}

# reading_tool <root> <args...>: the tool with the stand-in gh first on PATH; sets $out (its stdout),
# $status and $gh_calls, the calls it made.
reading_tool() {
  local root="$1"
  shift
  : > "$GH_CALLS"
  set +e
  out=$(PATH="$work/bin:$PATH" python3 "$tool" --root "$root" "$@" 2>"$work/stderr")
  status=$?
  set -e
  gh_calls=$(<"$GH_CALLS")
}

# limits_of <root> <cache>: limits over the 7-day reading ending at $t0.
limits_of() { reading_tool "$1" limits --cache "$work/$2" --end "$t0"; }

# cell <file> <job> <step> <column>: that column of limits' row in $out for step <step> of <file>#<job>.
cell() {
  F=".github/workflows/$1" J="$2" S="$3" C="$4" awk -F '\t' '
    NR == 1 { for (i = 1; i <= NF; i++) at[$i] = i; next }
    /^#/ { next }
    $(at["workflow"]) == ENVIRON["F"] && $(at["job"]) == ENVIRON["J"] && $(at["step"]) == ENVIRON["S"] {
      print $(at[ENVIRON["C"]])
    }' <<<"$out"
}

# keyed <key> <column>: that column of limits' row in $out for the step of key <key>.
keyed() {
  K="$1" C="$2" awk -F '\t' '
    NR == 1 { for (i = 1; i <= NF; i++) at[$i] = i; next }
    /^#/ { next }
    $(at["key"]) == ENVIRON["K"] { print $(at[ENVIRON["C"]]) }' <<<"$out"
}

# tree_copy <name> <tree>: a copy of a fixture tree to change; echoes the directory that holds it.
tree_copy() {
  mkdir -p "$work/$1"
  cp -R "$2" "$work/$1/"
  echo "$work/$1"
}

# calc <python expression over the imported modules and `repo`, this checkout's root>: prints its value.
calc() { with_sl "$1" "$repo_root" <<<'import sys; print(eval(sys.argv[1], {**globals(), "repo": Path(sys.argv[2])}))'; }

echo "case: the GraphQL steps equal the REST steps of each fixture job"
compared=$(python3 - "$fixtures" <<'PY'
import json
import sys
from pathlib import Path

fixtures = Path(sys.argv[1])


def documents(text):
    decoder, docs, i = json.JSONDecoder(), [], 0
    while i < len(text):
        if text[i].isspace():
            i += 1
            continue
        doc, i = decoder.raw_decode(text, i)
        docs.append(doc)
    return docs


jobs, differ = 0, []
for run in sorted(p.stem for p in (fixtures / "runs").glob("*.json")):
    rest = {j["id"]: j for page in documents((fixtures / "jobs" / f"{run}.json").read_text()) for j in page["jobs"]}
    gql = {n["databaseId"]: n for p in sorted((fixtures / "steps").glob(f"{run}-*.json"))
           for n in json.loads(p.read_text())["data"]["node"]["checkSuite"]["checkRuns"]["nodes"]}
    if set(rest) != set(gql):
        differ.append(f"run {run}: REST jobs {sorted(rest)}, GraphQL check runs {sorted(gql)}")
    for job_id, job in sorted(rest.items()):
        jobs += 1
        a = [(s["number"], s["name"], (s["conclusion"] or "").upper(), s["started_at"], s["completed_at"])
             for s in job["steps"]]
        b = [(s["number"], s["name"], s["conclusion"] or "", s["startedAt"], s["completedAt"])
             for s in gql.get(job_id, {}).get("steps", {}).get("nodes", [])]
        if a != b:
            differ.append(f"job {job_id}: {len(a)} REST steps, {len(b)} GraphQL steps, not equal")
print(f"compared {jobs} jobs, {len(differ)} differ")
print("\n".join(differ))
PY
)
check "each of the 14 fixture jobs is compared, and none differs" "$(contains "$compared" '^compared 14 jobs, 0 differ$')"

echo "case: the join gives each of the two cache restores its own runs"
make_cache restores 7 47083137095
make_cache restores 30 --files ci.yaml
limits_of "$fixtures/heads/$h_changes" restores
check "the git restore takes job 144172037457's step 4" "$(is "$(cell ci.yaml changes 3 longest_step)" 4)"
check "the git restore ran 2 s" "$(is "$(cell ci.yaml changes 3 longest_seconds)" 2)"
check "the filters restore takes step 10" "$(is "$(cell ci.yaml changes 9 longest_step)" 10)"
check "the filters restore ran 1 s" "$(is "$(cell ci.yaml changes 9 longest_seconds)" 1)"
check "the git restore's identity holds its with" "$(contains "$(cell ci.yaml changes 3 identity)" 'path":".git"}::1$')"
check "the filters restore's identity holds its own" \
  "$(contains "$(cell ci.yaml changes 9 identity)" 'path":"${{ runner.temp }}/ci-filters-base"}::1$')"

echo "case: a step that timed out under continue-on-error is no successful run"
check "the 192-s install of job 144172037457 is dropped by its log's timeout line" \
  "$(contains "$out" '^# log dropped: .*changes::run:bun install --frozen-lockfile::1: run 47083137095 job 144172037457 step 8 (192 s): its log holds ##\[error\] at 2026-12-03T10:12:27\.549873Z$')"
check "it leaves the install with no longest run" "$(is "$(cell ci.yaml changes 7 longest_seconds)" -)"
check "so its limit comes from the step-kind rule, its log having failed each run, with no 30-day read" \
  "$(is "$(cell ci.yaml changes 7 fallback)" "dropped-by-logs step-kind bun install --frozen-lockfile")"
check "limits reads the cache alone" "$(is "$gh_calls" "")"

echo "case: the ordinal gives each of the two setup-bun steps its own runs"
make_cache merge 7 46971203955
limits_of "$fixtures/heads/$h_merge" merge
merge_out=$out
check "the first setup-bun is ordinal 1" \
  "$(is "$(cell ci-job-tool-fallback-arm.yaml tool-fallback-arm 3 identity)" "uses:./.github/actions/setup-bun::1")"
check "it takes job 143795553000's step 4, 3 s" \
  "$(is "$(cell ci-job-tool-fallback-arm.yaml tool-fallback-arm 3 longest_step)/$(cell ci-job-tool-fallback-arm.yaml tool-fallback-arm 3 longest_seconds)" 4/3)"
check "the second setup-bun is ordinal 2" \
  "$(is "$(cell ci-job-tool-fallback-arm.yaml tool-fallback-arm 14 identity)" "uses:./.github/actions/setup-bun::2")"
check "it takes step 15, 31 s" \
  "$(is "$(cell ci-job-tool-fallback-arm.yaml tool-fallback-arm 14 longest_step)/$(cell ci-job-tool-fallback-arm.yaml tool-fallback-arm 14 longest_seconds)" 15/31)"

echo "case: two installs with their own ids keep their own runs"
check "the cold install takes job 143792162388's step 6, 29 s" \
  "$(is "$(cell ci-job-proof-sdk-offline.yaml proof-sdk-offline 5 identity) $(cell ci-job-proof-sdk-offline.yaml proof-sdk-offline 5 longest_step) $(cell ci-job-proof-sdk-offline.yaml proof-sdk-offline 5 longest_seconds)" "id:cold_install::1 6 29")"
check "the warm install takes step 7, 1 s" \
  "$(is "$(cell ci-job-proof-sdk-offline.yaml proof-sdk-offline 6 identity) $(cell ci-job-proof-sdk-offline.yaml proof-sdk-offline 6 longest_step) $(cell ci-job-proof-sdk-offline.yaml proof-sdk-offline 6 longest_seconds)" "id:warm_install::1 7 1")"

echo "case: a continue-on-error step whose log shows a failure is no successful run"
check "job 143795552985's base-crane install, success by the API, is dropped by its log" \
  "$(contains "$out" '^# log dropped: .*tool-fallback::id:base-crane::1: run 46971203955 job 143795552985 step 18 (2 s): its log holds ##\[error\] at 2026-12-02T21:30:31\.524966Z$')"
check "with no other run, it reads no 30 days: it takes its bounds alone, the install's four ladders" \
  "$(is "$(cell ci-job-tool-fallback.yaml tool-fallback 17 limit_minutes)/$(cell ci-job-tool-fallback.yaml tool-fallback 17 fallback)/$(cell ci-job-tool-fallback.yaml tool-fallback 17 arithmetic)" "13/dropped-by-logs bounds/760 s")"
check "and is named with its reason" \
  "$(contains "$out" '^# named dropped-by-logs: \.github/workflows/ci-job-tool-fallback\.yaml#tool-fallback step 17 (Run \./base/\.github/actions/install-crane): 760 s = 12\.67 min, limit 13 min; its log shows a failure in each run of it the API called a success (1 dropped, 0 whose log is gone)$')"

echo "case: a continue-on-error sample whose log is gone is unknown and unused"
make_cache gone 7 --no-log 144833580061 47269265955
limits_of "$fixtures/heads/$h_rerun" gone
check "the 4-s install of job 144833580061 is printed as unknown" \
  "$(contains "$out" '^# log unknown: .*changes::run:bun install --frozen-lockfile::1: run 47269265955 job 144833580061 step 8 (4 s): HTTP 410 ')"
check "and is not used: the step waits for the 30-day read" "$(is "$(cell ci.yaml changes 7 limit_minutes)" pending)"
check "its log was asked for once" "$(is "$gh_calls" "api -i --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/144833580061/logs")"

echo "case: a continue-on-error step whose eight longest samples failed takes the longest one its log keeps"
longest=$(with_sl <<'PY'
from datetime import datetime, timezone

t = datetime(2026, 12, 4, tzinfo=timezone.utc)


class Logs:
    """Each job's log by its id: job 10's holds no error, every other job's holds one."""
    read = []

    def verdict(self, s):
        self.read.append(s.job)
        return ("kept", "") if s.job == 10 else ("dropped", "its log holds ##[error]")


samples = sl._Samples()
for job, seconds in [(job, 200 + job) for job in range(1, 10)] + [(10, 40), (11, 30)]:
    samples.add(sl.Sample("k", "leaf", seconds, "SUCCESS", True, 1, job, 8, "", t, t, "run:x", ""))
logs, events = Logs(), []
got = samples.longest(logs, events)
print(*((got.job, got.seconds) if got else ("none", "none")), len(events), *logs.read)
PY
)
check "it takes job 10's 40 s, past the nine longer ones its logs dropped, and reads no log after it" \
  "$(is "$longest" "10 40 9 9 8 7 6 5 4 3 2 1 10")"

echo "case: a REST answer of 200 that is no JSON is named as such"
mkdir -p "$work/bin-200"
cat > "$work/bin-200/gh" <<'SH'
#!/usr/bin/env bash
printf 'HTTP/2.0 200 OK\r\nContent-Type: text/html\r\n\r\n<html>a sign-in page</html>'
SH
chmod +x "$work/bin-200/gh"
said=$(PATH="$work/bin-200:$PATH" with_sl "$work/rest-cache" <<'PY'
import sys
from pathlib import Path

api.ATTEMPTS = 1
try:
    api.ActionsReader(Path(sys.argv[1]), lambda message: None).rest("repos/o/r/actions/runs/1", "runs", {})
except api.Unread as refused:
    print(refused)
PY
)
check "the call is refused with the 200 and what its answer is" \
  "$(is "$said" "HTTP 200 and an answer that is no JSON on repos/o/r/actions/runs/1, 1 tries")"

echo "case: the post and service steps move no pairing"
make_cache race 7 47255381305
limits_of "$fixtures/heads/$h_race" race
check "job 144788370169 leaves no unmatched record" "$(contains "$out" '^# unmatched records: 0$')"
check "the checkout pairs with step 3, after Initialize containers" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 1 longest_step)" 3)"
check "the cache restore pairs with step 6, its 37 s" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 4 longest_step)/$(cell ci-job-daemon-go.yaml daemon-go-race-legs 4 longest_seconds)" 6/37)"

echo "case: a job a re-run copied counts once"
make_cache rerun 7 47269265955
limits_of "$fixtures/heads/$h_rerun" rerun
check "jobs 144833580061 and 144874062531 give Install dependencies one sample" \
  "$(is "$(cell ci.yaml changes 7 samples)" 1)"
check "the first attempt's job, 4 s" \
  "$(is "$(cell ci.yaml changes 7 longest_job)/$(cell ci.yaml changes 7 longest_seconds)" 144833580061/4)"
check "its log keeps it" "$(is "$(cell ci.yaml changes 7 fallback)" none)"
check "limits counts the copy once" "$(contains "$out" '^# joined 1 runs .*, 1 jobs (1 re-run copies counted once)')"

echo "case: a job of a workflow called twice gives its sample to its leaf once"
make_cache lanes 7 47336879925
limits_of "$fixtures/heads/$h_lanes" lanes
lanes_out=$out
check "job 145070187774 gives daemon-go-race-legs' Install tmux one sample" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 samples)" 1)"
check "of 9 s, on leg 4" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 longest_seconds) $(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 longest_leg) $(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 longest_job)" "9 leg=4 145070187774")"
check "its name resolves through both calls" "$(contains "$out" '^# unresolved jobs: 0$')"

echo "case: a renamed step takes its runs through the alias table"
make_cache renamed 7 46971203955 47255381305 47336879925
limits_of "$fixtures/head-60502d9f" renamed
renamed_out=$out
check "install-frozen-bun.sh 90 takes the 86-s bun install of job 143792159756" \
  "$(is "$(cell ci-job-claude-envoy.yaml claude-envoy 4 longest_seconds)/$(cell ci-job-claude-envoy.yaml claude-envoy 4 longest_job)" 86/143792159756)"
check "its row names the alias row" \
  "$(contains "$(cell ci-job-claude-envoy.yaml claude-envoy 4 note)" 'alias table: #6900 put the frozen install behind install-frozen-bun.sh 90$')"
check "install-tmux takes the apt install's 9 s of job 145070187774" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 longest_seconds)/$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 longest_job)" 9/145070187774)"

echo "case: a named step whose commands changed takes its runs through its name's alias row"
named_root=$(tree_copy named-root "$fixtures/heads/$h_lanes")/$h_lanes
sed -i 's/sudo curl -fsSL --retry 3 --retry-all-errors -o/sudo curl -fsSL --retry 7 --retry-all-errors -o/' \
  "$named_root/.github/workflows/ci-job-daemon-go.yaml"
limits_of "$named_root" lanes
check "the PostgreSQL install, its fetch changed, takes the 9-s run of job 145070187774" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 8 longest_seconds)/$(cell ci-job-daemon-go.yaml daemon-go-race-legs 8 longest_job)" 9/145070187774)"
check "its row names the alias row" \
  "$(contains "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 8 note)" "alias table: be299c5aa put the signing key's fetch behind install-pgdg-key.sh$")"
sed -i 's/name: Install PostgreSQL 18 and pgvector (the launcher.s TestPGDisk tests)/name: Install PostgreSQL 18/' \
  "$named_root/.github/workflows/ci-job-daemon-go.yaml"
limits_of "$named_root" lanes
check "under another name at the head no revision holds it: a new step, with no run and no 30-day read" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 8 longest_seconds)/$(cell ci-job-daemon-go.yaml daemon-go-race-legs 8 fallback)" "-/new-step 5-minute")"

echo "case: a run's revision is the merge commit its referenced workflows name, else its head"
merge_sha=959b95fd7f45778b1dcfea5f90a12193ca604dcc
revisions=$(with_sl "$fixtures/run-objects/46801611985.json" <<'PY'
import copy
import json
import sys

run = json.load(open(sys.argv[1]))
two = copy.deepcopy(run)
two["referenced_workflows"][0]["sha"] = "0" * 40
elsewhere = copy.deepcopy(run)
elsewhere["referenced_workflows"].append({"path": "some-org/tools/.github/workflows/x.yaml@" + "1" * 40, "sha": "1" * 40})
none = copy.deepcopy(run)
del none["referenced_workflows"]
print(api.run_revision(run), api.run_revision(two), api.run_revision(elsewhere), api.run_revision(none))
PY
)
check "run 46801611985 ran the files of its merge commit, 959b95fd, which each of its 45 referenced workflows names" \
  "$(is "$(cut -d' ' -f1 <<<"$revisions")" "$merge_sha")"
check "a run whose referenced workflows name two commits has none" "$(is "$(cut -d' ' -f2 <<<"$revisions")" None)"
check "a workflow of another repository names no commit of this one" \
  "$(is "$(cut -d' ' -f3 <<<"$revisions")" "$merge_sha")"
check "a run that calls no reusable workflow ran the files at its head" \
  "$(is "$(cut -d' ' -f4 <<<"$revisions")" f96db88a3ec316d0906ca52a73503488f81370cd)"

echo "case: a pull_request run's jobs pair with the files of its merge commit, not of its head"
# At the head, the files name the changes job's install otherwise; at the merge commit, as the run ran it.
merge_heads=$(tree_copy merge-heads "$fixtures/heads/$h_rerun")
cp -R "$merge_heads/$h_rerun" "$merge_heads/$merge_sha"
sed -i 's/^      - name: Install dependencies$/      - name: Install the dependencies/' \
  "$merge_heads/$h_rerun/.github/workflows/ci.yaml"
make_cache merge-files 7 --heads "$merge_heads" --merge "47269265955=$merge_sha" 47269265955
limits_of "$fixtures/heads/$h_rerun" merge-files
check "read at its merge commit, the run leaves no unmatched record" "$(contains "$out" '^# unmatched records: 0$')"
check "and its install takes job 144833580061's 4 s" \
  "$(is "$(cell ci.yaml changes 7 longest_job)/$(cell ci.yaml changes 7 longest_seconds)" 144833580061/4)"
make_cache head-files 7 --heads "$merge_heads" 47269265955
limits_of "$fixtures/heads/$h_rerun" head-files
check "read at its head, as before, the same run leaves its install unmatched" \
  "$(contains "$out" "^# unmatched: \.github/workflows/ci\.yaml#changes: run 47269265955 job 144833580061 step 8 'Install dependencies' against its file's step 'Install the dependencies' (1 records)$")"
make_cache two-merges 7 --heads "$merge_heads" --merge "47269265955=$merge_sha,$h_rerun" 47269265955
limits_of "$fixtures/heads/$h_rerun" two-merges
check "a run whose referenced workflows name two commits is refused, and none of its jobs is read" \
  "$(contains "$out" '^# runs refused, their referenced workflows naming two commits: 1$')"
check "so the install has no run" "$(is "$(cell ci.yaml changes 7 samples)" 0)"

echo "case: a step no revision of the reading holds takes its bounds alone, or its kind, with no 30-day read"
new_root=$(tree_copy new-steps "$fixtures/heads/$h_merge")/$h_merge
cat >> "$new_root/.github/workflows/ci-job-tool-fallback-arm.yaml" <<'YAML'

      - uses: ./.github/actions/install-crane

      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          path: again

      - if: steps.first-checkout.outputs.cut == 'true'
        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          path: second
YAML
limits_of "$new_root" merge
arm='.github/workflows/ci-job-tool-fallback-arm.yaml::tool-fallback-arm'
check "a third install-crane, which no revision holds, takes its four ladders alone, 760 s, and no 30-day read" \
  "$(is "$(keyed "$arm::uses:./.github/actions/install-crane::3" limit_minutes)/$(keyed "$arm::uses:./.github/actions/install-crane::3" fallback)/$(keyed "$arm::uses:./.github/actions/install-crane::3" arithmetic)" "13/new-step bounds/760 s")"
check "a new checkout, which bounds no attempt, takes its kind's 58 s" \
  "$(is "$(keyed "$arm::uses:actions/checkout|with={\"path\":\"again\"}::1" limit_minutes)/$(keyed "$arm::uses:actions/checkout|with={\"path\":\"again\"}::1" fallback)" "2/new-step step-kind actions/checkout")"
check "a second path that runs only after a cut takes its kind's, named as one" \
  "$(is "$(keyed "$arm::uses:actions/checkout|with={\"path\":\"second\"}::1" limit_minutes)/$(keyed "$arm::uses:actions/checkout|with={\"path\":\"second\"}::1" fallback)" "2/after-a-cut step-kind actions/checkout")"
check "each is named with its reason" \
  "$(is "$(grep -c '^# named \(new-step: .*; no revision of the reading.s runs holds it, through ALIASES either: new in this change\|after-a-cut: .*; a second path that runs only after its first step.s limit cut it, so no successful run by design\)$' <<<"$out" || true)" 3)"

echo "case: a pair whose names disagree is printed as unmatched"
renamed_heads=$(tree_copy renamed-heads "$fixtures/heads/$h_codeql")
sed -i 's/name: Initialize CodeQL/name: Initialise CodeQL/' "$renamed_heads/$h_codeql/.github/workflows/codeql.yaml"
make_cache unmatched 7 --heads "$renamed_heads" 47270552711
limits_of "$renamed_heads/$h_codeql" unmatched
check "the pair is printed" \
  "$(contains "$out" "^# unmatched: \.github/workflows/codeql\.yaml#analyze: run 47270552711 job 144831857155 step 4 'Initialize CodeQL' against its file's step 'Initialise CodeQL' (1 records)$")"
check "and counted, alone: the steps after it still pair" "$(contains "$out" '^# unmatched records: 1$')"
check "its step is not read as one with no successful run" "$(is "$(cell codeql.yaml analyze 3 fallback)" unmatched)"
check "limits exits 1 while a step's runs are unknown" "$(is "$status" 1)"

echo "case: a step whose only records are unmatched, in the 30-day reading, is unmatched"
make_cache unmatched-30 7 --heads "$renamed_heads" --listed codeql.yaml
make_cache unmatched-30 30 --heads "$renamed_heads" --files codeql.yaml 47270552711
limits_of "$renamed_heads/$h_codeql" unmatched-30
check "its step is not read as one with no successful run" "$(is "$(cell codeql.yaml analyze 3 fallback)" unmatched)"
check "the 30-day reading's record is printed" \
  "$(contains "$out" "^# unmatched: \.github/workflows/codeql\.yaml#analyze: run 47270552711 job 144831857155 step 4 'Initialize CodeQL' against its file's step 'Initialise CodeQL' (1 records)$")"
check "limits exits 1 while its runs are unknown" "$(is "$status" 1)"

echo "case: 1.5 times the longest, rounded up to a whole minute"
check "a 38-s longest gives 2" "$(is "$(calc 'sl.rule_limit(38, 360).final')" 2)"
check "a 405-s longest gives 11" "$(is "$(calc 'sl.rule_limit(405, 360).final')" 11)"
check "1.5 x 405 s is 10.125 minutes, rounded up to 11" "$(is "$(calc '(sl.rule_limit(405, 360).raw, sl.rule_limit(405, 360).rounded)')" "(10.125, 11)")"
out=$lanes_out
check "a fixture row of 38 s shows its arithmetic and 2" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 4 arithmetic)/$(cell ci-job-daemon-go.yaml daemon-go-race-legs 4 limit_minutes)" "1.5 × 38 s/2")"

echo "case: the 2-minute floor"
check "1.5 x 10 s rounds up to 1 minute" "$(is "$(calc 'sl.rule_limit(10, 360).rounded')" 1)"
check "and the floor makes it 2" "$(is "$(calc 'sl.rule_limit(10, 360).final')" 2)"
check "a fixture row of 9 s shows 1, then the floor's 2" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 rounded)/$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 floor)/$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 limit_minutes)" 1/2/2)"

echo "case: the clamp to the job's limit less 1 is named"
check "405 s in a 10-minute job gives 9" "$(is "$(calc 'sl.rule_limit(405, 10).final')" 9)"
check "the clamp is 9" "$(is "$(calc 'sl.rule_limit(405, 10).clamp')" 9)"
clamped_heads=$(tree_copy clamped-heads "$fixtures/heads/$h_codeql")
sed -i 's/^    timeout-minutes: 60$/    timeout-minutes: 2/' "$clamped_heads/$h_codeql/.github/workflows/codeql.yaml"
make_cache clamped 7 --heads "$clamped_heads" 47270552711
limits_of "$clamped_heads/$h_codeql" clamped
check "the 19-s checkout in a 2-minute job is clamped to 1" \
  "$(is "$(cell codeql.yaml analyze 1 clamp)/$(cell codeql.yaml analyze 1 limit_minutes)" 1/1)"
check "and named" \
  "$(contains "$out" "^# named clamped to the job's limit less 1: \.github/workflows/codeql\.yaml#analyze step 1 .* limit 1 min (job 2 min)$")"

echo "case: a leg's limit is the smallest applicable"
make_cache repeat 7 47327819035
limits_of "$fixtures/heads/$h_repeat" repeat
check "bun install, on the web-cold, web and harness legs, is held to web-cold's 10 minutes" \
  "$(is "$(cell dispatch-unit-repeat.yaml repeat 3 job_limit)" 10)"
check "its longest is the harness leg's 8 s" \
  "$(is "$(cell dispatch-unit-repeat.yaml repeat 3 longest_seconds) $(cell dispatch-unit-repeat.yaml repeat 3 longest_leg)" "8 lane=harness, round=1")"
check "Install zsh, on the harness leg alone, is held to its 140 minutes" \
  "$(is "$(cell dispatch-unit-repeat.yaml repeat 4 job_limit)" 140)"

echo "case: the 30-day rule"
cp -a "$work/race" "$work/thirty"
limits_of "$fixtures/heads/$h_lanes" thirty
check "Install tmux, with no successful run in 7 days, waits for the 30-day read" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 limit_minutes)" pending)"
check "limits names its file and the command" \
  "$(contains "$out" "^# 30-day read needed for ci-job-daemon-go\.yaml: python3 \.github/scripts/step-limits\.py read --end $t0 --days 30 --cache .* --files ci-job-daemon-go\.yaml$")"
make_cache thirty 30 --files ci-job-daemon-go.yaml 47336879925
limits_of "$fixtures/heads/$h_lanes" thirty
check "the 30-day read gives it run 47336879925's 9 s" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 longest_run)/$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 longest_seconds)/$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 fallback)" 47336879925/9/30-day)"
check "and its limit, 2" "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 limit_minutes)" 2)"
check "it is named" "$(contains "$out" '^# named 30-day: \.github/workflows/ci-job-daemon-go\.yaml#daemon-go-race-legs step 7 (Install tmux): ')"
check "limits exits 0 once every row has its limit" "$(is "$status" 0)"

echo "case: the step-kind rule"
cp -a "$work/race" "$work/kind"
make_cache kind 30 --files ci-job-daemon-go.yaml
limits_of "$fixtures/heads/$h_race" kind
check "Install tmux, with no successful run in 30 days, takes its kind's 38 s from the spec's table" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 arithmetic)" "1.5 × 38 s (Install tmux, the spec's table)")"
check "which gives 2" "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 limit_minutes)" 2)"
check "it is named" "$(contains "$out" '^# named step-kind: \.github/workflows/ci-job-daemon-go\.yaml#daemon-go-race-legs step 7 (Install tmux): ')"

echo "case: the same-command rule and the 5-minute rule"
command_heads=$(tree_copy command-heads "$fixtures/heads/$h_codeql")
cat >> "$command_heads/$h_codeql/.github/workflows/codeql.yaml" <<'YAML'

  analyze-again:
    runs-on: ubuntu-24.04
    timeout-minutes: 60
    steps:
      - uses: github/codeql-action/init@33d7b85da1a04171e211befe2c739303b9a4c066 # v4.39.3
        with:
          languages: go
      - run: pip install codeql-extra
YAML
make_cache command 7 --heads "$command_heads" 47270552711
make_cache command 30 --files codeql.yaml
limits_of "$command_heads/$h_codeql" command
check "a step that never ran takes its action's longest run in another job, Analyze's 20 s" \
  "$(is "$(cell codeql.yaml analyze-again 1 fallback) $(cell codeql.yaml analyze-again 1 longest_job) $(cell codeql.yaml analyze-again 1 longest_seconds)" "same-command 144831857155 20")"
check "which gives 2" "$(is "$(cell codeql.yaml analyze-again 1 limit_minutes)" 2)"
check "a step whose command ran nowhere takes 5 minutes" \
  "$(is "$(cell codeql.yaml analyze-again 2 fallback)/$(cell codeql.yaml analyze-again 2 limit_minutes)" 5-minute/5)"
check "both are named" \
  "$(is "$(grep -c '^# named \(same-command\|5-minute\): \.github/workflows/codeql\.yaml#analyze-again ' <<<"$out" || true)" 2)"

echo "case: an unread page is not zero runs"
make_cache unread 7 --unread ci.yaml 47255381305
limits_of "$fixtures/heads/$h_race" unread
check "a step of a file called through the unread file is unread" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 1 limit_minutes)/$(cell ci-job-daemon-go.yaml daemon-go-race-legs 1 fallback)" unread/unread)"
check "no step of it takes a fallback" "$(is "$(grep -c -E '30-day read needed|step-kind|5-minute' <<<"$out" || true)" 0)"
check "limits names the unread page" "$(contains "$out" '^# unread ci\.yaml: HTTP 502 on a page of its runs, 6 tries$')"
check "limits exits 1 while a file is unread" "$(is "$status" 1)"

echo "case: a step that runs only its bounded command takes its bound alone"
check "install-frozen-bun.sh 90 alone is bounded by 2 x (90 + 5) + 10 = 200 s" \
  "$(is "$(calc 'bounds.match_bound(repo, "", ".github/scripts/install-frozen-bun.sh 90").bound_seconds, bounds.match_bound(repo, "", ".github/scripts/install-frozen-bun.sh 90").case')" "(200, 'alone')")"
check "which gives 4 minutes" "$(is "$(calc 'sl.bounded_limit(200, "alone", 86, 360, 90).final')" 4)"
check "whatever its longest run" "$(is "$(calc 'sl.bounded_limit(200, "alone", 5000, 360, 90).final')" 4)"
out=$renamed_out
check "the wrapper's row at the head is 4, its 86-s run beside it" \
  "$(is "$(cell ci-job-claude-envoy.yaml claude-envoy 4 limit_minutes) $(cell ci-job-claude-envoy.yaml claude-envoy 4 rule) $(cell ci-job-claude-envoy.yaml claude-envoy 4 longest_seconds)" "4 bounded alone 86")"

echo "case: a bounded step with other work adds 1.5 times its longest run"
check "install-omp, 120 + 60 s and 31 s, gives 4" "$(is "$(calc 'sl.bounded_limit(180, "other work", 31, 360).final')" 4)"
check "install-zsh, 4 ladders of 140 s and 34 s, gives 11" "$(is "$(calc 'sl.bounded_limit(560, "other work", 34, 360).final')" 11)"

echo "case: a zsh or tmux install whose ladders do not fit below its job's limit less 1 takes the window that fits"
# Two sources for each package, each on its own ladder: where that does not fit with the step's other work, the
# step sets CI_TOOLS_RETRY_WINDOW to the longest window that does, which keeps more than a second attempt.
check "a window of 119 s gives its four ladders 556 s" \
  "$(is "$(calc "bounds.match_bound(repo, './.github/actions/install-zsh', '', None, {'CI_TOOLS_RETRY_WINDOW': 119}).bound_seconds")" 556)"
check "which with the run fits 11 minutes, unclamped" \
  "$(is "$(calc 'sl.bounded_limit(556, "other work", 67, 12).final, sl.bounded_limit(556, "other work", 67, 12).clamp')" "(11, None)")"
check "a window of 90 s gives install-tmux's six ladders 660 s, which with a 118-s run fits a 15-minute job's 14" \
  "$(is "$(calc "bounds.match_bound(repo, './.github/actions/install-tmux', '', None, {'CI_TOOLS_RETRY_WINDOW': 90}).bound_seconds") $(calc 'sl.bounded_limit(660, "other work", 118, 15).final')" "660 14")"
check "and check holds each to its bound's minutes under that window" \
  "$(is "$(calc "bounds.match_bound(repo, './.github/actions/install-zsh', '', None, {'CI_TOOLS_RETRY_WINDOW': 119}).least_minutes(12)") $(calc "bounds.match_bound(repo, './.github/actions/install-tmux', '', None, {'CI_TOOLS_RETRY_WINDOW': 90}).least_minutes(15)")" "10 11")"

echo "case: a step that runs only a command that bounds its own run takes that bound alone"
check "ci-filters-generate.sh: 300 s for both trees, killed 15 s later, and the base's fetch, 175 s killed 5 s later" \
  "$(is "$(calc 'bounds.match_bound(repo, "", ".github/scripts/ci-filters-generate.sh out.yaml").bound_seconds, bounds.match_bound(repo, "", ".github/scripts/ci-filters-generate.sh out.yaml").case')" "(495, 'alone')")"
check "which gives 9 minutes, whatever its 112-s run" "$(is "$(calc 'sl.bounded_limit(495, "alone", 112, 40).final')" 9)"
hold() { calc "getattr(bounds.match_bound(repo, '', '.github/scripts/ci-ok-hold.sh', None, $1), 'bound_seconds', None)"; }
check "ci-ok-hold.sh: the age its env sets, its 30-s pause, its last read's 120 + 30 s and gh-read.sh's 30-s margin" \
  "$(is "$(hold "{'CI_OK_HOLD_AGE_SECONDS': 10200}")" 10410)"
check "and the pause its env sets" \
  "$(is "$(hold "{'CI_OK_HOLD_AGE_SECONDS': '600', 'CI_OK_HOLD_POLL_SECONDS': '5'}")" 785)"
check "a hold whose env sets no age, which the script refuses before it waits, bounds nothing" \
  "$(is "$(hold "{}") $(hold "{'CI_OK_HOLD_AGE_SECONDS': '0'}")" "None None")"

echo "case: a step whose command bounds a part of its run adds 1.5 times its longest run to that bound"
check "forced-order.sh: go test's 10-minute -timeout and go test's two minutes past it before it kills the binary" \
  "$(is "$(calc 'bounds.match_bound(repo, "", "scripts/forced-order.sh ./cmd/listener/").bound_seconds, bounds.match_bound(repo, "", "scripts/forced-order.sh ./cmd/listener/").case')" "(720, 'other work')")"
check "which with a 141-s run gives 16 minutes" "$(is "$(calc 'sl.bounded_limit(720, "other work", 141, 105).final')" 16)"
check "forced-order.sh's own test bounds nothing" "$(is "$(calc 'bounds.match_bound(repo, "", "scripts/forced-order.test.sh")')" None)"
check "dispatch-browser-fetch-artifact.sh: its artifact list's ladder, 130 + 30 s" \
  "$(is "$(calc 'bounds.match_bound(repo, "", ".github/scripts/dispatch-browser-fetch-artifact.sh out name").bound_seconds')" 160)"
check "release-push.sh's release, release-section and push-tag: the leak guard's fetch, 130 + 120 s; its tag, none" \
  "$(is "$(calc '[getattr(bounds.match_bound(repo, "", f"release-push.sh {c} v"), "bound_seconds", None) for c in ("release", "release-section", "push-tag", "tag")]')" "[250, 250, 250, None]")"
mirror=$(with_sl "$repo_root" <<'PY'
import sys

import yaml

root = Path(sys.argv[1])
tools = yaml.safe_load(open(root / ".github/ci-tools.yaml", encoding="utf-8"))["tools"]
rows = [r for r in tools if r.get("second_source") == "ghcr-mirror"]
bound = bounds.match_bound(root, "", ".github/scripts/mirror-ci-tools.sh")
print(bound.bound_seconds == (1 + len(rows)) * 190 and bound.case == "other work")
print(sl.bounded_limit(bound.bound_seconds, bound.case, 71, 25, None, None, bound.min_seconds, bound.one_fetch).final)
PY
)
check "mirror-ci-tools.sh: the token's ladder and one for each ghcr-mirror row of .github/ci-tools.yaml" \
  "$(is "$(sed -n 1p <<<"$mirror")" True)"
check "which no 25-minute job holds, so it takes one fetch's 190 s and its 71-s run: 5 minutes" \
  "$(is "$(sed -n 2p <<<"$mirror")" 5)"
check "tool-fallback-package-blobs.sh: its token's ladder" \
  "$(is "$(calc 'bounds.match_bound(repo, "", ".github/scripts/tool-fallback-package-blobs.sh").bound_seconds')" 190)"

echo "case: a step that sets CI_TOOLS_RETRY_WINDOW is sized from its ladders under that window"
jj_bound() { calc "bounds.match_bound(repo, './.github/actions/install-jj', '', None, $1).bound_seconds"; }
check "install-jj's seven ladders under the whole window: 7 x (120 + 10 + 60 s) = 1330 s" "$(is "$(jj_bound None)" 1330)"
check "under a window of 105 s: 7 x (105 + 10 + 60 s) = 1225 s" "$(is "$(jj_bound "{'CI_TOOLS_RETRY_WINDOW': 105}")" 1225)"
check "a window ci_tools_curl refuses sizes nothing of its own: 1330 s" \
  "$(is "$(jj_bound "{'CI_TOOLS_RETRY_WINDOW': 121}") $(jj_bound "{'CI_TOOLS_RETRY_WINDOW': '045'}")" "1330 1330")"
check "a row that is no ladder keeps its bound: a registry read's 120 s" \
  "$(is "$(calc "bounds.match_bound(repo, '', 'release-push.sh registry-read x', None, {'CI_TOOLS_RETRY_WINDOW': 60}).bound_seconds")" 120)"

echo "case: a step whose bound keeps no second attempt below its job's limit less 1 takes one fetch's bound (D15)"
# The step is 1.5 times its longest run plus the bound of one fetch's attempts (a ci_tools ladder,
# 130 s of new attempts and a last one of 60 s), at least 2 minutes and at most its job's less 1.
check "install-crane's four ladders, 760 s, under a 3-minute job: 190 s + 1.5 x 2 s -> 2 minutes" \
  "$(is "$(calc 'sl.bounded_limit(760, "other work", 2, 3, None, None, 480, 190).final')" 2)"
check "the stage step's 6270 s under a 22-minute job: 190 s + 1.5 x 73 s -> 5 minutes, not 21" \
  "$(is "$(calc 'sl.bounded_limit(6270, "other work", 73, 22, None, None, 3960, 190).final')" 5)"
check "and its arithmetic and note name the one fetch" \
  "$(contains "$(calc 'sl.bounded_limit(6270, "other work", 73, 22, None, None, 3960, 190)')" "190 s (one fetch) + 1.5 × 73 s.*one fetch's attempts, 190 s.*D15")"
check "one fetch's bound is held to the job's limit less 1" \
  "$(is "$(calc 'sl.bounded_limit(6270, "other work", 400, 5, None, None, 3960, 190).final')" 4)"
check "a step with no fetch bound still goes to the architect" \
  "$(contains "$(calc 'sl.bounded_limit(760, "other work", 2, 3, None, None, 480).note')" "goes to the architect")"
check "check holds such a step to one fetch's minutes, not its whole bound's" \
  "$(is "$(calc "bounds.match_bound(repo, './.github/actions/install-crane', '', None, None).least_minutes(3)") $(calc "bounds.match_bound(repo, './.github/actions/install-crane', '', None, None).least_minutes(20)")" "2 13")"
check "a minimum that fills job less 1 leaves no room for the step's other work, so check accepts D15" \
  "$(is "$(calc "bounds.match_bound(repo, './.github/actions/install-jj', '').least_minutes(15)")" 4)"

echo "case: registry reads that name a window are sized from those windows"
check "one read of 60 s" \
  "$(is "$(calc "bounds.match_bound(repo, '', 'registry_read --bound 20 --window 60 crane config x', None, None).bound_seconds")" 60)"
check "two reads of 40 s" \
  "$(is "$(calc "bounds.match_bound(repo, '', 'a=\$(registry_read --bound 20 --window 40 crane manifest x)\nb=\$(registry_read --window 40 crane manifest y)', None, None).bound_seconds")" 80)"
check "a read that names none beside one that does takes GH_READ_WINDOW's 120 s" \
  "$(is "$(calc "bounds.match_bound(repo, '', 'registry_read --window 40 crane manifest x\nregistry_read crane manifest y', None, None).bound_seconds")" 160)"

echo "case: a step whose bound does not fit below its job's limit less 1 takes smaller bounds that fit"
check "install-frozen-bun.sh 150 in a 6-minute job takes 5" "$(is "$(calc 'sl.bounded_limit(320, "alone", None, 6, 150).final')" 5)"
check "named with its bounds before and after, and its job's limit unchanged" \
  "$(contains "$(calc 'sl.bounded_limit(320, "alone", None, 6, 150).note')" 'install-frozen-bun.sh 150 (320 s) does not fit below .*: it takes install-frozen-bun.sh 140 (300 s); the job.s limit stays 6, since no job.s limit rises$')"
check "install-omp's 190 s and its 31-s run, in a 4-minute job, take bounds of at most 133 s and 3 minutes" \
  "$(is "$(calc 'sl.bounded_limit(190, "other work", 31, 4, minimum=120).final, sl.bounded_limit(190, "other work", 31, 4, minimum=120).note')" "(3, \"bounds of 190 s does not fit below the job's limit less 1 (3 min): it takes bounds of at most 133 s; the job's limit stays 4, since no job's limit rises\")")"

echo "case: a smaller bound that keeps no second attempt goes to the architect"
check "install-frozen-bun.sh 90 in a 4-minute job would take 80, below the 90 s its controls proved" \
  "$(contains "$(calc 'sl.bounded_limit(200, "alone", None, 4, 90).note')" 'install-frozen-bun.sh 90 (200 s) does not fit below .*, and a bound below install-frozen-bun.sh 90 (200 s) keeps no second attempt: it goes to the architect before it changes; the job.s limit stays 4, since no job.s limit rises$')"
check "install-omp in a 3-minute job would keep 73 s, below one attempt of 60 s and a second" \
  "$(contains "$(calc 'sl.bounded_limit(190, "other work", 31, 3, minimum=120).note')" ', and a bound below 120 s keeps no second attempt: it goes to the architect')"
check "and so does any bound in a 1-minute job" \
  "$(contains "$(calc 'sl.bounded_limit(200, "alone", None, 1, 90).note')" 'goes to the architect')"
small_job=$(tree_copy small-job "$fixtures/head-60502d9f")
sed -i 's/^    timeout-minutes: 12 #/    timeout-minutes: 4 #/' "$small_job/head-60502d9f/.github/workflows/ci-job-claude-envoy.yaml"
limits_of "$small_job/head-60502d9f" renamed
check "the wrapper's row in a 4-minute job is clamped to 3, its job's limit 4" \
  "$(is "$(cell ci-job-claude-envoy.yaml claude-envoy 4 limit_minutes)/$(cell ci-job-claude-envoy.yaml claude-envoy 4 job_limit)" 3/4)"
check "and named for the architect" \
  "$(contains "$out" '^# named bounded: \.github/workflows/ci-job-claude-envoy\.yaml#claude-envoy step 4 .*keeps no second attempt: it goes to the architect')"

echo "case: a frozen install's B is the larger of 90 s and 1.5 times its site's 99th percentile, rounded up to 5 s"
check "the 99th percentile of installs of 1 to 100 s is 99 s" "$(is "$(calc 'sl.percentile_99(list(range(1, 101)))')" 99)"
check "of 99 installs of 10 s and one of 200 s, 10 s" "$(is "$(calc 'sl.percentile_99([10] * 99 + [200])')" 10)"
check "of one install of 5 s and one of 200 s, 200 s" "$(is "$(calc 'sl.percentile_99([5, 200])')" 200)"
check "a 99-s percentile gives 1.5 x 99 = 148.5 s, rounded up to 150" "$(is "$(calc 'sl.frozen_bun_b(99)')" 150)"
check "an 80-s one gives 120, a multiple of 5 already" "$(is "$(calc 'sl.frozen_bun_b(80)')" 120)"
check "a 10-s one gives 90, the least" "$(is "$(calc 'sl.frozen_bun_b(10)')" 90)"
check "and so does a site with no install" "$(is "$(calc 'sl.frozen_bun_b(None)')" 90)"
check "the one install of 200 s among 99 of 10 s is counted as one to be cut once" \
  "$(contains "$(calc 'sl.FrozenB(90, 90, 10, [10] * 99 + [200], None).said(90)')" '; 1 of its installs took longer than 90 s, each to be cut once and tried again$')"

echo "case: a continue-on-error install whose log shows a failure is no install its B is read over"
installs=$(with_sl <<'PY'
from datetime import datetime, timezone

t = datetime(2026, 12, 4, tzinfo=timezone.utc)


class Logs:
    """Each job's log by its id: jobs 1 and 2 hold an error in the step's time, every other job's none."""
    read = []

    def verdict(self, s):
        self.read.append(s.job)
        return ("dropped", "its log holds ##[error]") if s.job in (1, 2) else ("kept", "")


def coe(job, seconds):
    return sl.Sample("k", "leaf", seconds, "SUCCESS", True, 1, job, 8, "", t, t, "run:x", "")


samples = [coe(1, 300), coe(2, 250), coe(3, 40)] + [coe(job, 5) for job in range(4, 10)]
# The longest one's drop, as limits' longest run already wrote it.
logs, events = Logs(), [("dropped", samples[0], "its log holds ##[error]")]
installs = sl.successful_installs([10] * 50, samples, logs, events)
print(len(installs), sl.percentile_99(installs), len(events), *logs.read)
PY
)
check "the 300-s and 250-s installs its logs drop are left out, and the 40-s one it keeps is the 99th percentile" \
  "$(is "$(cut -d' ' -f1,2 <<<"$installs")" "57 40")"
check "each drop is told once" "$(is "$(cut -d' ' -f3 <<<"$installs")" 2)"
check "and no log below the 99th percentile is read" "$(is "$(cut -d' ' -f4- <<<"$installs")" "1 2 3")"

echo "case: limits gives each frozen install its B from its site's installs, whatever B the head runs"
out=$renamed_out
check "claude-envoy's install keeps #6900's B, 90" "$(is "$(cell ci-job-claude-envoy.yaml claude-envoy 4 frozen_bun_b)" 90)"
check "and its line gives the B its one 86-s install would give, 130" \
  "$(contains "$out" "^# frozen-bun B: \.github/workflows/ci-job-claude-envoy\.yaml#claude-envoy step 4 (.*): B 90 s, #6900's, which stays; the reading gives the larger of 90 s and 1\.5 × 86 s, the 99th percentile of its 1 successful installs, rounded up to 5 s: 130 s; 0 of its installs took longer than 90 s, each to be cut once and tried again$")"
frozen_root=$(tree_copy frozen-root "$fixtures/heads/$h_rerun")/$h_rerun
mkdir -p "$frozen_root/.github/scripts"
cp "$fixtures/head-60502d9f/.github/scripts/install-frozen-bun.sh" "$frozen_root/.github/scripts/"
sed -i 's|^        run: bun install --frozen-lockfile$|        run: .github/scripts/install-frozen-bun.sh 95|' "$frozen_root/.github/workflows/ci.yaml"
make_cache frozen 7 47083137095 47269265955
limits_of "$frozen_root" frozen
check "the changes job's install, which runs B 95, takes its bare installs through the alias table" \
  "$(is "$(cell ci.yaml changes 7 longest_job)/$(cell ci.yaml changes 7 longest_seconds)" 144833580061/4)"
check "its B is 90, from the 4-s install its log keeps, the 192-s one its log drops left out" \
  "$(contains "$out" "^# frozen-bun B: \.github/workflows/ci\.yaml#changes step 7 (Install dependencies): B 90 s, the larger of 90 s and 1\.5 × 4 s, the 99th percentile of its 1 successful installs, rounded up to 5 s: 90 s; 0 of its installs took longer than 90 s, ")"
check "its row holds that B, its limit 2 x (90 + 5) + 10 s, and the B it runs" \
  "$(is "$(cell ci.yaml changes 7 frozen_bun_b)/$(cell ci.yaml changes 7 limit_minutes)/$(cell ci.yaml changes 7 arithmetic)/$(cell ci.yaml changes 7 note | sed 's/.*; //')" "90/4/2 × (90 + 5) + 10 s/it runs install-frozen-bun.sh 95, and its B is 90")"
check "the 192-s drop is told once" "$(is "$(grep -c '^# log dropped: .* job 144172037457 step 8 (192 s): ' <<<"$out" || true)" 1)"

echo "case: a frozen install whose runs are unmatched is unmatched, not one with no install"
unmatched_heads=$(tree_copy frozen-unmatched "$fixtures/heads/$h_rerun")
sed -i 's/^      - name: Install dependencies$/      - name: Install the dependencies/' \
  "$unmatched_heads/$h_rerun/.github/workflows/ci.yaml"
make_cache frozen-unmatched 7 --heads "$unmatched_heads" 47269265955
limits_of "$frozen_root" frozen-unmatched
check "its row is unmatched" "$(is "$(cell ci.yaml changes 7 limit_minutes)/$(cell ci.yaml changes 7 frozen_bun_b)" unmatched/-)"
check "limits names no B for it" "$(is "$(grep -c '^# frozen-bun B: \.github/workflows/ci\.yaml#changes ' <<<"$out" || true)" 0)"
check "limits exits 1 while its runs are unknown" "$(is "$status" 1)"

echo "case: rebound of an unchanged limits TSV gives the same TSV without reading the API"
printf '%s\n' "$renamed_out" > "$work/rebound-input.tsv"
reading_tool "$fixtures/head-60502d9f" rebound --limits "$work/rebound-input.tsv"
check "keeps every row and note byte for byte" "$(is "$out" "$renamed_out")"
check "makes no API call" "$(is "$gh_calls" "")"

echo "case: rebound of a changed bound changes only the rows that use it and keeps the reading"
printf '%s\n' "$merge_out" > "$work/rebound-merge.tsv"
rebounded=$(with_sl "$fixtures/heads/$h_merge" "$work/rebound-merge.tsv" <<'PY'
from argparse import Namespace
import contextlib
import csv
import io
import sys

def rows(text):
    return {r["key"]: r for r in csv.DictReader((s for s in text.splitlines() if not s.startswith("#")),
                                               delimiter="\t", quoting=csv.QUOTE_NONE)}

old = rows(Path(sys.argv[2]).read_text())
bounds.SOURCE_LADDERS["ghcr-mirror"] = 4
capture = io.StringIO()
with contextlib.redirect_stdout(capture):
    sl.cmd_rebound(Namespace(root=sys.argv[1], limits=sys.argv[2], add=None))
new = rows(capture.getvalue())
records = {r.key: r for r in inventory.inventory_steps(Path(sys.argv[1]))}
changed = {key for key in old if old[key] != new[key]}
mirror_actions = {"install-crane", "install-changie", "install-elan", "install-gotestsum", "install-helm",
                  "install-jj", "install-model-tools", "install-model-tools java", "ci-tools-proof.sh stage"}
print(bool(changed))
print(all(records[key].bound and records[key].bound.name in mirror_actions for key in changed))
reading = ["samples", "longest_seconds", "longest_run", "longest_job", "longest_step", "longest_leg",
           "fallback", "job_limit", "frozen_bun_b"]
print(all(old[key][col] == new[key][col] for key in old for col in reading))
PY
)
check "changes at least one mirror row, no unrelated row, and no reading input" \
  "$(is "$(sort -u <<<"$rebounded")" True)"

echo "case: rebound refuses a row with no successful run whose fallback names no other work"
# limits writes bounds, step-kind <kind> or 5-minute as such a row's fallback; any other would size its limit by a
# guess.
sed 's/\tdropped-by-logs bounds\t/\tdropped-by-logs 7-minute\t/' "$work/rebound-merge.tsv" > "$work/rebound-unknown.tsv"
reading_tool "$fixtures/heads/$h_merge" rebound --limits "$work/rebound-unknown.tsv"
check "exits 2, prints no TSV, and names the fallback" \
  "$(is "$status|$out|$(contains "$(<"$work/stderr")" 'its fallback dropped-by-logs 7-minute names no other work')" '2||true')"

echo "case: rebound sizes each row against its job's limit at the head, not the job limit its TSV recorded"
# Two matrix jobs whose limits changed since the reading: the TSV holds each step's 400-s longest run under job
# limits of 5 and 60 minutes. The head's smallest applicable limits are 30 and 6. 1.5 x 400 s is 10 minutes, which
# the raised job holds and the lowered one clamps.
root=$(fixture rebound-job-limits)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  raised:
    runs-on: ubuntu-24.04
    timeout-minutes: ${{ matrix.minutes }}
    strategy:
      matrix:
        minutes: [30, 45]
    steps:
      - uses: actions/cache/restore@v4
        timeout-minutes: 10
        with:
          path: .git
          key: raised
  lowered:
    runs-on: ubuntu-24.04
    timeout-minutes: ${{ matrix.minutes }}
    strategy:
      matrix:
        minutes: [6, 12]
    steps:
      - uses: actions/cache/restore@v4
        timeout-minutes: 5
        with:
          path: .git
          key: lowered
YAML
with_sl "$root" > "$work/rebound-job-limits.tsv" <<'PY'
import sys

# Each job's limit when the reading ran, and the limit and clamp the TSV wrote under it.
was = {"raised": (5, 4, 4), "lowered": (60, 10, None)}
print("\t".join(sl.LIMITS_COLUMNS))
for r in inventory.inventory_steps(Path(sys.argv[1])):
    if r.disposition.startswith("in:"):
        job_limit, limit, clamp = was[r.job_id]
        row = {"key": r.key, "limit_minutes": limit, "workflow": r.workflow, "job": r.job_id, "step": r.step_index,
               "display_name": r.display_name, "identity": f"{r.identity}::{r.ordinal}", "samples": 3,
               "longest_seconds": 400, "longest_run": 1, "longest_job": 2, "longest_step": 1, "rule": "1.5x",
               "fallback": "none", "raw": "10.00", "rounded": 10, "floor": 10, "clamp": clamp, "job_limit": job_limit,
               "arithmetic": "1.5 × 400 s"}
        print("\t".join(sl._cell(row.get(c)) for c in sl.LIMITS_COLUMNS))
PY
reading_tool "$root" rebound --limits "$work/rebound-job-limits.tsv"
check "exits 0 and makes no API call" "$(is "$status|$gh_calls" "0|")"
check "the raised job's step takes its 10 minutes, no longer clamped, and its row the head's 30" \
  "$(is "$(cell ci.yaml raised 1 limit_minutes)/$(cell ci.yaml raised 1 clamp)/$(cell ci.yaml raised 1 job_limit)" "10/-/30")"
check "the lowered job's step is clamped to the head's 6 less 1" \
  "$(is "$(cell ci.yaml lowered 1 limit_minutes)/$(cell ci.yaml lowered 1 clamp)/$(cell ci.yaml lowered 1 job_limit)" "5/5/6")"
check "the reading's samples and longest run stay" \
  "$(is "$(cell ci.yaml raised 1 samples)/$(cell ci.yaml lowered 1 longest_seconds)" "3/400")"
unresolved_root=$(tree_copy rebound-unresolved-limit "$root")/rebound-job-limits
sed -i '/^  lowered:$/,/^    steps:$/s/matrix\.minutes/inputs.minutes/' "$unresolved_root/.github/workflows/ci.yaml"
reading_tool "$unresolved_root" rebound --limits "$work/rebound-job-limits.tsv"
check "a job whose limit the head leaves unresolved exits 2, prints no TSV, makes no API call and names its step" \
  "$(is "$status|$out|$gh_calls|$(contains "$(<"$work/stderr")" '^rebound: \.github/workflows/ci\.yaml#lowered step 1 .*unresolved')" '2|||true')"

echo "case: audit names the step that ran past its limit"
make_cache audit 0.5 --end 2026-12-04T12:00:00Z --files ci.yaml 47255381305 47269265955
reading_tool "$fixtures/head-60502d9f" audit --start 2026-12-04T00:00:00Z --end 2026-12-04T12:00:00Z --cache "$work/audit"
check "job 144788370169's Install tmux ran past its 5-minute limit" \
  "$(contains "$out" '^# past its limit: \.github/workflows/ci-job-daemon-go\.yaml#daemon-go-race-legs step 7 (Install tmux): run 47255381305 job 144788370169 step 9 (4442 s) ran past its limit of 5 min (cancelled)$')"
check "its row counts the run" \
  "$(contains "$out" '^\.github/workflows/ci-job-daemon-go\.yaml::daemon-go-race-legs::uses:\./\.github/actions/install-tmux::1	5	1	4442	47255381305	144788370169	9	1$')"
check "the merge-group run alone is audited" "$(contains "$out" '^# audit .*: 1 merge_group runs of ci\.yaml in the reading, 1 joined;')"
check "a listed step that ran in none is named" \
  "$(contains "$out" '^# ran in none: \.github/workflows/ci-job-claude-envoy\.yaml#claude-envoy step 4 ')"
check "audit exits 1" "$(is "$status" 1)"
check "audit reads the cache alone" "$(is "$gh_calls" "")"

echo "case: check --limits skips the notes of limits' TSV and reads a key's quotes as they are"
root=$(fixture tsv-notes)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - uses: actions/cache/restore@v4
        timeout-minutes: 2
        with:
          path: .git
          key: git-cache
YAML
printf '%s\t%s\t%s\n' key limit_minutes rule \
  '.github/workflows/ci.yaml::build::uses:actions/cache/restore|with={"key":"git-cache","path":".git"}::1' 2 1.5x \
  > "$root/limits.tsv"
printf '%s\n' '# named step-kind: a note limits prints after its rows' >> "$root/limits.tsv"
run_tool "$root" check --limits "$root/limits.tsv"
check "check passes" "$(is "$status" 0)"

echo "case: limits --files writes the rows of the named file's in steps alone, from the reading of that file"
# The run of the case "the ordinal gives each of the two setup-bun steps its own runs", kept as a
# read --files ci-job-tool-fallback-arm.yaml keeps it: the reading a step a later merge adds takes
# its row from, which rebound --add then puts into the TSV of the whole reading.
make_cache files-arm 7 --files ci-job-tool-fallback-arm.yaml 46971203955
reading_tool "$fixtures/heads/$h_merge" limits --cache "$work/files-arm" --end "$t0" \
  --files .github/workflows/ci-job-tool-fallback-arm.yaml
arm_rows=$(awk -F '\t' '!/^#/ && (NR == 1 || $3 == ".github/workflows/ci-job-tool-fallback-arm.yaml")' \
  <<<"$merge_out")
check "its rows are the rows of that file's 5 in steps that limits over the whole reading wrote, and no other" \
  "$(is "$(grep -v '^#' <<<"$out" || true)" "$arm_rows")"
check "its counts cover those 5 rows alone" \
  "$(contains "$out" '^# rows: 5; by rule and fallback: 1\.5x / none 1, bounded other work / none 4$')"
check "it exits 0, each of its rows computed, and reads no log of another file's step" \
  "$(is "$status|$gh_calls" "0|")"
reading_tool "$fixtures/heads/$h_merge" limits --cache "$work/merge" --end "$t0" --files ci-job-tool-fallback-arm.yaml
check "over a cache that holds no reading of that file, it exits 2, prints no TSV, and names the reading's key" \
  "$(is "$status|$out|$(contains "$(<"$work/stderr")" "holds no reading end=$t0 days=7 files=ci-job-tool-fallback-arm\.yaml: run read first$")" '2||true')"

echo "case: rebound --add sizes the row of an in step its TSV lacks from a second TSV, and refuses a step neither holds"
# The TSV of the case "the 30-day rule", which rebound gives back byte for byte, without the row of
# Install tmux, as the TSV of a reading lacks a step a later merge adds. The --add TSV holds that
# row with a limit of 99 minutes, which rebound sizes anew, and the row of a step the TSV holds with
# 999 samples, which rebound does not use.
limits_of "$fixtures/heads/$h_lanes" thirty
whole=$out
tmux_key=$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 key)
restore_key=$(cell ci-job-daemon-go.yaml daemon-go-race-legs 4 key)
K="$tmux_key" awk -F '\t' '$1 != ENVIRON["K"]' <<<"$whole" > "$work/rebound-lacks.tsv"
K="$tmux_key" R="$restore_key" awk -F '\t' -v OFS='\t' '
  NR == 1 { print; next }
  $1 == ENVIRON["K"] { $2 = 99; print }
  $1 == ENVIRON["R"] { $8 = 999; print }' <<<"$whole" > "$work/rebound-add.tsv"
reading_tool "$fixtures/heads/$h_lanes" rebound --limits "$work/rebound-lacks.tsv" --add "$work/rebound-add.tsv"
check "exits 0 and writes the whole TSV, byte for byte" "$(is "$status|$out" "0|$whole")"
check "the added row of Install tmux is sized anew: 2 minutes, 1.5 x 9 s, not the 99 it came with" \
  "$(is "$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 limit_minutes)/$(cell ci-job-daemon-go.yaml daemon-go-race-legs 7 arithmetic)" "2/1.5 × 9 s")"
check "the cache restore's row is the TSV's own, of 1 sample, not the 999 of the --add TSV's row" \
  "$(is "$(keyed "$restore_key" samples)" 1)"
check "it makes no API call" "$(is "$gh_calls" "")"
reading_tool "$fixtures/heads/$h_lanes" rebound --limits "$work/rebound-lacks.tsv"
check "without --add it exits 2, prints no TSV, and names the step the TSV holds no row of" \
  "$(is "$status|$out|$(contains "$(<"$work/stderr")" '^rebound: \.github/workflows/ci-job-daemon-go\.yaml#daemon-go-race-legs step 7 (Install tmux) \[.*\]: .*/rebound-lacks\.tsv holds no row of it, and 0 of its name whose key the head lacks: run limits over a reading$')" '2||true')"
R="$restore_key" awk -F '\t' 'NR == 1 || $1 == ENVIRON["R"]' <<<"$whole" > "$work/rebound-add-other.tsv"
reading_tool "$fixtures/heads/$h_lanes" rebound --limits "$work/rebound-lacks.tsv" --add "$work/rebound-add-other.tsv"
check "with an --add TSV that holds no row of its key either, it exits 2, prints no TSV, and names the step and both TSVs" \
  "$(is "$status|$out|$(contains "$(<"$work/stderr")" '^rebound: \.github/workflows/ci-job-daemon-go\.yaml#daemon-go-race-legs step 7 (Install tmux) \[.*\]: .*/rebound-lacks\.tsv holds no row of it, and 0 of its name whose key the head lacks; .*/rebound-add-other\.tsv holds no row of its key either: run limits over a reading$')" '2||true')"

echo "case: limits --runs takes the reading read --runs kept with the same file of run ids"
# The reading of the case "limits --files writes the rows ...", kept as a read --runs of a file that
# names its one run keeps it: the runs whose revision holds a step a later merge added.
printf '46971203955\n' > "$work/runs-arm.txt"
make_cache runs-arm 7 --files ci-job-tool-fallback-arm.yaml --runs-file "$work/runs-arm.txt" 46971203955
reading_tool "$fixtures/heads/$h_merge" limits --cache "$work/runs-arm" --end "$t0" \
  --files ci-job-tool-fallback-arm.yaml --runs "$work/runs-arm.txt"
check "its rows are those the same reading gives without --runs, and it exits 0 with no API call" \
  "$(is "$(grep -v '^#' <<<"$out" || true)|$status|$gh_calls" "$arm_rows|0|")"
reading_tool "$fixtures/heads/$h_merge" limits --cache "$work/files-arm" --end "$t0" \
  --files ci-job-tool-fallback-arm.yaml --runs "$work/runs-arm.txt"
check "over a cache whose reading kept no list of runs, it exits 2 and names the key with the list's count and digest" \
  "$(is "$status|$out|$(contains "$(<"$work/stderr")" "holds no reading end=$t0 days=7 files=ci-job-tool-fallback-arm\.yaml runs=1:[0-9a-f]\{16\}: run read first$")" '2||true')"
printf '46971203955\nnot-a-run\n' > "$work/runs-bad.txt"
reading_tool "$fixtures/heads/$h_merge" read --end "$t0" --days 7 --cache "$work/runs-bad" \
  --files ci-job-tool-fallback-arm.yaml --runs "$work/runs-bad.txt"
check "read --runs refuses a line that is no run id: it exits 2, names the line and makes no API call" \
  "$(is "$status|$gh_calls|$(contains "$(<"$work/stderr")" "runs-bad\.txt:2: 'not-a-run' is no run id$")" '2||true')"

echo "case: a step that runs its window once per item takes one window per item"
# pull-test-images.sh pulls each image in a 120-s window of its own: one image for each consts line
# that names a file and each images line that is not blank, as the script counts them. Each image
# keeps its second pull only in its own window, so the least bound is the whole bound, and one
# image's window is one fetch's (D15).
root=$(fixture pull-images)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Pulls
on: push
jobs:
  three:
    runs-on: ubuntu-24.04
    timeout-minutes: 30
    steps:
      - uses: ./.github/actions/pull-test-images
        timeout-minutes: 9
        with:
          consts: |
            pkg/one.go Image

            pkg/two.go Image
          images: registry.example/three@sha256:0000
  one:
    runs-on: ubuntu-24.04
    timeout-minutes: 30
    steps:
      - uses: ./.github/actions/pull-test-images
        timeout-minutes: 5
        with:
          images: |
            registry.example/one@sha256:0000

YAML
pull_bound() { calc "[(r.bound.bound_seconds, r.bound.min_seconds, r.bound.one_fetch) for r in inventory.inventory_steps(Path('$root')) if r.job_id == '$1']"; }
check "three images, two consts lines beside a blank one and an images line, take 3 x 120 s, all of it their least, one image's 120 s one fetch's" \
  "$(is "$(pull_bound three)" "[(360, 360, 120)]")"
check "one image takes 120 s" "$(is "$(pull_bound one)" "[(120, 120, 120)]")"
# Push the candidate reads each archive back in a 120-s window of its own, and refuses unless it
# holds as many archives as its row's legs. Its count is keyed to the step: its workflow file, its
# job and its name.
root=$(fixture candidate-legs)
cat > "$root/.github/workflows/image-candidate.yaml" <<'YAML'
name: Candidate legs
on: push
jobs:
  listener:
    runs-on: ubuntu-24.04
    strategy:
      matrix:
        include:
          - target: first
            legs: 2
          - target: second
            legs: 2
    steps:
      - name: Push the candidate
        env:
          LEGS: ${{ matrix.legs }}
        run: |
          archives=("$RUNNER_TEMP"/digests/*)
          if [ "${#archives[@]}" -ne "$LEGS" ]; then
            exit 1
          fi
          for archive in "${archives[@]}"; do
            skopeo inspect --raw "docker://$IMAGE@sha256:${archive##*/}" 2> "$RUNNER_TEMP/inspect.err"
          done
YAML
candidate_bound() { calc "[r.bound.bound_seconds for r in inventory.inventory_steps(Path('$root')) if r.display_name == 'Push the candidate']"; }
check "Push the candidate, each row of its job naming legs: 2, takes 2 x 120 s" "$(is "$(candidate_bound)" "[240]")"
sed -i 's/if \[ "\${#archives\[@\]}" -ne "\$LEGS" \]; then/if (( ${#archives[@]} != LEGS )); then/' \
  "$root/.github/workflows/image-candidate.yaml"
check "its test of the count rewritten as (( \${#archives[@]} != LEGS )) still takes 2 x 120 s" \
  "$(is "$(grep -c '(( ${#archives\[@\]} != LEGS ))' "$root/.github/workflows/image-candidate.yaml") $(candidate_bound)" "1 [240]")"
sed -i '0,/^            legs: 2$/s//            legs: 3/' "$root/.github/workflows/image-candidate.yaml"
check "and with one row of legs: 3, the largest, 3 x 120 s" "$(is "$(candidate_bound)" "[360]")"

echo "case: a registry-read step that reads once per item of a loop, and no row counts, fails loudly, naming the step"
# The same step in another workflow file has no identity entry in bounds.BOUNDS, so how many archives
# it reads is known only when it runs.
cp "$root/.github/workflows/image-candidate.yaml" "$root/.github/workflows/other-candidate.yaml"
run_tool "$root" list
check "list exits 1" "$(is "$status" 1)"
check "and names the step and its loop" \
  "$(contains "$out" "^ValueError: \.github/workflows/other-candidate\.yaml#listener step 1 (Push the candidate): its run reads the registry once for each item of the loop 'for archive in \"\${archives\[@\]}\"'")"
root=$(fixture read-loops)
# read_loop_step <file> <run lines>: a workflow whose one job's one step, "Read each tag", runs those lines.
read_loop_step() {
  printf 'name: Reads\non: push\njobs:\n  reads:\n    runs-on: ubuntu-24.04\n    steps:\n      - name: Read each tag\n        run: |\n%s\n' \
    "$2" > "$root/.github/workflows/$1"
}
read_loop_step reads.yaml '          while IFS= read -r tag; do
            registry_read crane digest "ghcr.io/example/tool:$tag"
          done < tags.txt'
run_tool "$root" list
check "a while read loop around registry_read: list exits 1 and names the step and its loop" \
  "$(is "$status|$(contains "$out" "^ValueError: \.github/workflows/reads\.yaml#reads step 1 (Read each tag): its run reads the registry once for each item of the loop 'while IFS= read -r tag'")" "1|true")"
read_loop_step reads.yaml '          xargs -n 1 .github/scripts/release-push.sh registry-read crane digest < refs.txt'
run_tool "$root" list
check "an xargs that runs a registry read: list exits 1 and names the step and its xargs" \
  "$(is "$status|$(contains "$out" "^ValueError: \.github/workflows/reads\.yaml#reads step 1 (Read each tag): its run reads the registry once for each item of the loop 'xargs -n 1 \.github/scripts/release-push\.sh registry-read crane digest < refs\.txt'")" "1|true")"
read_loop_step reads.yaml '          while :; do
            registry_read crane digest "ghcr.io/example/tool:$(head -n 1 tags.txt)" && break
          done'
run_tool "$root" list
check "a while : loop around registry_read, which makes its own attempts in a window of its own: list exits 1 and names the loop" \
  "$(is "$status|$(contains "$out" "^ValueError: \.github/workflows/reads\.yaml#reads step 1 (Read each tag): its run reads the registry once for each item of the loop 'while :'")" "1|true")"
read_loop_step reads.yaml '          started=$(date +%s)
          while :; do
            if skopeo inspect --raw "docker://$IMAGE@$digest" 2> "$RUNNER_TEMP/inspect.err"; then
              break
            fi
            [ $(($(date +%s) - started)) -lt 120 ] || exit 1
            sleep 5
          done'
check "a while : loop of the attempts of one skopeo inspect is that read's window: 120 s" \
  "$(is "$(calc "[r.bound.bound_seconds for r in inventory.inventory_steps(Path('$root'))]")" "[120]")"

echo "case: registry reads through a step's own function are reads at each call"
read_loop_step reads.yaml '          image_digest() {
            registry_read crane digest "$1"
          }
          for tag in first second; do
            image_digest "$tag"
          done'
run_tool "$root" list
check "a for loop calling the function is refused by step and loop" \
  "$(is "$status|$(contains "$out" "^ValueError: \.github/workflows/reads\.yaml#reads step 1 (Read each tag): its run reads the registry once for each item of the loop 'for tag in first second'")" "1|true")"
function_loops=$(with_sl <<'PY'
definition = 'image_digest() { registry_read crane digest "$1"; }\n'
for invocation in ('while image_digest latest; do break; done',
                   'until image_digest latest; do break; done',
                   'for tag in first second; do digest="$(image_digest "$tag")"; done',
                   'wrapper() { image_digest "$1"; }\nwhile true; do wrapper latest; break; done'):
    print(bounds._read_loop(definition + invocation) is not None)
print(bounds._read_loop(definition + 'image_digest latest') is None)
print(all(callable(entry["size"]) for entry in bounds.BOUNDS.values()))
place = bounds.StepPlace(".github/workflows/image-candidate.yaml", "listener", "Push the candidate")
bound = bounds.match_bound(Path("."), "", ".github/scripts/install-frozen-bun.sh 90",
                           legs=[{"legs": 2}], step=place)
print((bound.name, bound.bound_seconds) == ("registry-read", 240))
PY
)
check "while, until, command substitution and a second function follow the read; no loop is no refusal; every entry has a sizer; identity precedes commands" \
  "$(is "$(sort -u <<<"$function_loops")" True)"

echo "case: Determine latest's runtime commit count takes one read and its run, and no silent one-read default"
root=$(fixture determine-latest)
latest=$(with_sl "$repo_root" "$root" <<'PY'
import copy
import io
from argparse import Namespace
from contextlib import redirect_stdout
from step_limits_yaml import _load_yaml_file
import yaml

repo, root = Path(sys.argv[1]), Path(sys.argv[2])
file = ".github/workflows/release-envoy-listener.yaml"
job = "release_publish"
step = copy.deepcopy(next(step for step in _load_yaml_file(repo / file)["jobs"][job]["steps"]
                          if step.get("name") == "Determine latest"))
document = {"name": "Latest", "on": "push", "jobs": {
    job: {"runs-on": "ubuntu-24.04", "timeout-minutes": 10, "steps": [step]}}}
(root / file).write_text(yaml.safe_dump(document, sort_keys=False))
record, = inventory.inventory_steps(root)
bound = record.bound
print((bound.name, bound.bound_seconds, bound.min_seconds, bound.one_fetch, bound.case, record.own_limit))
print(sl.bounded_limit(bound.bound_seconds, bound.case, 23, 10, minimum=bound.min_seconds,
                       one_fetch=bound.one_fetch).final)
print(bound.note)
place = bounds.StepPlace(file, job, step["name"])
del bounds.BOUNDS[place]
try:
    with redirect_stdout(io.StringIO()):
        inventory.cmd_list(Namespace(root=str(root), json=False))
except ValueError as exc:
    print(f"REFUSED: {exc}")
else:
    print("NOT REFUSED")
PY
)
check "the identity entry keeps the bound, minimum, one-fetch window, other-work case and 3-minute limit" \
  "$(contains "$latest" "^('registry-read', 120, 120, 120, 'other work', 3)$")"
check "one read's window plus 1.5 x the 23-s run still gives 3 minutes" "$(contains "$latest" '^3$')"
check "its note counts the two reads and the runtime commit loop, and names one read's window and D15" \
  "$(contains "$latest" "^Determine latest: two registry reads before the loop, then one for each main commit newer than the run's; no run fixes that count, so it takes one read's 120-s window and its run (D15), each read trying again only within the step's limit$")"
check "without the identity entry, list refuses the fixture copy by its step name and while loop" \
  "$(contains "$latest" "^REFUSED: \.github/workflows/release-envoy-listener\.yaml#release_publish step 1 (Determine latest): its run reads the registry once for each item of the loop 'while IFS= read -r candidate'")"

echo "case: a pull step whose images line is an expression no table resolves fails loudly, naming the step"
# Its images are known only when it runs, so no bound of all its pulls can be read.
root=$(fixture pull-unresolved)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Pulls
on: push
jobs:
  leg-image:
    runs-on: ubuntu-24.04
    timeout-minutes: 30
    steps:
      - name: Pull the leg's image
        uses: ./.github/actions/pull-test-images
        timeout-minutes: 5
        with:
          images: ${{ matrix.image }}
YAML
run_tool "$root" list
check "list exits 1" "$(is "$status" 1)"
check "and names the step and its line, which no row of PULL_IMAGES_FROM resolves" \
  "$(contains "$out" "^ValueError: \.github/workflows/ci\.yaml#leg-image step 1 (Pull the leg's image): pull-test-images: the line '\${{ matrix\.image }}' of its images input holds an expression no row of PULL_IMAGES_FROM resolves")"

echo "case: the expression PULL_IMAGES_FROM resolves for envoy-smoke's job, named by a step of another workflow, fails loudly"
# A `steps.` expression names an output of its own job's step, so in another job it stands for
# whatever that job writes, though the tree holds the Dockerfile the envoy-smoke row names.
root=$(fixture pull-other-job)
mkdir -p "$root/packages/envoy/docker"
printf 'FROM ghcr.io/example/base@sha256:0000\n' > "$root/packages/envoy/docker/Dockerfile"
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Pulls
on: push
jobs:
  smoke:
    runs-on: ubuntu-24.04
    timeout-minutes: 30
    steps:
      - name: Pull the base images
        uses: ./.github/actions/pull-test-images
        with:
          images: ${{ steps.base-images.outputs.images }}
YAML
run_tool "$root" list
check "list exits 1" "$(is "$status" 1)"
check "and names the step and its line, which no row of PULL_IMAGES_FROM resolves in its job" \
  "$(contains "$out" "^ValueError: \.github/workflows/ci\.yaml#smoke step 1 (Pull the base images): pull-test-images: the line '\${{ steps\.base-images\.outputs\.images }}' of its images input holds an expression no row of PULL_IMAGES_FROM resolves in its job")"

echo "case: the ci-images steps take a window for each registry read their scripts make for each row, and one read's under D15"
# testdata/step-limits/README.md describes ci-images/: four rows the mirror copies, among them a golang
# row named by tag and one named by digest alone, three rows this repository builds, and a job of 10
# minutes that runs the two steps. The mirror's longest run is taken as 40 s and the package
# check's as 100 s, in that job and in one of 30 minutes.
ci_reads=$(with_sl "$fixtures/ci-images" <<'PY'
import sys

root = Path(sys.argv[1])
mirror = bounds.match_bound(root, "", ".github/scripts/mirror-ci-images.sh")
package = bounds.match_bound(root, "", ".github/scripts/check-ci-images.sh package")
for bound in (mirror, package):
    print(bound.bound_seconds, bound.min_seconds, bound.one_fetch, bound.case)
    print(bound.note)
records = inventory.inventory_steps(root)
print([(record.job_limits, record.bound == bound) for record, bound in zip(records, (mirror, package))])
for minutes in (records[0].job_limits[0], 30):
    calcs = [sl.bounded_limit(bound.bound_seconds, bound.case, longest, minutes, None, None, bound.min_seconds,
                              bound.one_fetch) for bound, longest in ((mirror, 40), (package, 100))]
    print(*(calc.final for calc in calcs), mirror.least_minutes(minutes), package.least_minutes(minutes))
    print(calcs[0].arithmetic)
    print(calcs[1].note or "no note")
PY
)
check "the mirror reads each of the 4 rows it copies twice, and the golang row named by tag once more, 9 reads of 120 s, all of them its least, one read's 120 s one fetch's" \
  "$(is "$(sed -n 1p <<<"$ci_reads")" "1080 1080 120 other work")"
check "it reads no built row, nor the config of the golang row named by digest alone, which claims no Go, and its note counts so" \
  "$(contains "$(sed -n 2p <<<"$ci_reads")" '^mirror-ci-images\.sh: 9 registry reads x 120 s, the digest of each of the 4 rows .* and the config of its 1 library/golang row(s), ')"
check "the package check reads the token, each of the 7 rows' manifests and each of the 3 built rows' configs, 11 reads of 120 s" \
  "$(is "$(sed -n 3p <<<"$ci_reads")" "1320 1320 120 other work")"
check "and its note counts so" \
  "$(contains "$(sed -n 4p <<<"$ci_reads")" '^check-ci-images\.sh package: 11 registry reads x 120 s, the pull token, the manifest HEAD of each of the 7 rows .* and the config of its 3 built row(s)$')"
check "the inventory gives the tree's two steps those bounds, in their job of 10 minutes" \
  "$(is "$(sed -n 5p <<<"$ci_reads")" "[([10], True), ([10], True)]")"
check "neither fits that job's limit less 1, so each takes one read's 120 s and its run (D15), 120 + 1.5 x 40 s giving 3 minutes and 120 + 1.5 x 100 s giving 5, which check holds at 2" \
  "$(is "$(sed -n 6p <<<"$ci_reads")" "3 5 2 2")"
check "the mirror's arithmetic names the one fetch, and the package check's note one read's window and D15" \
  "$(is "$(sed -n 7,8p <<<"$ci_reads")" "120 s (one fetch) + 1.5 × 40 s
bounds of 1320 s does not fit below the job's limit less 1 (9 min), and a bound below 1320 s keeps no second attempt: it takes the bound of one fetch's attempts, 120 s, and its fetches try again only within its limit (D15); the job's limit stays 10, since no job's limit rises")"
check "in a job of 30 minutes each keeps every read's window, 1080 + 1.5 x 40 s giving 19 and 1320 + 1.5 x 100 s giving 25, which check holds at 18 and 22, with no note" \
  "$(is "$(sed -n 9,11p <<<"$ci_reads")" "19 25 18 22
1080 s + 1.5 × 40 s
no note")"

echo "case: each bound that a file of the tree sizes reads the file of the tree it sizes, not this checkout's"
# A tree of its own .github/ci-images.yaml of one copied row, .github/ci-tools.yaml of the two crane
# rows of one npm second source each, ci-tools-proof.sh staging crane alone, and an envoy Dockerfile
# of two FROM lines.
root=$(fixture own-files)
mkdir -p "$root/packages/envoy/docker"
cat > "$root/.github/ci-images.yaml" <<'YAML'
registry: ghcr.io/example/ci
images:
  - upstream: docker.io/library/nats:2.15.1-alpine
    tag: nats-2.15.1-alpine-01234567
    digest: sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
YAML
cat > "$root/.github/ci-tools.yaml" <<'YAML'
tools:
  - name: crane
    primary: https://example.com/crane.tar.gz
    second_source: npm
    max_time: 10
  - name: crane-aarch64
    primary: https://example.com/crane-arm64.tar.gz
    second_source: npm
    max_time: 20
YAML
printf 'STAGED_ROWS="crane"\n' > "$root/.github/scripts/ci-tools-proof.sh"
printf 'FROM ghcr.io/example/one@sha256:0000\nFROM ghcr.io/example/two@sha256:0000\n' \
  > "$root/packages/envoy/docker/Dockerfile"
cat > "$root/.github/workflows/ci-job-ci-images.yaml" <<'YAML'
name: CI images
on: push
jobs:
  ci-images:
    runs-on: ubuntu-24.04
    timeout-minutes: 25
    steps:
      - name: Copy every image the package does not hold
        run: .github/scripts/mirror-ci-images.sh
      - name: Check the package holds every row of .github/ci-images.yaml
        run: .github/scripts/check-ci-images.sh package
      - name: Fill the copy of every tool asset the package does not hold
        run: .github/scripts/mirror-ci-tools.sh
      - name: Install crane
        uses: ./.github/actions/install-crane
      - name: Stage every row
        run: .github/scripts/ci-tools-proof.sh stage
YAML
cat > "$root/.github/workflows/ci-job-envoy-smoke.yaml" <<'YAML'
name: Envoy smoke
on: push
jobs:
  envoy-smoke:
    runs-on: ubuntu-24.04
    timeout-minutes: 30
    steps:
      - name: Pull test container images
        uses: ./.github/actions/pull-test-images
        with:
          images: ${{ steps.base-images.outputs.images }}
YAML
own_bounds() { calc "[r.bound.bound_seconds for r in inventory.inventory_steps(Path('$root'))]"; }
check "mirror-ci-images.sh's two reads of its one row, check-ci-images.sh package's token and that row, mirror-ci-tools.sh's token alone, install-crane's two ladders of crane-aarch64's 20 s, the stage's two of crane's 10 s, and the two FROM lines' pulls" \
  "$(is "$(own_bounds)" "[240, 240, 190, 300, 280, 240]")"
rm "$root/.github/ci-images.yaml"
run_tool "$root" list
check "with no .github/ci-images.yaml in the tree, list exits 1, naming the step" \
  "$(is "$status|$(contains "$out" "^ValueError: \.github/workflows/ci-job-ci-images\.yaml#ci-images step 1 (Copy every image the package does not hold): its registry reads are counted by the rows of \.github/ci-images\.yaml, and the tree holds no such file")" "1|true")"
rm "$root/.github/workflows/ci-job-ci-images.yaml" "$root/.github/workflows/ci-job-envoy-smoke.yaml"
cat > "$root/.github/workflows/tools.yaml" <<'YAML'
name: Tools
on: push
jobs:
  tools:
    runs-on: ubuntu-24.04
    steps:
      - name: Install uv
        uses: ./.github/actions/install-uv
YAML
run_tool "$root" list
check "and a fetch of a row its .github/ci-tools.yaml lacks makes list exit 1, naming the step and the row" \
  "$(is "$status|$(contains "$out" "^ValueError: \.github/workflows/tools\.yaml#tools step 1 (Install uv): it fetches the row uv of \.github/ci-tools\.yaml")" "1|true")"

echo "case: a docker run of an image no earlier step of its job pulled fails fetches as unmapped, and list makes its step in"
# An image pinned by digest, as .github/scripts/check-ci-images.sh holds every image CI fetches.
tool_image="ghcr.io/example/tool@sha256:$(printf '0123456789abcdef%.0s' 1 2 3 4)"
# pull_then_run <fixture> <the pull step's images: value, or none> <the run step's lines>: a job whose first step
# pulls that value through .github/actions/pull-test-images, where one is given, and whose next step, "Run the
# tool", is those lines. Echoes the fixture's root.
pull_then_run() {
  local root pull=""
  root=$(fixture "$1")
  [ "$2" = none ] || pull="      - name: Pull the tool's image
        uses: ./.github/actions/pull-test-images
        timeout-minutes: 2
        with:
          images: $2
"
  printf 'name: Lint\non: push\njobs:\n  lint:\n    runs-on: ubuntu-24.04\n    steps:\n%s      - name: Run the tool\n%s\n' \
    "$pull" "$3" > "$root/.github/workflows/ci.yaml"
  echo "$root"
}
root=$(pull_then_run docker-run-unpulled none "        run: docker run --rm $tool_image --version")
run_tool "$root" fetches
check "fetches exits 1" "$(is "$status" 1)"
check "names the docker run as unmapped" \
  "$(contains "$out" "^FAIL:unmapped	\.github/workflows/ci\.yaml${colon}8	.*	run: docker run --rm ghcr\.io/example/tool@sha256:[0-9a-f]* --version$")"
run_tool "$root" list
check "list makes its step in through that line" "$(contains "$out" '^in:fetch:unmapped	.*	Run the tool	')"

echo "case: after a pull-test-images step, a docker run and a docker create with no --pull=never fail fetches as unmapped"
# Only --pull=never or a row of FETCH_EXPLICIT_TABLE maps a run or a create: the pull before them maps
# neither, though the run echoes the pulled image before it runs one no env sets, and the create names
# the pulled image itself.
root=$(pull_then_run docker-run-after-pull "$tool_image" "        env:
          PULLED: $tool_image
        run: |
          echo \"\$PULLED\"; docker run --rm \"\$UNRESOLVED\" --version
          docker create \"\$PULLED\"")
run_tool "$root" fetches
check "fetches exits 1" "$(is "$status" 1)"
check "names the docker run of the image no env sets as unmapped" \
  "$(contains "$out" '^FAIL:unmapped	\.github/workflows/ci\.yaml'"${colon}"'16	.*	echo "\$PULLED"; docker run --rm "\$UNRESOLVED" --version$')"
check "names the docker create of the pulled image as unmapped" \
  "$(contains "$out" '^FAIL:unmapped	\.github/workflows/ci\.yaml'"${colon}"'17	.*	docker create "\$PULLED"$')"
run_tool "$root" list
check "list makes its step in through those lines" "$(contains "$out" '^in:fetch:unmapped	.*	Run the tool	')"

echo "case: a docker run or create under --pull=never or --pull never passes fetches as pull-never in any file, and list leaves its step work"
# A file no row of FETCH_EXPLICIT_TABLE names, with the shape of the actionlint step.
root=$(fixture docker-run-pull-never)
cat > "$root/.github/workflows/tools.yaml" <<YAML
name: Tools
on: push
jobs:
  tools:
    runs-on: ubuntu-24.04
    steps:
      - name: Check every workflow file with actionlint
        run: >-
          docker run --rm --pull=never -w /repo
          $tool_image -verbose
      - name: Create the tool's container
        run: docker create --pull never $tool_image
YAML
run_tool "$root" fetches
check "fetches exits 0" "$(is "$status" 0)"
check "maps the docker run as pull-never" \
  "$(contains "$out" "^no-network:pull-never	\.github/workflows/tools\.yaml${colon}9	.*	docker run --rm --pull=never -w /repo$")"
check "maps the docker create as pull-never" \
  "$(contains "$out" "^no-network:pull-never	\.github/workflows/tools\.yaml${colon}12	.*	run: docker create --pull never ghcr\.io/example/tool@sha256:[0-9a-f]*$")"
run_tool "$root" list
check "list leaves both steps work" \
  "$(is "$(contains "$out" '^work	.*	Check every workflow file with actionlint$')|$(contains "$out" "^work	.*	Create the tool's container$")" "true|true")"

echo "case: the same docker run with no --pull=never fails fetches as unmapped, and list makes its step in"
sed -i 's/ --pull=never / /' "$root/.github/workflows/tools.yaml"
run_tool "$root" fetches
check "fetches exits 1" "$(is "$status" 1)"
check "names the docker run as unmapped" \
  "$(contains "$out" "^FAIL:unmapped	\.github/workflows/tools\.yaml${colon}9	.*	docker run --rm -w /repo$")"
run_tool "$root" list
check "list makes its step in through that line" "$(contains "$out" '^in:fetch:unmapped	.*	Check every workflow file with actionlint	')"

summary "step-limits.py"
