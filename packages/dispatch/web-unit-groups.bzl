"""The web unit lane as one target per directory of test files, each holding its import closure.

web_unit_groups makes, for each directory that holds a test file of `tests`, an e2e_import_closure
(stack "none": the directory's test files and the lane's preloads, walked across the workspace
packages) and a bun_test that runs that directory's files over the closure (`overlay`). A test's
key then holds what its files import and read, not the whole package: an edit reruns the
directories whose files reach it. The tests that walk a tree or read files no table names one by
one (`wide`) run in one target of their own over every file the lane holds, so a directory that
holds one keeps a narrow target for its other files. Every file of `tests` is in exactly one
target.
"""

load("//bazel/bun:defs.bzl", "bun_test")
load(":e2e/import-closure.bzl", "e2e_import_closure")

def web_test_directories(tests):
    """Each directory holding a file of tests, and its files, in order: [(directory, [file...])]."""
    files = {}
    for path in tests:
        files.setdefault(path.rpartition("/")[0], []).append(path)
    return [(directory, sorted(files[directory])) for directory in sorted(files.keys())]

def _cpu(files):
    # The script runs eight workers; a target of fewer files runs as many as it has.
    return ["cpu:%d" % min(8, len(files))] if len(files) > 1 else []

def web_unit_groups(tests, wide, srcs, roots, workspaces, reads, readers, outside, data, before, wide_before, script, prefix = "web/src/"):
    """One closure and one bun_test per directory of tests, and one bun_test for the wide tests.

    Args:
      tests: the lane's test files, from this package.
      wide: the files of `tests` whose reads are the whole lane (web/test-reads.bzl's WEB_LANE).
      srcs: every file the lane holds: what an import of a test may name (the closure action reads
        these alone), and the wide target's data.
      roots: the lane's preloads (e2e_import_closure's roots).
      workspaces: each workspace package the walk follows, by name: its directory from the root.
      reads: each file or target a module reads by path (web/test-reads.bzl), and the modules that
        read it, from this package, separated by spaces.
      readers: every module of web/test-reads.bzl, with or without files: the walk refuses a
        closure module that calls a file or process API and is not one of them.
      outside: the modules of web/test-reads.bzl's WEB_OUTSIDE, whose file calls are given only
        paths outside the tree, which the walk lets go unresolved there.
      data: the files every target holds beside its closure: the package's own configuration.
      before: the `before` every directory target runs.
      wide_before: the `before` the wide target runs.
      script: the package.json script that runs the tests.
      prefix: the part of each directory left out of its targets' names.
    """
    unknown = [path for path in wide if path not in tests]
    if unknown:
        fail("wide names files that are no test of the lane: %s" % unknown)
    narrow = [path for path in tests if path not in wide]
    for directory, files in web_test_directories(narrow):
        slug = directory[len(prefix):].replace("/", "_") if directory.startswith(prefix) else directory.replace("/", "_")
        slug = slug or "root"
        closure = "web_%s_closure" % slug
        e2e_import_closure(
            name = closure,
            testonly = True,
            srcs = srcs,
            specs = files,
            stack = "none",
            roots = roots,
            workspaces = workspaces,
            readers = readers,
            outside = outside,
            reads = reads,
        )
        bun_test(
            name = "bun_test_web_%s" % slug,
            timeout = "long",
            srcs = files,
            before = before,
            bun_args = files,
            data = data,
            overlay = ":" + closure,
            script = script,
            tags = _cpu(files),
        )
    bun_test(
        name = "bun_test_web_wide",
        timeout = "long",
        srcs = sorted(wide),
        before = wide_before,
        bun_args = sorted(wide),
        data = data + srcs,
        script = script,
        tags = _cpu(wide),
    )
