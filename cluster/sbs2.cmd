BASE=add6ffa9a1cb7062b96f32bae714168e48bde5b7 HEAD_COMMIT=68b85973a2bc75690c118ebe6b5065338f521a83 OTHER=a90286067c28d02050ad12cb0d5530e829b8d259
set -o pipefail
mkdir -p /work/tmp/sbs; git fetch -q origin $BASE $HEAD_COMMIT
git worktree add -q /work/tmp/sbs/base $BASE && git worktree add -q /work/tmp/sbs/head $HEAD_COMMIT || exit 70
cat >/work/tmp/sbs/subject.json <<'JSON'
{"name": "project-writes", "routes": ["PUT /api/internal/projects/{key}/controller", "PUT /api/internal/projects/{key}/fence", "POST /api/internal/projects/{key}/outages", "GET /api/internal/repositories/{owner}/{repo}", "POST /api/v2/projects/{key}/delivery-rank", "PUT /api/v2/projects/{key}/controller", "PUT /api/v2/projects/{key}/legion/fence", "POST /api/v2/projects/{key}/legion-outages", "GET /api/v2/repositories/{owner}/{repo}/app-installation"], "tables": ["project_controllers", "legion_fences", "core_outage_items", "core_outage_effects"]}
JSON
( cd packages/envoy && go build -o /work/tmp/sbs/run ./cmd/dispatch-side-by-side ) || exit 70
/work/tmp/sbs/run --base /work/tmp/sbs/base --head /work/tmp/sbs/head --out /work/out/sbs --subject /work/tmp/sbs/subject.json 2>&1 | tail -60
code=${PIPESTATUS[0]}; echo "== side by side exit $code"
head -c 9000 /work/out/sbs/report.md
if [ -n "${OTHER-}" ]; then
  git fetch -q origin $OTHER && git worktree add -q /work/tmp/sbs/other $OTHER
  for at in other head; do echo "== the recovered writes at $at"; ( cd /work/tmp/sbs/$at/packages/envoy && go test -tags testhooks ./internal/dispatch/app -count=1 -run '^TestARepeatOfAnotherAgentOfThePerson$' 2>&1 | grep -aE '^ok|FAIL|_test.go:4[0-9][0-9]: the' | cut -c1-260 | head -12 ); done
fi
exit $code
