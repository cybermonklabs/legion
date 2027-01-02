BASE=4e0ff0c04ed5ac280dc4ee9f3d8a627afacf015f HEAD_COMMIT=0b1db530edf7bd256a01b0b9e196db72726d07c0
set -o pipefail
mkdir -p /work/tmp/sbs; git fetch -q origin $BASE $HEAD_COMMIT
git worktree add -q /work/tmp/sbs/base $BASE && git worktree add -q /work/tmp/sbs/head $HEAD_COMMIT || exit 70
cat >/work/tmp/sbs/subject.json <<'JSON'
{"name": "project-writes", "routes": ["PUT /api/internal/projects/{key}/controller", "PUT /api/internal/projects/{key}/fence", "POST /api/internal/projects/{key}/outages", "GET /api/internal/repositories/{owner}/{repo}", "POST /api/v2/projects/{key}/delivery-rank", "PUT /api/v2/projects/{key}/controller", "PUT /api/v2/projects/{key}/legion/fence", "POST /api/v2/projects/{key}/legion-outages", "GET /api/v2/repositories/{owner}/{repo}/app-installation"], "tables": ["project_controllers", "legion_fences", "core_outage_items", "core_outage_effects"]}
JSON
( cd packages/envoy && go build -o /work/tmp/sbs/run ./cmd/dispatch-side-by-side ) || exit 70
one() { # out, more flags
  out=$1; shift
  /work/tmp/sbs/run --base /work/tmp/sbs/base --head /work/tmp/sbs/head --out /work/out/$out --subject /work/tmp/sbs/subject.json "$@" 2>&1 | tail -60
  code=${PIPESTATUS[0]}; echo "== $out exit $code"; date -u +%H:%M
}
filter=(--route 'PUT /api/internal/projects/{key}/controller' --route 'PUT /api/internal/projects/{key}/fence' --route 'POST /api/internal/projects/{key}/outages' --route 'GET /api/internal/repositories/{owner}/{repo}' --route 'POST /api/v2/projects/{key}/delivery-rank' --route 'PUT /api/v2/projects/{key}/controller' --route 'PUT /api/v2/projects/{key}/legion/fence' --route 'POST /api/v2/projects/{key}/legion-outages' --route 'GET /api/v2/repositories/{owner}/{repo}/app-installation')
one sbs-nine "${filter[@]}"
head -c 9000 /work/out/sbs-nine/report.md
[ "$code" = 2 ] && exit 2
one sbs-whole
head -c 12000 /work/out/sbs-whole/report.md
exit $code
