# usage: push-step.sh <worktree> <script> <head on origin to stand on>: puts the worktree's files with the script's lines on the loop's branch
set -u
cd "$1"; b=${LOOP_BRANCH:-infra-8402/suggestion-loop}; base=$(git rev-parse "$3")
git add -u && tree=$(git write-tree) || exit 1
{ echo "scratch: one step of the loop"; echo; sed 's/^/Run: /' "$2"; } > "$TMPDIR/step-msg"
c=$(git commit-tree "$tree" -p "$base" -F "$TMPDIR/step-msg") || exit 1
old=$(git ls-remote https://github.com/cybermonklabs/legion "refs/heads/$b" | cut -f1)
echo "step $c"
exec bash /legion/scratch/tmp/edits/small.sh "$c" "$b" "${old:-new}" "$base"
