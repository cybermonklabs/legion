# Applies the patch to the commit of the run, runs CMD at the repository's root, and stores what CMD changed.
set -uo pipefail
export GOTOOLCHAIN=auto TMPDIR=/work/tmp OUT=/work/out; mkdir -p "$TMPDIR/bin" "$OUT"
. "$RT_INPUTS/settings"
git config user.name check; git config user.email check@example.invalid
git update-index -q --refresh; [ ! -s "$RT_INPUTS/patch" ] || { git apply --index --whitespace=nowarn "$RT_INPUTS/patch" || exit 70; git commit -qm patch; }
echo "== tree $(git rev-parse 'HEAD^{tree}')"
curl -fsSL --retry 3 -o $TMPDIR/bin/bazel https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 &&
  echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $TMPDIR/bin/bazel" | sha256sum -c - >/dev/null && chmod 0755 $TMPDIR/bin/bazel || exit 70
export PATH="$TMPDIR/bin:$PATH" BZ="$TMPDIR/bin/bazel --host_jvm_args=-Xmx8g"
bash -c "$CMD" >"$OUT/cmd.log" 2>&1; code=$?
git add -A; git diff --cached --binary >"$OUT/update.patch"
grep -vE '^go: downloading|^\[[0-9,]+ / |^Loading|^Analyzing' "$OUT/cmd.log" | tail -n "${LINES_SHOWN-300}" | cut -c1-700
echo "== changed: $(wc -c <"$OUT/update.patch") bytes"; echo "== exit $code"; exit $code
