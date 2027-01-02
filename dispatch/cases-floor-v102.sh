PART=staged
set -uo pipefail
export DISPATCH_TEST_LAZY_TEMPLATES=1; mkdir -p /work/tmp/builds
git fetch --quiet --filter=blob:none --unshallow origin 2>/dev/null || git fetch --quiet --filter=blob:none origin
git fetch --quiet --filter=blob:none origin main '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
echo "HEAD $(git rev-parse HEAD)"
newest=$(git tag -l 'legion-envoy-v*' --merged HEAD --sort=-v:refname | head -1); echo "NEWEST RELEASE IN THE HEAD $newest"
[ -n "$newest" ] || exit 1
main=$(git merge-base HEAD origin/main); echo "MAIN WITHOUT THIS CHANGE $main"
git diff --name-only $main HEAD -- packages/envoy/internal/dispatch/store/migrations packages/daemon/internal/store/migrations
bad=0
printf '%s' "$ZT" | base64 -d | gunzip > packages/envoy/cmd/dispatch/zt_values_test.go
R=$PWD; M=$R/packages/envoy/internal/dispatch/store/migrations/20270101052001_projects_gated_steps_check.up.sql
compile() { (cd $R/packages/envoy && go test -c -tags testhooks,twobuild,upkeepbuild -o /work/tmp/zt-$1.test ./cmd/dispatch) || { echo "COMPILE $1 failed"; return 1; }; }
run() { bin=$1; name=$2; shift 2; echo "=== RUN-SET $name"; (cd $R/packages/envoy/cmd/dispatch && env "$@" /work/tmp/zt-$bin.test -test.v -test.timeout 15m -test.run '^TestZTValues$') > /tmp/$name.log 2>&1; rc=$?; case $name in control-*) [ $rc != 0 ] || bad=1;; *) [ $rc = 0 ] || bad=1;; esac; echo "RUN-SET $name exit=$rc"; grep -E 'zt_values_test|^(=== RUN|--- |\s+--- |PASS|FAIL|ok|panic|SKIP)|_test.go:[0-9]+:|^(artifacts_role|design_gates_step|projects_gated)' /tmp/$name.log | cut -c1-1500 | head -120; }
compile kept || exit 1
for tag in legion-envoy-v102.0.0 $main; do
  bash packages/envoy/scripts/build-dispatch-build.sh --commit $tag --out /work/tmp/builds/$tag > /tmp/build-$tag.log 2>&1; rc=$?
  echo "BUILD $tag rc=$rc $(cat /work/tmp/builds/$tag/COMMIT 2>/dev/null)"; [ $rc = 0 ] || tail -30 /tmp/build-$tag.log
done
TAGS="legion-envoy-v102.0.0 $newest"; B=/work/tmp/builds; W=ZT_MAIN_BUILD=$B/$main
O=$B/legion-envoy-v102.0.0; N=$B/$newest
run kept floor-one-step DISPATCH_PREVIOUS_BUILD=$O ZT_MODE=
run kept staged-holder-floor DISPATCH_PREVIOUS_BUILD=$O ZT_MODE=holder $W
run kept stop-floor DISPATCH_PREVIOUS_BUILD=$O ZT_MODE=stop $W
echo "--- control head-misses: the new build reads past the step criteria"
python3 - "$R/packages/envoy/internal/dispatch/api" <<'PX'
import sys
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a)); open(p,'w').write(s.replace(a,b))
sub(sys.argv[1]+"/core/issue_queries.go","from design_gates where issue = $1\n","from design_gates where issue = $1 and step <> 'criteria'\n")
sub(sys.argv[1]+"/access/projects.go","&project.CreatedAt, &project.RankRevision); err != nil {\n\t\treturn model.Project{}, err\n\t}\n","&project.CreatedAt, &project.RankRevision); err != nil {\n\t\treturn model.Project{}, err\n\t}\n\tkept := []string{}\n\tfor _, step := range project.GatedSteps {\n\t\tif step != \"criteria\" {\n\t\t\tkept = append(kept, step)\n\t\t}\n\t}\n\tproject.GatedSteps = kept\n")
PX
git diff --stat
run kept control-head-misses DISPATCH_PREVIOUS_BUILD=$O ZT_MODE=head-misses
echo "SUMMARY bad=$bad"; exit $bad
