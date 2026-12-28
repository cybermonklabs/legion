#!/usr/bin/env bash
set -euo pipefail
base=bcba0cb075ff26b6df2b0906d8777c59999e84fa
proof=/work/restore-discard-pair
[[ $(git rev-parse HEAD) == "$base" && -z $(git status --porcelain) ]]
root=$PWD
inputs=$RT_INPUTS
builds=$(mktemp -d "$TMPDIR/discard-pair.XXXXXXXX")
bin=$builds/bin
mkdir -p "$proof" "$bin"
sha256sum "$inputs/"* | tee "$proof/inputs.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd packages/dispatch && bun ../contracts/scripts/gen-api.ts && bun run build:contracts)

for target in cmd/dispatch:dispatch cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer \
  internal/cipher/ciphertest/requestseed:requestseed internal/testnats/cmd/natsd:natsd; do
  go -C "$root/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$base" -o "$bin/${target#*:}" "./${target%%:*}"
done

tree() { awk -v name="$1" '$1 == name { print $2; seen++ } END { if (seen != 1) exit 1 }' "$inputs/trees.tsv"; }
build() {
  local name=$1
  git restore --source=HEAD --staged --worktree -- .
  git apply --index "$inputs/$name.patch"
  [[ $(git write-tree) == "$(tree "$name")" ]]
  (cd packages/dispatch && DISPATCH_BUILD="$(tree "$name")" bun run build:web --outDir "$builds/$name")
}
for name in writer-old reader-old writer-fixed reader-fixed; do
  build "$name"
done
sha256sum "$builds/"*/index.html "$bin/dispatch" | tee "$proof/builds.txt"
for pair in old fixed; do
  ! cmp -s "$builds/writer-$pair/index.html" "$builds/reader-$pair/index.html"
done

cd packages/dispatch
cp "$inputs/restore-edits-mirror-regression.test.ts" web/src/features/writes/
bun run test:web web/src/features/writes/restore-edits-mirror-regression.test.ts \
  web/src/features/writes/write-storage.test.ts web/src/features/writes/write-store.test.ts \
  web/src/features/writes/PendingWritesIndicator.test.tsx web/src/features/inbox/draft-store.test.ts \
  2>&1 | tee "$proof/units.log"
for expected in 'reopening a discarded writer' 'the owning tab can still load a request it kept' 'a legacy session-only request' 'a refused mirror'; do
  grep -F "(pass) restart copy: $expected" "$proof/units.log"
done
cat "$inputs/restart-draft.ts" "$inputs/ownership-extra.ts" "$inputs/rollback-cases.ts" \
  "$inputs/proxy-cases.ts" "$inputs/discard-browser.ts" > e2e/restart-draft.multiprocess.e2e.ts
cp "$inputs/restart-witness-proxy.ts" e2e/
python3 - "$inputs" <<'PY'
from pathlib import Path
import sys
p = Path('e2e/round-robin-proxy.ts')
s = p.read_text()
for old, new in {
    '      if (pathname.includes("/_proxy/")) return answerOwn(request, pathname);': '      if (pathname === "/_restart-witness/comments") return restartWitnessControl(request);\n      if (pathname.includes("/_proxy/")) return answerOwn(request, pathname);',
    '        return forward(request, target, headers, body);': '        const observed = await restartWitnessComment(request, target, upstreamUrl(request, upstreams[target].origin, false), headers, body);\n        return observed ?? forward(request, target, headers, body);',
}.items():
    assert s.count(old) == 1, old
    s = s.replace(old, new)
p.write_text('import { restartWitnessComment, restartWitnessControl } from "./restart-witness-proxy";\n' + s)
PY

browser() {
  local label=$1 earlier="$builds/$1-b"
  shift
  mkdir "$earlier"
  ln "$bin/dispatch" "$earlier/envoy-dispatch"
  ln -s "$builds/writer-$label" "$earlier/web"
  [[ -x "$earlier/envoy-dispatch" && -r "$earlier/web/index.html" ]]
  env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
    RESTART_DRAFT_MODE=reader \
    DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$bin/dispatch" \
    DISPATCH_E2E_ISSUER_BIN="$bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$bin" \
    DISPATCH_E2E_WEB_DIST="$builds/reader-$label" DISPATCH_E2E_BINARY_B="$earlier/envoy-dispatch" \
    DISPATCH_E2E_WEB_DIST_B="$earlier/web" TEST_UNDECLARED_OUTPUTS_DIR="$proof" \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$proof/$label.json" \
    bun run e2e:multiprocess:run -- --project=chromium --workers=1 --retries=0 \
    --reporter=line,json --trace=retain-on-failure --output "$proof/$label" "$@" \
    e2e/restart-draft.multiprocess.e2e.ts 2>&1 | tee "$proof/$label.log"
}
if browser old --grep 'reopening a discarded writer'; then
  echo 'The old browser pair unexpectedly passed the Discard control' >&2
  exit 1
fi
python3 - "$proof/old.log" "$proof/old.json" <<'PY'
import json
from pathlib import Path
import sys
results = json.loads(Path(sys.argv[2]).read_text())
assert {k: results['stats'][k] for k in ('expected', 'unexpected', 'skipped', 'flaky')} == {
    'expected': 0, 'unexpected': 2, 'skipped': 0, 'flaky': 0,
}, results['stats']
stack = results['suites'].copy()
errors = {}
while stack:
    suite = stack.pop()
    stack.extend(suite.get('suites', []))
    for spec in suite.get('specs', []):
        errors[spec['title']] = [error['message'] for test in spec['tests']
                                for run in test['results'] for error in run['errors']]
assert len(errors) == 2 and all(
    any('discarded write does not send after the old session is restored' in error for error in row)
    for row in errors.values()
), errors
marker = 'restart-draft discarded-session-reopened '
events = [json.loads(line[len(marker):]) for line in Path(sys.argv[1]).read_text().splitlines() if line.startswith(marker)]
assert {event['reopenWith'] for event in events} == {'a', 'b'} and len(events) == 2, events
for event in events:
    attempts = event['attempts']
    assert attempts[0]['upstream'] == 'b' and attempts[0]['status'] is None and attempts[0]['clientClosed'], event
    assert any(attempt['upstream'] == event['reopenWith'] and attempt['key'] == attempts[0]['key'] and attempt['body'] == attempts[0]['body'] for attempt in attempts[1:]), event
print('Both old builds sent the original discarded payload after the old session was reopened')
PY
browser fixed --grep 'reopening a discarded writer|proxy witness chromium hold explicit Retry|proxy witness chromium commit explicit Retry'
jq -e '.stats | .expected == 4 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$proof/fixed.json"
