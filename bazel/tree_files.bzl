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
  directory_names
               a directory of its path has one of these names (`.changes`, at any depth);
  path_prefixes
               its path starts with one of them and the remainder contains no directory
               separator (`packages/daemon/internal/api/contract_`), excluding names ending in
               path_prefix_exclude_suffix (if set);
  paths        its path is one of them. Each must name a file of srcs, or the analysis fails, so a
               check never loses a file it opens by path in silence.
  optional_paths
               its path is one of them, but the checker decides what absence means;
An output that keeps no file fails the analysis too: a check run over nothing proves nothing.

The output group `paths` is one file, <name>.paths, the kept files' paths, one a line, sorted: a
check that must know which files it was handed (to hold them to another list) reads it. Bazel
writes it from the paths alone, so it changes only when a kept file is added or goes.
"""

def _tree_files_impl(ctx):
    names = {name: True for name in ctx.attr.names}
    prefixes = tuple(ctx.attr.name_prefixes)
    suffixes = tuple(ctx.attr.name_suffixes)
    parents = {parent: True for parent in ctx.attr.parent_names}
    directories = tuple([directory.rstrip("/") + "/" for directory in ctx.attr.directories])
    directory_names = ["/" + name + "/" for name in ctx.attr.directory_names]
    path_prefixes = tuple(ctx.attr.path_prefixes)
    path_prefix_exclude_suffix = ctx.attr.path_prefix_exclude_suffix
    optional_paths = {path: True for path in ctx.attr.optional_paths}
    paths = {path: False for path in ctx.attr.paths}
    kept = []
    for file in ctx.files.srcs:
        name = file.basename
        path = file.short_path
        if path in paths:
            paths[path] = True
        elif not (
            name in names or
            path in optional_paths or
            (prefixes and name.startswith(prefixes)) or
            (suffixes and name.endswith(suffixes)) or
            (parents and path.rpartition("/")[0].rpartition("/")[2] in parents) or
            (directories and path.startswith(directories)) or
            (path_prefixes and
             (not path_prefix_exclude_suffix or not name.endswith(path_prefix_exclude_suffix)) and
             any([path.startswith(prefix) and "/" not in path[len(prefix):] for prefix in path_prefixes])) or
            (directory_names and [True for directory in directory_names if directory in "/" + path])
        ):
            continue
        kept.append(file)
    missing = [path for path, found in paths.items() if not found]
    if missing:
        fail("%s: srcs hold no file at %s, a path the check opens" % (ctx.label, ", ".join(missing)))
    if not kept:
        fail("%s: no file of srcs matches its names, prefixes, suffixes, directories or paths" % ctx.label)
    listing = ctx.actions.declare_file(ctx.label.name + ".paths")
    ctx.actions.write(listing, "".join(sorted([file.short_path + "\n" for file in kept])))
    files = depset(kept)
    return [
        DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files)),
        OutputGroupInfo(paths = depset([listing])),
    ]

tree_files = rule(
    implementation = _tree_files_impl,
    attrs = {
        "directories": attr.string_list(doc = "Directories, as paths from the repository's root: every file below one is kept."),
        "directory_names": attr.string_list(doc = "Directory names: every file below a directory of one of these names, at any depth, is kept."),
        "name_prefixes": attr.string_list(doc = "A file whose own name starts with one of these is kept."),
        "name_suffixes": attr.string_list(doc = "A file whose own name ends with one of these is kept."),
        "names": attr.string_list(doc = "A file whose own name is one of these is kept."),
        "optional_paths": attr.string_list(doc = "Exact paths from the repository root, kept if present."),
        "parent_names": attr.string_list(doc = "A file directly in a directory whose own name is one of these is kept."),
        "path_prefix_exclude_suffix": attr.string(doc = "Literal filename suffix to omit when selecting by path_prefixes."),
        "path_prefixes": attr.string_list(doc = "Paths from the repository root: keep files directly in the named directory whose path starts with one of these."),
        "paths": attr.string_list(doc = "Paths from the repository's root, each kept, each required: a path srcs lack fails the analysis."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The tree: a :tree aggregate."),
    },
    doc = "The files of srcs that a check's walk keeps, by name, parent directory or directory, and the files it opens by path.",
)
