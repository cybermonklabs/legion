"""The rule class of test_parts.bzl's merged directories, apart from the loads that test_parts.bzl
needs for its tests (the Bun and Go defs among them): bazel-diff hashes each target with its rule
class's .bzl file and every file that file loads. Bazel names a rule class after its first
assignment, so the kind keeps its private name; the public name at the end lets test_parts.bzl
load it.
"""

def _merged_directories_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = 'set -eu; out=$1; shift; mkdir -p "$out"; for dir in "$@"; do cp -RL -- "$dir/." "$out/"; done',
        arguments = [output.path] + [directory.path for directory in ctx.files.directories],
        inputs = ctx.files.directories,
        outputs = [output],
        mnemonic = "MergedDirectories",
        progress_message = "Merging the directories of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

_merged_directories = rule(
    implementation = _merged_directories_impl,
    attrs = {"directories": attr.label_list(mandatory = True)},
    doc = "One directory holding the files of each of directories, so a test that reads one directory " +
          "takes outputs that separate actions write, and no action does another's work again.",
)

merged_directories_rule = _merged_directories
