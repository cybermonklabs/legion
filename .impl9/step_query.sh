[ -w /proc/$PPID/fd/1 ] && exec >/proc/$PPID/fd/1 2>&1
export PATH=/work/tmp/gz:$PATH; B=$(command -v bazelisk || command -v bazel)
P=$(grep -v '^#' .impl9/tests.txt | sed 's#^\./#//packages/envoy/#; s#$#:all#' | tr '\n' '+' | sed 's/+$//')
$B query --noshow_progress --output=label_kind "tests($P + //packages/envoy/cmd/dispatch-seed:all) except attr(tags, manual, tests($P))" 2>/work/tmp/q.err | sed 's/^/LABEL /' | sort
tail -3 /work/tmp/q.err
