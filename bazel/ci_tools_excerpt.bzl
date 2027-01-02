"""ci_tools_excerpt: the named rows of .github/ci-tools.yaml alone, for a test that reads a few.

The rule writes `name`.yaml with bazel/ci-tools-excerpt.sh, whose header says what it copies and
what it refuses. A test that holds the excerpt, and not the manifest, keys on the named rows' lines:
an edit to another row, or to a comment on a line of its own, leaves the excerpt's bytes and the
test's key as they were.

That is a cache key and not a selection: where CI selects with bazel-diff, on pushes to main and on
the merge bot's staging pushes, bazel-diff still selects every test that holds an excerpt of a
manifest the change edits, since it hashes the excerpt's inputs and not its output. Bazel then
answers each such test from its cache wherever its excerpt came out the same.

The rule lives apart from bazel/ci_tools.bzl, whose repository rules every tool fetch runs: an edit
here re-runs no fetch.
"""

def _ci_tools_excerpt_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".yaml")
    args = ctx.actions.args()
    if ctx.attr.registry:
        args.add("--registry")
    args.add(ctx.file.ci_tools)
    args.add(out)
    args.add_all(ctx.attr.rows)
    ctx.actions.run(
        executable = ctx.executable._excerpt,
        arguments = [args],
        inputs = [ctx.file.ci_tools],
        outputs = [out],
        mnemonic = "CiToolsExcerpt",
        progress_message = "Copying the rows %{label} names out of .github/ci-tools.yaml",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

ci_tools_excerpt = rule(
    implementation = _ci_tools_excerpt_impl,
    attrs = {
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The tool manifest: //:.github/ci-tools.yaml."),
        "registry": attr.bool(doc = "Copy the manifest's top-level registry: line too, for a reader that fetches a row's ghcr-mirror copy from that package."),
        "rows": attr.string_list(mandatory = True, allow_empty = False, doc = "The names of the rows to copy."),
        "_excerpt": attr.label(default = "//bazel:ci-tools-excerpt.sh", executable = True, cfg = "exec", allow_single_file = True),
    },
    doc = "`name`.yaml: the named rows of the manifest as a `tools:` list of its shape (bazel/ci-tools-excerpt.sh), so a test that reads a few rows holds only those.",
)
