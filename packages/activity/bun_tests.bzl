"""The bun_test targets of this package, made from one list of runs that is checked first.

Bun 1.4.4 runs a file whose name ends, in any case, in one of BUN_TEST_FORMS and a JavaScript-like
extension, outside hidden folders and node_modules. A run's `bun run test` runs every such file in
its runfiles unless the run names its files, each from ./ (Bun reads a name without ./ as part of a
path). activity_bun_tests() checks the values Bazel gives the runs, so each such file runs in exactly
one of its targets. shared/test-names.test.ts checks the forms and extensions against the ones
web/test/dom-load.test.ts reads; each list of this file by its value; the rule and the checks line
for line, each line with its indentation; that BUILD.bazel makes its bun_test targets only here; and
that each other step of BUILD.bazel and preview.bzl runs a reviewed command with a reviewed
environment.
"""

load("//bazel/bun:defs.bzl", "bun_test")

BUN_TEST_FORMS = [
    ".test",
    "_test",
    ".spec",
    "_spec",
]

BUN_TEST_EXTENSIONS = [
    "js",
    "jsx",
    "mjs",
    "cjs",
    "ts",
    "tsx",
    "mts",
    "cts",
]

# The build outputs, installs and local indexes, which hold no file of the package's source. Bun
# runs a file with a test name in preview, dist and web/dist, so those are left out of the rule; Bun
# skips node_modules and the hidden folders itself. Each is left out of the files a run's data may
# name too. Git leaves out all but .codegraph (.gitignore); .codegraph is a code index that a tool
# writes on a person's machine.
OUTPUTS = [
    "**/node_modules/**",
    "preview/**",
    ".preview-bundle/**",
    "dist/**",
    "web/dist/**",
    ".codegraph/**",
]

# The labels of other packages that a run's data may hold. Each holds only files of its own package,
# which lie outside this package's folder, where Bun runs. //:tree holds every package's files, so it
# is not one of them. shared/test-names.test.ts pins this list, so a new label fails there until a
# person has read it.
REVIEWED_LABELS = [
    "//packages/design:srcs",
    "//packages/dispatch:web_look",
    "//packages/test-fixtures:srcs",
]

# The keys a run may give. Each other attribute of bun_test (directory, checkout, check, overlay,
# env, tags, ...) can change the files Bun runs, or whether a job runs the target, so it stops the
# load. shared/test-names.test.ts pins this list.
_RUN_KEYS = [
    "name",
    "srcs",
    "data",
    "bun_args",
    "script",
    "tools",
]

# The bun_args a run that names no file may give. --isolate runs each file in a process of its own
# and leaves the files Bun runs as they are. shared/test-names.test.ts pins this list, so an option
# such as --shard or --path-ignore-patterns, which leaves files out, fails there.
_OPTIONS = ["--isolate"]

def bun_test_files():
    """The files of the package that `bun test` runs, by Bun's rule.

    Returns:
      Their paths in the package.
    """
    return [
        path
        for path in native.glob(
            ["**/*"],
            exclude = OUTPUTS,
        )
        if path.lower().endswith(tuple([
            form + "." + extension
            for form in BUN_TEST_FORMS
            for extension in BUN_TEST_EXTENSIONS
        ])) and not any([folder.startswith(".") for folder in path.split("/")[:-1]])
    ]

def _data_faults(name, data, files, tests, named):
    """The faults of one run's data.

    An item that is no file of the package and no reviewed label is one, and so is an item that
    names a rule of the package (its name is that of a file, and Bazel reads it as the rule), and,
    in a run that names no file, a file that bun test runs.
    """
    reviewed = [str(Label(label)) for label in REVIEWED_LABELS]
    faults = []
    for item in data:
        if type(item) == "string" and not item.startswith("@") and not item.startswith("//") and ":" not in item:
            path = item
        else:
            label = native.package_relative_label(item)
            if str(label) in reviewed:
                continue
            path = label.name if label.repo_name == "" and label.package == native.package_name() else None
        if path != None and native.existing_rule(path) != None:
            faults.append("%s has %s in its data, which names a rule of this package" % (name, item))
        elif path not in files:
            faults.append("%s has %s in its data, which is no file of this package and no reviewed label" % (name, item))
        elif path in tests and not named:
            faults.append("%s has %s in its data, which bun test runs there" % (name, path))
    return faults

# It makes one target for each run, and each run gives its own name.
# buildifier: disable=unnamed-macro
def activity_bun_tests(runs):
    """One small bun_test target for each run, when the runs give each file bun test runs one target.

    It stops the load with every fault it finds: a run named like a file of the package; a file that
    bun test runs in the srcs of no run, or of two; a srcs item that bun test does not run, or that
    names a rule; a run that names its files with bun_args that are not exactly its srcs, each from
    ./; a run that names none with bun_args other than _OPTIONS, or with such a file in its data; a
    data item that is no file of the package and no reviewed label, or that names a rule; a script
    other than None; any other key; and a folder that is a package of its own, where the glob does
    not reach. BUILD.bazel calls it last, so each rule made outside it exists at these checks. Its
    own targets are made after them; since no run is named like a file of the package, a srcs or data
    item that is a file names no run.

    Args:
      runs: dicts of bun_test's name, srcs, data, bun_args, script and tools.
    """
    tests = bun_test_files()
    files = {path: True for path in native.glob(["**/*"], exclude = OUTPUTS)}
    owners = {path: [] for path in tests}
    faults = []
    for run in runs:
        name = run["name"]
        if name in files:
            faults.append("%s is the name of a file of this package, so that file's label would name the run" % name)
        bun_args = run.get("bun_args", [])
        named = [arg for arg in bun_args if not arg.startswith("-")]
        faults += ["%s gives %s, which can change the files Bun runs" % (name, key) for key in run if key not in _RUN_KEYS]
        if run.get("script") != None:
            faults.append("%s gives the script %s; a run takes the package's test script or None" % (name, run["script"]))
        for path in run["srcs"]:
            if native.existing_rule(path) != None:
                faults.append("%s has %s in srcs, which names a rule of this package" % (name, path))
            elif path in owners:
                owners[path].append(name)
            else:
                faults.append("%s has %s in srcs, which bun test does not run" % (name, path))
        if named and bun_args != ["./" + path for path in run["srcs"]]:
            faults.append("%s gives bun_args %s, which are not its srcs, each from ./" % (name, bun_args))
        if not named and [arg for arg in bun_args if arg not in _OPTIONS]:
            faults.append("%s gives bun_args %s; a run that names no file takes only %s" % (name, bun_args, _OPTIONS))
        faults += _data_faults(name, run.get("data", []), files, owners, named)
    faults += [
        "%s runs in %s" % (path, " and ".join(names) if names else "no target")
        for path, names in owners.items()
        if len(names) != 1
    ]
    faults += [
        "%s is a package of its own, so the files bun test runs there are in no run" % folder
        for folder in native.subpackages(include = ["**"], exclude = OUTPUTS, allow_empty = True)
    ]
    if faults:
        fail("Each file that bun test runs needs exactly one bun_test target. The runs give:\n" + "\n".join(faults))
    for run in runs:
        bun_test(size = "small", **run)
