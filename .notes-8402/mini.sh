set -euo pipefail; export GIT_NO_LAZY_FETCH=1
G=/dev/shm/mini-8402/mini.git; R=/legion/workspaces/cybermonklabs/legion/infra-8402
again() { for i in 1 2 3 4 5 6 7 8; do "$@" && return 0; sleep 3; done; return 1; }
need() { [ -d "$G" ] || git init -q --bare "$G"; git -C "$G" remote get-url origin >/dev/null 2>&1 || git -C "$G" remote add origin "$(git -C $R remote get-url origin)"
  git -C "$G" cat-file -e "$1^{commit}" 2>/dev/null && git -C "$G" ls-tree -r "$1" >/dev/null 2>&1 || again git -C "$G" -c pack.threads=1 fetch -q --no-tags --depth=1 --filter=blob:none origin "$1"; }
commit() { # parent message dir...
  local parent=$1 message=$2 tree f; shift 2; need "$parent"; export GIT_INDEX_FILE=$G/index.$$; rm -f "$GIT_INDEX_FILE"
  again git -C "$G" read-tree "$parent"; f=$G/list.$$
  for dir in "$@"; do
    : > "$f.info"; [ ! -f "$dir.delete" ] || sed 's/^/0 0000000000000000000000000000000000000000\t/' "$dir.delete" >> "$f.info"
    (cd "$dir" && find . -type f -printf '%m %P\n' | sort -k2) > "$f"
    sed "s#^[0-9]* #$dir/#" "$f" > "$f.paths"; again sh -c "git -C '$G' hash-object -w --no-filters --stdin-paths < '$f.paths' > '$f.ids'"
    paste -d' ' "$f.ids" "$f" | awk '{id=$1; mode=($2 ~ /^7|[1357]$/)?"100755":"100644"; sub(/^[^ ]+ [^ ]+ /,""); print mode " " id "\t" $0}' >> "$f.info"
    again sh -c "git -C '$G' update-index --add --index-info < '$f.info'"
  done
  tree=$(again git -C "$G" write-tree --missing-ok); rm -f "$GIT_INDEX_FILE" "$f" "$f".*; unset GIT_INDEX_FILE
  again git -C "$G" commit-tree "$tree" -p "$parent" -m "$message"; }
push() { again git -C "$G" -c pack.threads=1 -c pack.window=0 push -q ${3--f} origin "$1:refs/heads/$2" && echo "pushed $2 $1"; }
"$@"
