set -o pipefail
mkdir -p /work/sbs; git fetch -q origin $BASE $HEAD_COMMIT
git worktree add -q /work/sbs/base $BASE && git worktree add -q /work/sbs/head $HEAD_COMMIT || exit 70
( cd packages/envoy && go build -o /work/sbs/run ./cmd/dispatch-side-by-side ) || exit 70
args=(); while read -r route; do [ -n "$route" ] && args+=(--route "$route"); done <<<"$ROUTES"
/work/sbs/run --base /work/sbs/base --head /work/sbs/head --out /work/out/sbs "${args[@]}" 2>&1 | tail -60
code=${PIPESTATUS[0]}; echo "== side by side exit $code"
head -c 6000 /work/out/sbs/report.md
exit $code
