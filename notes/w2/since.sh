unset GIT_DIR GIT_INDEX_FILE; G=/legion/repos/github.com/cybermonklabs/legion/.git; B=$(cat /legion/scratch/tmp/fd/fin11)
for t in merge_bot_tree_checks github_read_claims; do
  echo "== $t"
  for v in 60 64 68 70 71 72 73 74 75 76 77 78 79 80 82 84 86 88 91; do
    tag=$(git --git-dir=$G tag -l "legion-envoy-v$v.*" | sort -V | tail -1); [ -n "$tag" ] || continue
    n=$(git --git-dir=$G grep -lE "$t" "$tag" -- packages/envoy/internal/dispatch packages/envoy/cmd/dispatch ':!*_test.go' ':!*/migrations/*' ':!*.txt' ':!*.md' 2>/dev/null | sed 's#.*dispatch/##' | tr '\n' ' ')
    echo "$tag: $n"
  done
done
