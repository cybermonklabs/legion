#!/bin/bash
# bh.sh <head> <main>: biomeheads.sh on jr.git, with main's present biome.json
cd /legion/scratch/tmp/i10462; H=$1; M=$2; W=$(mktemp -d); git -C $W init -q; G="git -C jr.git"
$G diff-tree -r --name-only --diff-filter=d $M $H | grep -E '\.(json|jsonc|ts|tsx|js|mjs|cjs)$' > $W/.list
{ echo biome.json; echo .gitignore; echo package.json; $G ls-tree -r --name-only $M -- tools/biome; $G ls-tree -r --name-only $M -- packages plugins scripts docs skills tools | grep -E '/biome\.jsonc?$'; } | sort -u > $W/.conf
while read -r p; do mkdir -p "$W/$(dirname "$p")"; $G cat-file blob "$M:$p" > "$W/$p"; done < $W/.conf
while read -r p; do mkdir -p "$W/$(dirname "$p")"; $G cat-file blob "$H:$p" > "$W/$p"; done < $W/.list
ln -s $PWD/c-onmain/node_modules $W/node_modules
echo "== $H $(wc -l < $W/.list) files, $(wc -l < $W/.conf) configs"
(cd $W; xargs -d '\n' node_modules/.bin/biome check --skip=plugin --colors=off --max-diagnostics=60 --files-ignore-unknown=true --no-errors-on-unmatched -- < .list 2>&1 | grep -E '━━|^Checked|^Found|rror' | sed 's/━*$//' | cut -c1-200 | head -40); rm -rf "$W"
