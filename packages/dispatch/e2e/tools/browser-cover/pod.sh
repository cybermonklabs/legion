# shellcheck shell=bash
# pod.sh, the browser-cover Job's container script: render.sh puts it into the Job's args, and the
# container runs it with bash -c, $1 the repository URL. One shard of the Dispatch browser full lane
# of cybermonklabs/legion with coverage, in the image ci.yaml's test-browser job runs in, as its uid
# 1001. It builds what the lane's Bazel inputs give a shard (the web dist with its hidden source
# maps, the historical web dist, the suite's Go programs) with the Dispatch server built `-cover
# -covermode=atomic`, adds the plants (plant/*: a coverage socket in the server, a per-row hook
# appended to every spec), runs .github/scripts/dispatch-browser-shard-suite.sh as a full-lane
# target with `--split <shard>/<shards>` over every spec of the stack, and prints one gzip+base64
# JSON document of each row's executed web sources and Go files between BS-RESULT-BEGIN and
# BS-RESULT-END. From the environment:
#   BS_SHA         the 40-hex commit
#   BS_STACK       real or stub
#   BS_SHARD, BS_SHARDS  this pod's part of the stack's rows
#   BS_FILTER      an extended regex: only specs whose path matches it run (a smoke run); empty: all
#   BS_RUN_TIMEOUT seconds the suite may take
#   BS_PLANTS      base64 of a tar.gz of plant/*
# The pod ends with BS-DONE; setup that fails prints BS-SETUP-FAILED and exits 0.
set -uo pipefail
repo=$1
W=/work
mkdir -p "$W/bin" "$W/home" "$W/tmp" "$W/gopath" "$W/gocache" "$W/plants" "$W/res" "$W/out" "$W/cov" "$W/goexit" || { echo "BS-SETUP-FAILED cannot make $W's directories"; echo BS-DONE; exit 0; }
say() { printf 'browser-cover %s: %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
fail_setup() { say "setup failed: $*"; echo "BS-SETUP-FAILED $*"; echo BS-DONE; exit 0; }
[[ ${BS_SHA:-} =~ ^[0-9a-f]{40}$ && ${BS_STACK:-} =~ ^(real|stub)$ && ${BS_SHARD:-} =~ ^[1-9][0-9]*$ && ${BS_SHARDS:-} =~ ^[1-9][0-9]*$ ]] \
  || fail_setup "BS_SHA, BS_STACK, BS_SHARD or BS_SHARDS is not of its shape"
say "start, pod $(hostname), uid $(id -u), $(nproc) CPUs, $BS_STACK shard $BS_SHARD/$BS_SHARDS of $BS_SHA, filter '${BS_FILTER:-}'"
[ "$(uname -m)" = x86_64 ] || fail_setup "the machine is $(uname -m)"
for tool in git curl jq python3 initdb pg_ctl openssl flock weed awk; do
  command -v "$tool" > /dev/null || fail_setup "the image holds no $tool"
done
printf '%s' "${BS_PLANTS:-}" | base64 -d | tar -xz -C "$W/plants" || fail_setup "unpack the plants"
say "plants: $(ls "$W/plants" | tr '\n' ' ')"
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
started_at=$(date -u +%FT%TZ)

git init -q "$W/repo" && git -C "$W/repo" fetch -q --depth 1 --no-tags "$repo" "$BS_SHA" > "$W/fetch.log" 2>&1 \
  || { cat "$W/fetch.log"; fail_setup "git fetch of $BS_SHA"; }
tree=$W/tree
git -C "$W/repo" worktree add -q --detach "$tree" "$BS_SHA" || fail_setup "worktree"

# The tree's Go (go.work's toolchain) and Bun (.github/ci-tools.yaml's bun-linux-x64 row).
gover=$(awk '$1 == "toolchain" {sub(/^go/, "", $2); print $2; exit}' "$tree/go.work")
[ -n "$gover" ] || gover=$(awk '$1 == "go" {print $2; exit}' "$tree/go.work")
[[ $gover =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ ]] || fail_setup "go.work names no Go version ('$gover')"
digest=$(curl -fsSL --retry 5 'https://go.dev/dl/?mode=json&include=all' | jq -r --arg f "go$gover.linux-amd64.tar.gz" '.[].files[] | select(.filename == $f) | .sha256' | head -n 1)
[[ $digest =~ ^[0-9a-f]{64}$ ]] || fail_setup "go.dev lists no digest for go$gover"
curl -fsSL --retry 5 -o "$W/go.tgz" "https://go.dev/dl/go$gover.linux-amd64.tar.gz" || fail_setup "download Go $gover"
echo "$digest  $W/go.tgz" | sha256sum -c --quiet - || fail_setup "Go's archive is not sha256 $digest"
mkdir -p "$W/go" && tar -C "$W/go" -xzf "$W/go.tgz" && rm -f "$W/go.tgz" || fail_setup "unpack Go"
export PATH="$W/go/go/bin:$PATH"
tools_row() {
  awk -v want="$1" -v field="$2" '
    function end_row() { if (name == want) { if (field in f) { print f[field]; printed = 1 }; over = 1 }; split("", f); name = "" }
    over { next }
    /^tools:[[:space:]]*$/ { intools = 1; next }
    intools && /^[^[:space:]#]/ { end_row(); intools = 0; next }
    !intools { next }
    /^  - / { end_row(); if (over) next; $0 = "    " substr($0, 5) }
    /^    [A-Za-z0-9_]+:/ {
      line = substr($0, 5); key = line; sub(/:.*/, "", key)
      value = line; sub(/^[^:]*:[[:space:]]*/, "", value); sub(/[[:space:]]+#.*$/, "", value)
      if (value ~ /^".*"$/) value = substr(value, 2, length(value) - 2)
      f[key] = value; if (key == "name") name = value
    }
    END { if (!over) end_row(); exit (printed ? 0 : 1) }
  ' "$tree/.github/ci-tools.yaml"
}
version=$(tools_row bun-linux-x64 version) digest=$(tools_row bun-linux-x64 digest)
package=$(tools_row bun-linux-x64 npm_package) member=$(tools_row bun-linux-x64 npm_member)
curl -fsSL --retry 5 -o "$W/bun.tgz" "https://registry.npmjs.org/$package/-/${package##*/}-$version.tgz" || fail_setup "download bun $version"
tar -xzOf "$W/bun.tgz" "$member" > "$W/bin/bun" || fail_setup "unpack bun"
printf '%s  %s\n' "$digest" "$W/bin/bun" | sha256sum -c --quiet - || fail_setup "bun is not sha256 $digest"
chmod 0755 "$W/bin/bun" && ln -sfn bun "$W/bin/bunx" && rm -f "$W/bun.tgz"
say "Go $gover and bun $(bun --version) installed"

t=$(date +%s)
(cd "$tree" && bun install --frozen-lockfile --ignore-scripts) > "$W/bun-install.log" 2>&1 || { tail -n 40 "$W/bun-install.log"; fail_setup "bun install"; }
(cd "$tree" && DISPATCH_OPENAPI_PREBUILT=0 bun packages/contracts/scripts/gen-api.ts) > "$W/gen-api.log" 2>&1 \
  || { tail -n 60 "$W/gen-api.log"; fail_setup "generate Dispatch OpenAPI documents"; }
(cd "$tree/packages/dispatch" && DISPATCH_OPENAPI_PREBUILT=1 bun run build:contracts &&
  DISPATCH_OPENAPI_PREBUILT=1 DISPATCH_BUILD=bazel bun run build:web) > "$W/build-web.log" 2>&1 \
  || { tail -n 60 "$W/build-web.log"; fail_setup "build:contracts and build:web"; }
dist=$tree/packages/dispatch/web/dist
say "web dist built in $(( $(date +%s) - t )) s: $(find "$dist" -type f | wc -l) files, $(find "$dist" -name '*.map' | wc -l) maps"

B=$W/e2e-bin
mkdir -p "$B"
if [ "$BS_STACK" = real ]; then
  t=$(date +%s)
  legacy=$(sed -n '/name = "legacy_web_dist"/,/)/s/.*commit = "\([0-9a-f]\{40\}\)".*/\1/p' "$tree/packages/dispatch/BUILD.bazel" | head -n 1)
  [[ $legacy =~ ^[0-9a-f]{40}$ ]] || fail_setup "BUILD.bazel names no legacy_web_dist commit"
  git init -q --bare "$W/legacy-repo" && git -C "$W/legacy-repo" fetch -q --depth=1 "$repo" "$legacy" || fail_setup "fetch legacy $legacy"
  mkdir -p "$W/legacy-bin" "$W/legacy-home" "$W/legacy-tmp"
  for name in bun bunx node; do ln -sfn "$W/bin/bun" "$W/legacy-bin/$name"; done
  PATH="$W/legacy-bin:$W/go/go/bin:/usr/bin:/bin" HOME="$W/legacy-home" TMPDIR="$W/legacy-tmp" \
    BUN_INSTALL_CACHE_DIR="$W/legacy-bun-cache" DO_NOT_TRACK=1 NO_COLOR=1 \
    "$tree/packages/envoy/scripts/build-dispatch-build.sh" --commit "$legacy" --web-only --repo "$W/legacy-repo" --out "$W/legacy" > "$W/legacy.log" 2>&1 \
    || { tail -n 40 "$W/legacy.log"; fail_setup "legacy web build of $legacy"; }
  say "legacy web dist of ${legacy:0:12} built in $(( $(date +%s) - t )) s"

  t=$(date +%s)
  cp "$W/plants/cover_control.go" "$tree/packages/envoy/cmd/dispatch/zz_browserselect_cover.go" || fail_setup "plant the Go socket"
  cd "$tree/packages/envoy" || fail_setup "cd packages/envoy"
  dispatch_tags=(-tags testhooks)
  coverpkg=$(go list "${dispatch_tags[@]}" -deps -f '{{if and .Module .Module.Main}}{{.ImportPath}}{{end}}' ./cmd/dispatch | paste -sd, -) || fail_setup "go list the server's packages"
  say "the server's workspace packages: $(tr ',' '\n' <<< "$coverpkg" | wc -l)"
  go build "${dispatch_tags[@]}" -cover -covermode=atomic -coverpkg="$coverpkg" -o "$B/dispatch" ./cmd/dispatch > "$W/go-build.log" 2>&1 || { tail -n 40 "$W/go-build.log"; fail_setup "go build -cover cmd/dispatch"; }
  for pair in cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer internal/cipher/ciphertest/requestseed:requestseed \
    internal/dispatch/store/cmd/connections:connections internal/testnats/cmd/natsd:natsd; do
    go build -o "$B/${pair#*:}" "./${pair%%:*}" >> "$W/go-build.log" 2>&1 || { tail -n 40 "$W/go-build.log"; fail_setup "go build ${pair%%:*}"; }
  done
  rm -f "$tree/packages/envoy/cmd/dispatch/zz_browserselect_cover.go"
  if [ "$BS_SHARD" = 1 ]; then
    mkdir -p "$W/res/golist"
    for pair in cmd/dispatch:dispatch cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer internal/cipher/ciphertest/requestseed:requestseed \
      internal/dispatch/store/cmd/connections:connections internal/testnats/cmd/natsd:natsd; do
      tags=()
      if [ "${pair%%:*}" = cmd/dispatch ]; then tags=("${dispatch_tags[@]}"); fi
      go list "${tags[@]}" -deps -f '{{if and .Module .Module.Main}}{{.Dir}}|{{join .GoFiles ","}},{{join .CgoFiles ","}},{{join .EmbedFiles ","}}{{end}}' "./${pair%%:*}" \
        | sed "s|^$tree/||" > "$W/res/golist/${pair#*:}" || fail_setup "go list ${pair%%:*}"
    done
  fi
  cd "$W" || exit 0
  say "Go programs built in $(( $(date +%s) - t )) s"
fi

cd "$tree/packages/dispatch" || fail_setup "cd packages/dispatch"
python3 - "$BS_STACK" "${BS_FILTER:-}" > "$W/specs.txt" << 'PY' || fail_setup "list the specs"
import glob, re, sys
stack, pattern = sys.argv[1], sys.argv[2]
excluded = set(re.findall(r'"(e2e/[^"]+\.e2e\.ts)"', open("e2e/browser-step-specs.bzl").read()))
for path in sorted(glob.glob("e2e/**/*.e2e.ts", recursive=True)):
    if path in excluded or path.endswith(".multiprocess.e2e.ts") or "/__tests__/" in path:
        continue
    if (stack == "stub") != path.endswith(".stub.e2e.ts"):
        continue
    if pattern and not re.search(pattern, path):
        continue
    print(path)
PY
mapfile -t specs < "$W/specs.txt"
[ "${#specs[@]}" -gt 0 ] || fail_setup "no spec of the $BS_STACK stack"
say "${#specs[@]} specs of the $BS_STACK stack"

case $BS_STACK in
  real) projects=(--project=chromium --project=iphone --project=webkit --project=webkit-iphone --project=firefox
          --project=firefox-download-navigation --project=chromium-plain-http --project=chromium-plain-http-sign-out) ;;
  stub) projects=(--project=stub --project=stub-phone --project=stub-layout) ;;
esac
spec_args=()
for spec in "${specs[@]}"; do spec_args+=("(^|/)$(printf '%s' "$spec" | sed 's/[][(){}.^$*+?|\\]/\\&/g')\$"); done
export TMPDIR=$W/tmp
if [ "$BS_STACK" = real ]; then
  export DISPATCH_E2E_WEB_DIST=$dist DISPATCH_E2E_SERVER_BIN=$B/dispatch DISPATCH_E2E_ISSUER_BIN=$B/dev-oidc-issuer \
    DISPATCH_E2E_BROKER_BIN_DIR=$B DISPATCH_E2E_LEGACY_WEB_DIST=$W/legacy/web
  DISPATCH_E2E_PG_CONNECTIONS=$("$B/connections") || fail_setup "connections"
  export DISPATCH_E2E_PG_CONNECTIONS
fi
# Every row the stack's projects list, before and after the hook is appended: a spec that no longer
# loads with the hook gets its original text back and is reported as unhooked.
list_rows() {
  rm -f "$1" "$1.rows"
  PLAYWRIGHT_JSON_OUTPUT_NAME="$1" bunx playwright test --config e2e/playwright.config.ts "${projects[@]}" "${spec_args[@]}" --list --reporter=json > "$1.out" 2> "$1.err"
  python3 - "$1" << 'PY'
import json, os, sys
path = sys.argv[1]
rows, errors, files = [], [], []
try:
    data = json.load(open(path))
except (OSError, ValueError) as error:
    data = {}
    errors.append(f"no JSON report: {error}; stderr: {open(path + '.err').read()[-400:]}")
def walk(suite, titles):
    title = suite.get("title", "")
    here = titles + ([title] if title and not title.endswith(".ts") else [])
    for spec in suite.get("specs", []):
        for test in spec.get("tests", []):
            rows.append([test.get("projectName", ""), "e2e/" + spec.get("file", ""), " > ".join(here + [spec.get("title", "")])])
    for child in suite.get("suites", []):
        walk(child, here)
for suite in data.get("suites", []):
    walk(suite, [])
for e in data.get("errors", []):
    errors.append(str(e.get("message", ""))[:300])
    where = (e.get("location") or {}).get("file") or ""
    if where:
        files.append(os.path.relpath(where, os.getcwd()))
json.dump({"rows": rows, "errors": errors, "errorFiles": files}, open(path + ".rows", "w"))
print(len(rows))
PY
}
before=$(list_rows "$W/list-before.json") || fail_setup "list the rows: $(tail -c 600 "$W/list-before.json.err")"
cp "$W/plants/cover-hook.ts" e2e/cover-hook.ts && cp "$W/plants/closure.ts" e2e/browser-select-closure.ts || fail_setup "copy the hook"
for spec in "${specs[@]}"; do
  rel=$(python3 -c 'import os, sys; r = os.path.relpath("e2e/cover-hook", os.path.dirname(sys.argv[1])); print(r if r.startswith(".") else "./" + r)' "$spec")
  # A spec whose test object has another name (`const chordTest = stubbed(...)`) registers the
  # hooks through Playwright's base test: a hook of any test type joins the file's suite.
  if python3 -c 'import re, sys; t = open(sys.argv[1]).read(); sys.exit(0 if re.search(r"^(export\s+)?(const|let|var)\s+test\b", t, re.M) or re.search(r"import\s*\{[^}]*\b(as\s+)?test\b[^}]*\}", t) else 1)' "$spec"; then
    printf '\n// BrowserSelect coverage measurement, appended by the Job; not in the tree.\nimport { installCover as __browserSelectCover } from "%s";\n__browserSelectCover(test);\n' "$rel" >> "$spec"
  else
    printf '\n// BrowserSelect coverage measurement, appended by the Job; not in the tree.\nimport { test as __browserSelectBase } from "@playwright/test";\nimport { installCover as __browserSelectCover } from "%s";\n__browserSelectCover(__browserSelectBase);\n' "$rel" >> "$spec"
  fi
done
# A spec that no longer loads makes the whole listing fail: give back the original text of each
# file a listing error names, and list again, until the listing holds every row or names no file.
unhooked=
for attempt in 1 2 3 4; do
  after=$(list_rows "$W/list-after.json") || after=0
  bad=$(python3 - "$W/list-before.json.rows" "$W/list-after.json.rows" << 'PY'
import json, sys
from collections import Counter
before, after = json.load(open(sys.argv[1])), json.load(open(sys.argv[2]))
b = Counter(r[1] for r in before["rows"])
a = Counter(r[1] for r in after["rows"])
named = {f for f in after.get("errorFiles", []) if f}
if a == b:
    print("")
elif named:
    print(" ".join(sorted(named)))
elif sum(a.values()) > 0:
    print(" ".join(sorted(f for f in b if a.get(f, 0) != b[f])))
else:
    print("ALL")
PY
)
  [ -n "$bad" ] || break
  [ "$bad" = ALL ] && bad=$(printf '%s ' "${specs[@]}")
  say "listing with the hook lost rows; giving back: $bad; errors: $(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("errors", [])[:2])' "$W/list-after.json.rows" | cut -c1-600)"
  for spec in $bad; do git checkout -q -- "$spec" 2> /dev/null && unhooked="$unhooked $spec"; done
done
say "rows listed: $before before the hook, $after after; unhooked: ${unhooked:-none}"
cp "$W/list-before.json.rows" "$W/res/list.json"
if [ "$BS_SHARD" = 1 ]; then
  bun e2e/browser-select-closure.ts "$W/res/closure.json" "${specs[@]}" > "$W/closure.log" 2>&1 || say "closure failed: $(tail -c 400 "$W/closure.log")"
fi

# On the work volume, not the container's /tmp, whose ephemeral storage is 8Gi: the coverage
# buckets and the suite's runtime (each stack's Postgres) are large. Both paths stay short enough
# for a Unix socket's.
export BROWSERSELECT_OUT=$W/cov BROWSERSELECT_COVER_DIR=$W/gocover GOCOVERDIR=$W/goexit TEST_UNDECLARED_OUTPUTS_DIR=$W/out RUNNER_TEMP=$W/rt
mkdir -p "$W/gocover" "$W/rt"
if [ "$BS_STACK" = real ]; then
  suite=(--target $((900 + BS_SHARD)) full real --split "$BS_SHARD/$BS_SHARDS" -- "${specs[@]}")
else
  export TEST_SRCDIR=/
  suite=(--target $((800 + BS_SHARD)) full stub --web-dist "${dist#/}" --split "$BS_SHARD/$BS_SHARDS" -- "${specs[@]}")
fi
t=$(date +%s)
say "suite starts"
timeout -k 60 "${BS_RUN_TIMEOUT:-3000}" bash "$tree/.github/scripts/dispatch-browser-shard-suite.sh" "${suite[@]}" > "$W/suite.log" 2>&1
suite_exit=$?
suite_seconds=$(( $(date +%s) - t ))
say "suite exit $suite_exit after $suite_seconds s"
grep -E '^\s+[0-9]+ (failed|passed|flaky|skipped|did not run|interrupted)|^Running [0-9]+ test|::error::' "$W/suite.log" | head -n 40 | sed 's/^/browser-cover suite: /'

# Go: each flush's bucket to the files it ran (count > 0), then the exit buckets split by pid.
t=$(date +%s)

meta=$W/gocover/meta
buckets=0
if [ -d "$W/gocover/c" ] && [ -d "$meta" ]; then
  # One covdata call a row: its pre and row buckets together (both~<key>.files), and one for each
  # process's start-up (_startup.files). Each line: <output> <input dir>[,<input dir>].
  python3 - "$W/gocover/c" > "$W/buckets.txt" << 'PY'
import os, sys
root = sys.argv[1]
for proc in sorted(os.listdir(root)):
    pdir = os.path.join(root, proc)
    names = [n for n in os.listdir(pdir) if os.path.isdir(os.path.join(pdir, n))]
    keys = {n.split("~", 1)[1] for n in names if n.startswith(("pre~", "row~"))}
    for key in sorted(keys):
        dirs = [os.path.join(pdir, f"{kind}~{key}") for kind in ("pre", "row") if f"{kind}~{key}" in names]
        print(os.path.join(pdir, f"both~{key}"), ",".join(dirs))
    if "_startup" in names:
        print(os.path.join(pdir, "_startup"), os.path.join(pdir, "_startup"))
PY
  buckets=$(wc -l < "$W/buckets.txt")
  xargs -P "$(nproc)" -L 1 sh -c 'go tool covdata textfmt -i="$0,$2" -o "$1.txt" 2> "$1.err" && awk "NR > 1 && \$NF > 0 { split(\$1, a, \":\"); print a[1] }" "$1.txt" | sort -u > "$1.files"; rm -f "$1.txt"' "$meta" < "$W/buckets.txt"
fi
mkdir -p "$W/goexit-split"
for counters in "$W"/goexit/covcounters.*; do
  [ -e "$counters" ] || break
  pid=$(basename "$counters" | cut -d. -f3)
  mkdir -p "$W/goexit-split/$pid" && mv "$counters" "$W/goexit-split/$pid/"
done
for d in "$W"/goexit-split/*/; do
  [ -d "$d" ] || break
  d=${d%/}
  go tool covdata textfmt -i="$W/goexit,$d" -o "$d.txt" 2> "$d.err" && awk 'NR > 1 && $NF > 0 { split($1, a, ":"); print a[1] }' "$d.txt" | sort -u > "$d.files"
  rm -f "$d.txt"
done
say "Go buckets read in $(( $(date +%s) - t )) s: $buckets flush buckets, $(ls "$W/goexit-split" | grep -c '\.files$') exit buckets, $(cat "$W"/gocover/c/*/*.err 2> /dev/null | grep -c .) error lines"
cat "$W"/gocover/c/*/*.err 2> /dev/null | sort | uniq -c | sort -rn | head -n 5 | sed 's/^/browser-cover covdata error: /'

t=$(date +%s)
cp "$W/plants/js-map.ts" "$W/js-map.ts"
jsonl=("$W"/cov/*.jsonl)
[ -e "${jsonl[0]}" ] || { jsonl=(); say "no row wrote JavaScript coverage"; }
bun "$W/js-map.ts" "$dist" "$W/res/js-map.json" "${jsonl[@]}" > "$W/js-map.log" 2>&1 || { tail -n 20 "$W/js-map.log"; say "js-map failed"; }
cat "$W/js-map.log" | tail -n 3 | sed 's/^/browser-cover /'
say "JS mapped in $(( $(date +%s) - t )) s"
ln -sfn "$W/gocover" "$W/res/gocover"
ln -sfn "$W/goexit-split" "$W/res/goexit-split"
mkdir -p "$W/res/suite-rows" && cp "$W"/out/leg-report/rows/* "$W/res/suite-rows/" 2> /dev/null
jq -n --arg sha "$BS_SHA" --arg stack "$BS_STACK" --argjson shard "$BS_SHARD" --argjson shards "$BS_SHARDS" \
  --arg filter "${BS_FILTER:-}" --arg started "$started_at" --arg ended "$(date -u +%FT%TZ)" --argjson suiteExit "$suite_exit" \
  --argjson suiteSeconds "$suite_seconds" --argjson cpus "$(nproc)" --arg unhooked "$unhooked" --argjson listed "${before:-0}" \
  --arg go "$gover" '{sha: $sha, stack: $stack, shard: $shard, shards: $shards, filter: $filter, started: $started, ended: $ended,
    suiteExit: $suiteExit, suiteSeconds: $suiteSeconds, cpus: $cpus, unhooked: ($unhooked | split(" ") | map(select(. != ""))),
    listed: $listed, go: $go}' > "$W/res/meta.json"
python3 "$W/plants/assemble.py" "$W/res" "$W/result.json" 2>&1 | sed 's/^/browser-cover /'
if [ -s "$W/result.json" ]; then
  echo "BS-RESULT-BEGIN $(wc -c < "$W/result.json") bytes"
  gzip -9 -c "$W/result.json" | base64 -w 100
  echo "BS-RESULT-END"
else
  echo "BS-NO-RESULT"
fi
echo BS-DONE
exit 0
