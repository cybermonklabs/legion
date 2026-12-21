"""tree_files: the files of a tree aggregate (a :tree filegroup, bazel/tree-aggregates.sh) that one
check reads, as the data of its test in place of the whole tree.

A check that walks the tree reads only the files its walk keeps: gofmt -l keeps each *.go file, and
a lint of the workflows keeps each workflow and action file. With the whole tree as its data, its
key holds every file, and a change to any of them, a migration or a README, runs it again for
nothing. tree_files keeps the files of srcs that the check's own selectors keep, by each file's name
or directory, and the files it opens by path, so the test's key holds those files alone. It reads
paths and names only, at analysis, so an edit to any other file of the tree leaves its output, and
the test's cached result, as they were. A file of the kind that a change adds anywhere joins srcs
through its package's all_files, and so joins the output: no list names each file.

A file is kept where any of these holds:
  names        its own name is one of them (`action.yml`);
  name_prefixes, name_suffixes
               its own name starts or ends with one of them (`Dockerfile.`, `.go`);
  parent_names the own name of the directory that holds it is one of them (`bin`: a file
               directly in any directory named bin);
  directories  its path is below one of them, a path from the repository's root (`.github`);
  paths        its path is one of them. Each must name a file of srcs, or the analysis fails, so a
               check never loses a file it opens by path in silence.
A file whose own name ends with one of drop_name_suffixes is left out where only names, prefixes,
suffixes, parent_names or directories keep it (`_test.go`, for a walk that skips test files); a
file paths names is kept all the same.
An output that keeps no file fails the analysis too: a check run over nothing proves nothing.
"""

def _tree_files_impl(ctx):
    names = {name: True for name in ctx.attr.names}
    prefixes = tuple(ctx.attr.name_prefixes)
    suffixes = tuple(ctx.attr.name_suffixes)
    dropped = tuple(ctx.attr.drop_name_suffixes)
    parents = {parent: True for parent in ctx.attr.parent_names}
    directories = tuple([directory.rstrip("/") + "/" for directory in ctx.attr.directories])
    paths = {path: False for path in ctx.attr.paths}
    kept = []
    for file in ctx.files.srcs:
        name = file.basename
        path = file.short_path
        if path in paths:
            paths[path] = True
        elif not (
            name in names or
            (prefixes and name.startswith(prefixes)) or
            (suffixes and name.endswith(suffixes)) or
            (parents and path.rpartition("/")[0].rpartition("/")[2] in parents) or
            (directories and path.startswith(directories))
        ) or (dropped and name.endswith(dropped)):
            continue
        kept.append(file)
    missing = [path for path, found in paths.items() if not found]
    if missing:
        fail("%s: srcs hold no file at %s, a path the check opens" % (ctx.label, ", ".join(missing)))
    if not kept:
        fail("%s: no file of srcs matches its names, prefixes, suffixes, directories or paths" % ctx.label)
    files = depset(kept)
    return [DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files))]

tree_files = rule(
    implementation = _tree_files_impl,
    attrs = {
        "directories": attr.string_list(doc = "Directories, as paths from the repository's root: every file below one is kept."),
        "drop_name_suffixes": attr.string_list(doc = "A file whose own name ends with one of these is left out, unless paths names it."),
        "name_prefixes": attr.string_list(doc = "A file whose own name starts with one of these is kept."),
        "name_suffixes": attr.string_list(doc = "A file whose own name ends with one of these is kept."),
        "names": attr.string_list(doc = "A file whose own name is one of these is kept."),
        "parent_names": attr.string_list(doc = "A file directly in a directory whose own name is one of these is kept."),
        "paths": attr.string_list(doc = "Paths from the repository's root, each kept, each required: a path srcs lack fails the analysis."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The tree: a :tree aggregate."),
    },
    doc = "The files of srcs that a check's walk keeps, by name, parent directory or directory, and the files it opens by path.",
)
