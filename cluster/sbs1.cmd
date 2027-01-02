BASE=add6ffa9a1cb7062b96f32bae714168e48bde5b7 HEAD_COMMIT=68b85973a2bc75690c118ebe6b5065338f521a83
set -o pipefail
mkdir -p /work/sbs; git fetch -q origin $BASE $HEAD_COMMIT
git worktree add -q /work/sbs/base $BASE && git worktree add -q /work/sbs/head $HEAD_COMMIT || exit 70
cat >/work/sbs/subject.json <<'JSON'
{"name": "project-writes", "routes": ["PUT /api/internal/projects/{key}/controller", "PUT /api/internal/projects/{key}/fence", "POST /api/internal/projects/{key}/outages", "GET /api/internal/repositories/{owner}/{repo}", "POST /api/v2/projects/{key}/delivery-rank", "PUT /api/v2/projects/{key}/controller", "PUT /api/v2/projects/{key}/legion/fence", "POST /api/v2/projects/{key}/legion-outages", "GET /api/v2/repositories/{owner}/{repo}/app-installation"], "tables": ["project_controllers", "legion_fences", "core_outage_items", "core_outage_effects"]}
JSON
( cd packages/envoy && go build -o /work/sbs/run ./cmd/dispatch-side-by-side ) || exit 70
/work/sbs/run --base /work/sbs/base --head /work/sbs/head --out /work/out/sbs --subject /work/sbs/subject.json 2>&1 | tail -60
code=${PIPESTATUS[0]}; echo "== side by side exit $code"
head -c 9000 /work/out/sbs/report.md
exit $code
