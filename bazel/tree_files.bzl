"""tree_files: the files of srcs that one check reads, selected at analysis time.

Use `<kind>_tree` aggregates (bazel/go/defs.bzl) for files the check finds by name or
directory, and exact file labels for files it opens by path. The aggregates bring in new
matching files without making an unrelated edit select the check.

A file is kept where any of these holds:
  names        its own name is one of them (`action.yml`);
  name_prefixes, name_suffixes
               its own name starts or ends with one of them (`Dockerfile.`, `.go`);
  parent_names the own name of the directory that holds it is one of them (`bin`: a file
               directly in any directory named bin);
  directories  its path is below one of them, a path from the repository's root (`.github`);
  dir_names    one of its enclosing directories below the root has this name (`.changes`);
  paths        its path is one of them. Each must name a file of srcs, or the analysis fails, so a
               check never loses a file it opens by path in silence.
`exclude_name_suffixes` drops files whose own names end in those suffixes after inclusion.
It is an error to exclude a required path.
An output that keeps no file fails the analysis too: a check run over nothing proves nothing.
"""

def _tree_files_impl(ctx):
    names = {name: True for name in ctx.attr.names}
    prefixes = tuple(ctx.attr.name_prefixes)
    suffixes = tuple(ctx.attr.name_suffixes)
    parents = {parent: True for parent in ctx.attr.parent_names}
    directories = tuple([directory.rstrip("/") + "/" for directory in ctx.attr.directories])
    dir_names = {name: True for name in ctx.attr.dir_names}
    excluded = tuple(ctx.attr.exclude_name_suffixes)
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
            (directories and path.startswith(directories)) or
            (dir_names and any([part in dir_names for part in path.split("/")[:-1]]))
        ):
            continue
        if excluded and name.endswith(excluded):
            if path in paths:
                fail("%s: exclude_name_suffixes drops %s, a path the check opens" % (ctx.label, path))
            continue
        kept.append(file)
    missing = [path for path, found in paths.items() if not found]
    if missing:
        fail("%s: srcs hold no file at %s, a path the check opens" % (ctx.label, ", ".join(missing)))
    if not kept:
        fail("%s: no file of srcs remains after selection and exclusion" % ctx.label)
    files = depset(kept)
    return [DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files))]

tree_files = rule(
    implementation = _tree_files_impl,
    attrs = {
        "dir_names": attr.string_list(doc = "Keep files beneath a directory with this name at any depth."),
        "directories": attr.string_list(doc = "Directories, as paths from the repository's root: every file below one is kept."),
        "exclude_name_suffixes": attr.string_list(doc = "Drop included files whose own names end in one of these suffixes."),
        "name_prefixes": attr.string_list(doc = "A file whose own name starts with one of these is kept."),
        "name_suffixes": attr.string_list(doc = "A file whose own name ends with one of these is kept."),
        "names": attr.string_list(doc = "A file whose own name is one of these is kept."),
        "parent_names": attr.string_list(doc = "A file directly in a directory whose own name is one of these is kept."),
        "paths": attr.string_list(doc = "Paths from the repository's root, each kept, each required: a path srcs lack fails the analysis."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "File aggregates and exact file labels the check reads."),
    },
    doc = "The files of srcs that a check's walk keeps, by name, parent directory or directory, and the files it opens by path.",
)
