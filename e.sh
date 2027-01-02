#!/usr/bin/env bash
# e.sh get <head> <path>... : writes those files of a commit under E.   e.sh commit <parent> <message file>: commits every file of E on it.
set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-7364 E=${E:-/legion/scratch/tmp/bc/E}
. /legion/scratch/tmp/bc/ident.sh
cmd=$1 head=$2; shift 2
if [[ $cmd == get ]]; then
	for p in "$@"; do mkdir -p "$E/$(dirname "$p")"; git -C $R show "$head:$p" >"$E/$p"; done
	exit
fi
export GIT_INDEX_FILE=/legion/scratch/tmp/bc/index.e
git -C $R read-tree "$head"
(cd $E && find . -type f | sed 's|^\./||' | sort) | while read -r p; do printf '100644 %s\t%s\n' "$(git -C $R hash-object -w "$E/$p")" "$p"; done | git -C $R update-index --add --index-info
git -C $R commit-tree "$(git -C $R write-tree)" -p "$head" -F "$1"
