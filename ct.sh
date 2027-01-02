#!/usr/bin/env bash
# ct.sh tree <base tree-ish> <dir> [deleted paths file]  : prints the tree of <base> with every file of <dir> put over it, and the listed paths taken out.
set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-7364
export GIT_INDEX_FILE=$(mktemp -u /legion/scratch/tmp/bc/index.XXXXXX)
trap 'rm -f "$GIT_INDEX_FILE"' EXIT
git -C $R read-tree "$2"
(cd "$3" && find . -type f | sed 's|^\./||' | sort) | while read -r p; do
	mode=$(git -C $R ls-files -s -- ":(literal)$p" | cut -d' ' -f1); printf '%s %s\t%s\n' "${mode:-100644}" "$(git -C $R hash-object -w "$3/$p")" "$p"
done | git -C $R update-index --add --index-info
if [[ -n ${4:-} ]]; then while read -r p; do git -C $R update-index --force-remove -- "$p"; done <"$4"; fi
git -C $R write-tree
