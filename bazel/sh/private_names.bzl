"""private_name_tests, the private-name scan of the tree in parts."""

load("@legion_workspace_packages//:packages.bzl", "PACKAGES")
load("//bazel/sh:defs.bzl", "harness_test")

TREE_REST = "rest"
TREE_PARTS = {
    "dispatch_server": ["packages/envoy/internal/dispatch"],
    "envoy": ["packages/envoy"],
    "daemon": ["packages/daemon"],
    "dispatch_web": ["packages/contracts", "packages/dispatch"],
}

def _part_of(package):
    for part, directories in TREE_PARTS.items():
        for directory in directories:
            if package == directory or package.startswith(directory + "/"):
                return part
    return TREE_REST

def private_name_tests(name, **kwargs):
    """The harness_test `<name>_<part>` of each part of the tree, so a change scans its own part alone.

    Each package of the workspace is in the first part of TREE_PARTS that names a directory at or above
    it, and in `rest` where none does. So the parts hold each file of //:tree once, those of a
    package added later too. No test_suite names them all: ci's selection would list it when one
    part changes, and running it runs every part.

    Args:
      name: what the name of each test starts with.
      **kwargs: harness_test's own, but data and tags.
    """
    sources = {part: [] for part in list(TREE_PARTS) + [TREE_REST]}
    for package, _ in PACKAGES:
        sources[_part_of(package)].append("//%s:all_files" % package)
    for part, labels in sources.items():
        if not labels:
            fail("%s: no package of the workspace is in the part %s" % (name, part))
        harness_test(
            name = "%s_%s" % (name, part),
            data = labels,
            # The parts read one disk: at the same time, each takes as long as a scan of the whole
            # tree. cpu:4 is every CPU of ci's runner, so they run one after another there.
            tags = ["cpu:4"],
            **kwargs
        )
