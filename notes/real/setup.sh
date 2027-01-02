set -euo pipefail
head=$1; out=$2; newest=${3:-}
src=$(git -C $LEGION_WORKSPACE rev-parse --path-format=absolute --git-common-dir)
mkdir -p "$out"
git init -q --bare "$out/origin.git"
echo "$src/objects" > "$out/origin.git/objects/info/alternates"
git -C "$out/origin.git" update-ref refs/heads/main "$head"
git -C "$out/origin.git" symbolic-ref HEAD refs/heads/main
git -C "$out/origin.git" fetch -q --no-tags "$(git -C $LEGION_WORKSPACE remote get-url origin)" 'refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
if [ -n "$newest" ]; then
  git -C "$out/origin.git" tag -l | while read -r tag; do
    if [ "$(printf '%s\n%s\n' "$tag" "$newest" | sort -V | tail -1)" != "$newest" ]; then echo "delete refs/tags/$tag"; fi
  done | git -C "$out/origin.git" update-ref --stdin
fi
git clone -q --shared "$out/origin.git" "$out/checkout"
git -C "$out/checkout" log --oneline -1
git -C "$out/checkout" tag | sort -V | tail -2
