"""shellcheck_results: ShellCheck at error severity over each file of srcs, one action a file, and
the paths of the tree those files came from, for the test that reads the results
(.github/scripts/shellcheck-tree.sh, //.github/scripts:shellcheck_tree).

Each file is an action of its own, whose key is that file, the declared ShellCheck
(//bazel/tools:shellcheck, the release .github/ci-tools.yaml pins) and the command below. An edit
to one shell file runs ShellCheck on that file alone; every other file's result comes from the
cache, and so does the test's, unless a result changed. ShellCheck reads the file alone: --norc,
so no .shellcheckrc counts, and no --external-sources, so it opens no file a script sources.

An action writes ShellCheck's output, then one last line, `exit <status>`, and succeeds whatever
status ShellCheck exits with, so a file with an error is a cached result that fails the test, which
names the file, rather than a failed build. A ShellCheck that a signal ended (status 129 to 192:
the kernel's OOM killer, say) has no result: the action fails, so Bazel neither caches nor uploads
it, since a cached `exit 137` would fail the test on every later run until the file changed. Each
ShellCheck process may map 4 GiB (ulimit -v): ShellCheck's runtime fits its heap in that and exits
251, "out of memory", for a file that needs more, a result like any other. The largest peak over
the whole tree was 1.4 GiB resident (/usr/bin/time over each file, 2026-12-15), so each action
asks Bazel for 1500 MB of the memory it hands out: on a cold run, which ShellChecks every file,
Bazel then starts no more of them, beside the other actions it runs, than that memory holds.

The result of the file at <path> is <name>/<path> in this package's output. <name>.paths lists the
path of every file of tree, one a line: the test asks git which of them are of the shell class, and
fails on one that has no result, so srcs must keep at least each file of that class.
"""

# $1 ShellCheck, $2 the file, $3 the result. Extended analysis stays on although it is most of
# ShellCheck's time and memory: SC2218, an error, needs its control flow (checkUseBeforeDefinition
# in ShellCheck 0.11.0's src/ShellCheck/Analytics.hs).
_COMMAND = """\
ulimit -v 4194304
"$1" --norc --severity=error --format=gcc -- "$2" > "$3" 2>&1
status=$?
if [ "$status" -gt 128 ] && [ "$status" -le 192 ]; then
  cat "$3" >&2
  echo "ShellCheck ended on signal $((status - 128)) over $2, a fact of the machine and not of the file: no result" >&2
  exit "$status"
fi
echo "exit $status" >> "$3"
"""

# The lint baseline supplies the pinned tool's flags one argument per line.
# Keep stderr with a non-result so the comparison can explain the refusal.
_JSON_COMMAND = """\
ulimit -v 4194304
mapfile -t flags < "$4" || exit 2
"$1" "${flags[@]}" -- "$2" > "$3" 2> "$3.stderr"
status=$?
if [ "$status" -gt 1 ]; then
  cat "$3.stderr" >> "$3"
fi
if [ "$status" -gt 128 ] && [ "$status" -le 192 ]; then
  cat "$3" >&2
  exit "$status"
fi
printf '\\nexit %s\\n' "$status" >> "$3"
"""

# The local resources of one ShellCheck action: one CPU, and the largest peak measured above.
def _shellcheck_resources(_os, _inputs):
    return {"cpu": 1, "memory": 1500}

def _path(file):
    return file.short_path

def _shellcheck_results_impl(ctx):
    shellcheck = ctx.file._shellcheck
    results = []
    flags = ctx.file.flags
    extra = ctx.attr.sources[DefaultInfo].files if ctx.attr.sources else depset()
    if ctx.attr.sources and not flags:
        fail("%s: sources requires JSON1 flags" % ctx.label)
    for src in ctx.files.srcs:
        if not src.is_source or src.owner.workspace_name:
            fail("%s: %s is not a source file of this repository" % (ctx.label, src.short_path))
        result = ctx.actions.declare_file("%s/%s" % (ctx.label.name, src.short_path))
        ctx.actions.run_shell(
            outputs = [result],
            inputs = depset([src, flags], transitive = [extra]) if flags else [src],
            tools = [shellcheck],
            command = _JSON_COMMAND if flags else _COMMAND,
            arguments = [shellcheck.path, src.path, result.path] + ([flags.path] if flags else []),
            mnemonic = "ShellCheck",
            progress_message = "ShellCheck %s" % src.short_path,
            resource_set = _shellcheck_resources,
        )
        results.append(result)
    paths = ctx.actions.declare_file(ctx.label.name + ".paths")
    listing = ctx.actions.args()
    listing.set_param_file_format("multiline")
    listing.add_all(ctx.attr.tree[DefaultInfo].files, map_each = _path)
    ctx.actions.write(paths, listing)
    files = depset(results + [paths])
    return [DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files))]

shellcheck_results = rule(
    implementation = _shellcheck_results_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The files ShellCheck reads: a tree_files of tree that keeps every shell-class file."),
        "tree": attr.label(allow_files = True, mandatory = True, doc = "The tree aggregate whose paths <name>.paths lists."),
        "flags": attr.label(allow_single_file = True, doc = "Optional JSON1 flags file; without it the legacy error-only GCC output stays unchanged."),
        "sources": attr.label(allow_files = True, doc = "One optional declared set of files ShellCheck may source; requires flags."),
        "_shellcheck": attr.label(default = "//bazel/tools:shellcheck", allow_single_file = True, cfg = "exec"),
    },
    doc = "ShellCheck at error severity over each file of srcs, one cached action a file, and the paths of tree.",
)
