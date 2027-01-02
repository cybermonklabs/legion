"""The tests that a public Go test leaves out, because a stored pass of each still holds.

The repository @stored_passes holds lists.tsv, a line for each test that a target leaves out: its label, the test's
name and why, with a tab between them. Without --repo_env=LEGION_STORED_PASSES=<file> the file is empty, so every
test runs. The step before Bazel (tools/incremental/leaveout/before-bazel.sh) writes <file>, an absolute path, and
Bazel refetches the repository when the path or the file changes. A variable rather than --override_repository:
Bazel 8 overrides a repository only by its canonical name.

The repository also cuts the lines into _BUCKETS files by a hash of the label, and stored_passes takes the lines of
one target from its bucket into `<name>.tsv`, the test's name and why, which wrapper.sh reads. So a new list reruns
the actions of the buckets that it changes, not one for each of the thousands of public tests. Only `<name>.tsv` is
an input of the test, so the key of a test changes only where its own list changes, and a list that is not empty
gives another key than the full run.
"""

_BUCKETS = 1024

def _bucket(label):
    return "b/%d.tsv" % (hash(label) % _BUCKETS)

def _stored_passes_repository_impl(rctx):
    given = rctx.getenv("LEGION_STORED_PASSES", "")
    if given and not given.startswith("/"):
        fail("LEGION_STORED_PASSES names %s, and it has to be an absolute path" % given)
    text = rctx.read(given, watch = "yes") if given else ""
    buckets = {}
    for line in text.splitlines():
        if line:
            buckets.setdefault(_bucket(line.split("\t")[0]), []).append(line + "\n")
    for i in range(_BUCKETS):
        name = "b/%d.tsv" % i
        rctx.file(name, "".join(buckets.get(name, [])))
    rctx.file("lists.tsv", text)
    rctx.file("BUILD.bazel", 'exports_files(["lists.tsv"] + glob(["b/*.tsv"]))\n')

stored_passes_repository = repository_rule(
    implementation = _stored_passes_repository_impl,
    environ = ["LEGION_STORED_PASSES"],
    doc = "The repository @stored_passes: the lists of the file that LEGION_STORED_PASSES names, or none.",
)

def _stored_passes_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".tsv")
    ctx.actions.run_shell(
        inputs = [ctx.file.lists],
        outputs = [out],
        arguments = [ctx.attr.target, ctx.file.lists.path, out.path],
        command = "LC_ALL=C awk -F '\\t' -v OFS='\\t' -v target=\"$1\" '$1 == target {print $2, $3}' \"$2\" | LC_ALL=C sort > \"$3\"",
        mnemonic = "StoredPasses",
        progress_message = "Listing the stored passes of %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

_stored_passes = rule(
    implementation = _stored_passes_impl,
    attrs = {
        "lists": attr.label(mandatory = True, allow_single_file = True),
        "target": attr.string(mandatory = True),
    },
)

def stored_passes(name, target, **kwargs):
    """The tests that the public Go test `target` leaves out: `<name>.tsv`, a line for each, its name and why.

    Args:
      name: the name of the rule, and of `<name>.tsv`.
      target: the label of the public test, as //<package>:<name>.
      **kwargs: as for any rule.
    """
    _stored_passes(name = name, target = target, lists = "@stored_passes//:" + _bucket(target), **kwargs)
