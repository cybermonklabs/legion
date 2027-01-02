[ -w /proc/$PPID/fd/1 ] && exec >/proc/$PPID/fd/1 2>&1
export PATH=/work/tmp/gz:$PATH; B=$(command -v bazelisk || command -v bazel)
$B run //:gazelle 2>&1 | grep -iE 'error|success' | tail -3; git status --porcelain --untracked-files=no | head; git diff | head -40
$B query --noshow_progress 'tests(//packages/envoy/... + //dispatch/...)' > /dev/null 2>/work/tmp/q0.err && echo "every package of envoy and dispatch loads" || tail -5 /work/tmp/q0.err
P=$(grep -v '^#' .impl9/tests.txt | sed 's#^\./#//packages/envoy/#; s#$#:all#' | tr '\n' '+' | sed 's/+$//')
$B query --noshow_progress --output=label_kind "tests($P + //packages/envoy/cmd/dispatch-seed:all) except attr(tags, manual, tests($P))" 2>/work/tmp/q.err | sed 's/^/LABEL /' | sort
tail -3 /work/tmp/q.err
