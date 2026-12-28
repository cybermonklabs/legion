#!/usr/bin/env bash
set -euo pipefail
d=/work/.tmp/rev13417-4595.HQ4sr40k
R=/work/src/legion-wt/cap-stack-13417-sparse-X6LKC1GY
zip=/work/.tmp/cap-stack.X6LKC1GY/rules_go-v0.65.0.zip
want=$(printf '%s' '1KbpPcY5RBcrw7kVoRv6jXORyfH9wR1+Q3JPSXYX8OU=' | base64 -d | od -An -tx1 | tr -d ' \n')
got=$(sha256sum "$zip" | cut -d' ' -f1)
printf 'archive sha256 %s, BCR integrity %s\n' "$got" "$want"
[[ $got == "$want" ]]
w=$(mktemp -d "$d/regen.XXXXXXXX")
echo "work=$w"
unzip -q "$zip" -d "$w/src"
cd "$w/src"
git init -q
git -c user.name=r -c user.email=r@x add -A
git -c user.name=r -c user.email=r@x commit -qm archive
git -C "$R" show 39ea9d3668e9c8d0b9e4feb621363d3bd65f56dc:patches/rules_go-action-memory.patch > "$w/am.patch"
for c in fd9344b19314f7bbf53e5cffa9355883114f8c9e 3d98dc47884e082c3a0cc88e78f343c02282830d; do
  cmp "$w/am.patch" <(git -C "$R" show "$c:patches/rules_go-action-memory.patch")
done
git apply "$w/am.patch"
git -c user.name=r -c user.email=r@x commit -qam action-memory
am=$(git rev-parse HEAD)
tree_of() {
  local rev=$1 name=$2
  git -C "$R" show "$rev:patches/rules_go-case-cap.patch" > "$w/$name.patch"
  git checkout -q --detach "$am"
  git apply --check "$w/$name.patch"
  git apply "$w/$name.patch"
  git add -A
  git -c user.name=r -c user.email=r@x commit -qm "$name"
  git rev-parse HEAD
}
base=$(tree_of fd9344b19314f7bbf53e5cffa9355883114f8c9e base)
ours=$(tree_of 3d98dc47884e082c3a0cc88e78f343c02282830d ours)
theirs=$(tree_of 39ea9d3668e9c8d0b9e4feb621363d3bd65f56dc theirs)
head=$(tree_of 459594208370b26f5612a66b392cef2b341a69d7 head)
merged=$(git merge-tree --write-tree --merge-base="$base" "$ours" "$theirs")
echo "three-way merge of patched sources: tree $merged"
echo "head patch applied:               tree $(git rev-parse "$head^{tree}")"
echo "prior 3d98dc47 patch applied:     tree $(git rev-parse "$ours^{tree}")"
[[ $merged == "$(git rev-parse "$head^{tree}")" ]] && echo 'MATCH: head patch tree == three-way merge tree'
[[ $(git rev-parse "$ours^{tree}") == "$(git rev-parse "$head^{tree}")" ]] && echo 'MATCH: head patch tree == prior approved 3d98dc47 patch tree'
git diff "$am" "$merged" > "$w/regen.patch"
git -C "$R" show 459594208370b26f5612a66b392cef2b341a69d7:patches/rules_go-case-cap.patch > "$w/head-file.patch"
sha256sum "$w/regen.patch" "$w/head-file.patch"
cmp "$w/regen.patch" "$w/head-file.patch" && echo 'BYTE-IDENTICAL: plain git diff of the merged tree == head patch file'
echo '== control: the --full-index form (3d98dc47 style) must differ'
git diff --full-index "$am" "$merged" > "$w/regen-full.patch"
if cmp -s "$w/regen-full.patch" "$w/head-file.patch"; then echo 'CONTROL FAILED: full-index equals head'; exit 1; else echo 'control fires: full-index form differs from head file'; fi
cmp "$w/regen-full.patch" "$w/ours.patch" && echo 'full-index regeneration == 3d98dc47 patch bytes'
echo '== GNU patch -F0 on a fresh pinned archive after action-memory'
mkdir "$w/gnu" && unzip -q "$zip" -d "$w/gnu"
(cd "$w/gnu" && patch -p1 -F0 --quiet < "$w/am.patch" && patch -p1 -F0 --quiet < "$w/head-file.patch" && echo 'GNU patch -F0: applied cleanly')
diff -r -q -x .git "$w/gnu" "$w/src" >/dev/null || true
git checkout -q --detach "$head"
if diff -r -q -x .git "$w/gnu" "$w/src"; then echo 'GNU-patched tree == git-applied head tree'; fi
echo '== later patches still apply on top (patch order from MODULE.bazel at head)'
for p in rules_go-sdk-test-srcs rules_go-nogo-facts-decoder rules_go-nogo-no-nolint rules_go-nogo-vet-files rules_go-nogo-read-file rules_go-nogo-xtest-path rules_go-nogo-cgo-line-paths rules_go-tool-gc-goopts rules_go-nogo-list-analyzers rules_go-test-archive-nogo rules_go-sdk-license; do
  git -C "$R" show "459594208370b26f5612a66b392cef2b341a69d7:patches/$p.patch" > "$w/$p.patch"
  (cd "$w/gnu" && patch -p1 -F0 --quiet < "$w/$p.patch") || { echo "FAILED: $p"; exit 1; }
done
git -C "$R" show "459594208370b26f5612a66b392cef2b341a69d7:bazel/patches/rules_go-test-binary.patch" > "$w/test-binary.patch"
(cd "$w/gnu" && patch -p1 -F0 --quiet < "$w/test-binary.patch") && echo 'all 13 later patches applied with -F0 after the head case-cap patch'
echo "$w" > "$d/regen.directory"
