"""tree_files: the files of srcs that one check reads, selected at analysis time.

Use `<kind>_tree` aggregates (bazel/go/defs.bzl) for files the check finds by name or
directory, and exact file labels for files it opens by path. The aggregates bring in new
matching files without making an unrelated edit select the check.

A file is kept where any of these holds:
  names        its own name is one of them (`action.yml`);
  name_prefixes, name_suffixes
               its own name starts or ends with one of them (`Dockerfile.`, `.go`);
  directories  its path is below one of them, a path from the repository's root (`.github`);
  paths        its path is one of them. Each must name a file of srcs, or the analysis fails, so a
               check never loses a file it opens by path in silence.
An output that keeps no file fails the analysis too: a check run over nothing proves nothing.
"""

def _tree_files_impl(ctx):
    names = {name: True for name in ctx.attr.names}
    prefixes = tuple(ctx.attr.name_prefixes)
    suffixes = tuple(ctx.attr.name_suffixes)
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
            (directories and path.startswith(directories))
        ):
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
        "name_prefixes": attr.string_list(doc = "A file whose own name starts with one of these is kept."),
        "name_suffixes": attr.string_list(doc = "A file whose own name ends with one of these is kept."),
        "names": attr.string_list(doc = "A file whose own name is one of these is kept."),
        "paths": attr.string_list(doc = "Paths from the repository's root, each kept, each required: a path srcs lack fails the analysis."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "File aggregates and exact file labels the check reads."),
    },
    doc = "The files of srcs that a check's walk keeps, by name or directory, and the files it opens by path.",
)
