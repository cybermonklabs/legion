set -euo pipefail
dir=$1; branch=$2
cd "$dir/checkout"
git add packages/envoy/internal/dispatch/store
git -c user.name='legion-implementer[bot]' -c user.email='343353655+legion-implementer[bot]@users.noreply.github.com' commit -q -m "scratch: a trial baseline that is not for main (INFRA-10598)"
commit=$(git rev-parse HEAD); echo "$commit"; git show --stat --format=%s HEAD | tail -5
git push -q -f "$dir/origin.git" HEAD:refs/heads/trial
git -C "$LEGION_WORKSPACE" fetch -q "$dir/origin.git" refs/heads/trial
git -C "$LEGION_WORKSPACE" push -q -f origin "$commit:refs/heads/$branch"
echo "$commit" > "$dir/trial.commit"
