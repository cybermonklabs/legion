"""The web unit lane as one target per directory of test files, each holding its import closure.

web_unit_groups makes, for each directory that holds a test file of `tests`, an e2e_import_closure
(stack "none": the directory's test files and the lane's preloads, walked across the workspace
packages) and a bun_test that runs that directory's files over the closure (`overlay`). A test's
key then holds what its files import and read, not the whole package: an edit reruns the
directories whose files reach it. The tests that walk a tree or read files no table names one by
one (`wide`) run in one target of their own over every file the lane holds, so a directory that
holds one keeps a narrow target for its other files. Named single-file lanes (`isolated`) also
keep their own closure. Every file of `tests` is in exactly one target.
"""

load("//bazel/bun:defs.bzl", "bun_test")
load(":e2e/import-closure.bzl", "e2e_import_closure")

def web_test_directories(tests):
    """Each directory holding a file of tests, and its files, in order: [(directory, [file...])]."""
    files = {}
    for path in tests:
        files.setdefault(path.rpartition("/")[0], []).append(path)
    return [(directory, sorted(files[directory])) for directory in sorted(files.keys())]

def _tags(files, memory):
    # The script runs four workers (--parallel=4); a target of fewer files runs as many as it has.
    # One that runs all four reserves the memory the lane's four held (`memory`).
    workers = min(4, len(files))
    if workers < 2:
        return []
    return ["cpu:%d" % workers] + (["resources:memory:%d" % memory] if workers == 4 else [])

def web_unit_groups(tests, wide, isolated, srcs, roots, workspaces, reads, readers, outside, data, before, wide_overlay, memory, script, prefix = "web/src/"):
    """One closure and bun_test per directory or isolated file, and one bun_test for wide tests.

    Args:
      tests: the lane's test files, from this package.
      wide: the files of `tests` whose reads are the whole lane (web/test-reads.bzl's WEB_LANE).
      isolated: target suffix to test file, for files that run alone.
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
      before: the `before` every target runs.
      wide_overlay: the label of the directory the wide target's copy also holds at its paths from
        the root (bun_test's `overlay`): the API's generated texts, which its tests read.
      memory: the MB a target that runs all four of the script's workers reserves
        (resources:memory).
      script: the package.json script that runs the tests.
      prefix: the part of each directory left out of its targets' names.
    """
    unknown = [path for path in wide if path not in tests]
    if unknown:
        fail("wide names files that are no test of the lane: %s" % unknown)
    single = isolated.values()
    if len(single) != len({path: None for path in single}) or any([path not in tests or path in wide for path in single]):
        fail("isolated must name distinct test files outside the wide group: %s" % isolated)
    groups = [(slug, [path], ["cpu:1", "resources:memory:%d" % memory]) for slug, path in isolated.items()]
    narrow = [path for path in tests if path not in wide and path not in single]
    for directory, files in web_test_directories(narrow):
        slug = directory[len(prefix):].replace("/", "_") if directory.startswith(prefix) else directory.replace("/", "_")
        groups.append((slug or "root", files, _tags(files, memory)))
    for slug, files, tags in groups:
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
            tags = tags,
        )
    bun_test(
        name = "bun_test_web_wide",
        timeout = "long",
        srcs = sorted(wide),
        before = before,
        bun_args = sorted(wide),
        data = data + srcs,
        overlay = wide_overlay,
        script = script,
        tags = _tags(wide, memory),
    )
    native.test_suite(
        name = "bun_test",
        tests = [":bun_test_web_%s" % slug for slug, _, _ in groups] + [":bun_test_web_wide"],
    )
