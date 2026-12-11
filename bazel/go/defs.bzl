"""The Go rules Gazelle writes, through `# gazelle:map_kind` in //:BUILD.bazel.

Each is rules_go's rule of the same name, and each also declares its package's `all_files`, once:
a filegroup of every file of the package (`glob(["**"])`, which stops at a subpackage, so each file
of the repository is in exactly one package's `all_files`). A test that reads a whole tree holds
the tree's aggregate (`tree`, written by bazel/tree-aggregates.sh), which lists the `all_files` of
every package under it.

Each also declares its package's `context_files`, once: every file of the package but its Go test
files and its testdata (CONTEXT_EXCLUDED), which the root .dockerignore drops from the context of
an image build that copies packages/daemon or packages/envoy. An image target holds the
`context_tree` of such a directory (written by bazel/tree-aggregates.sh), which lists the
`context_files` of every package under it, so a change to a test file or to testdata alone reaches
no image target.

Each also declares its package's `go_files`, once: every non-test Go file of the package, whatever
its build constraint, by a glob, since a go_library's srcs leave out each file whose constraint
Gazelle reads as false. A step that reads every non-test Go file of a module holds the `go_tree` of
the module's directory (written by bazel/tree-aggregates.sh), which lists the `go_files` of every
package under it outside a Go module of its own below it. A package whose rules are written by hand
under such a directory calls all_files().

go_test also holds its package's `all_files` and //:bazel_pins (.bazelversion and .bazelrc) in its
data. rules_go puts no source of the package in a test's runfiles, and a test runs in its package's
directory of them, so a test that reads a file beside it (its own sources, a fixture, an extract)
finds it there only through data. Bazel reads neither pin as a label, so this is how a change to
either reaches every Go test.
It prepends `-test.paniconexit0=true` to caller args.

go_vet_darwin and go_vet_linux are the darwin and linux vets of one Go module, each a step_test
that its job's Bazel unit runs.
"""

load(
    "@rules_go//go:def.bzl",
    _go_binary = "go_binary",
    _go_library = "go_library",
    _go_test = "go_test",
)
load("//bazel/sh:defs.bzl", "step_test", "test_tags")

# Native go test passes -test.paniconexit0 to every test binary so os.Exit(0)
# during a test fails. rules_go's generated test main omits it; without this
# flag, Bazel would report such a test as passed.
_PANIC_ON_EXIT0 = "-test.paniconexit0=true"

# The files the root .dockerignore drops from an image build's context: testdata wherever it is
# (`**/testdata/**`), and the Go test files of packages/daemon and packages/envoy
# (`packages/daemon/**/*_test.go`, `packages/envoy/**/*_test.go`). An image target takes a
# package's context_files only where its context drops every file CONTEXT_EXCLUDED matches in that
# package, and .github/scripts/check-image-trigger-paths.sh holds the target's data to every file
# the context keeps, so a package whose kept file this leaves out fails that check.
CONTEXT_EXCLUDED = ["**/*_test.go", "**/testdata/**"]

def all_files():
    """The package's `all_files`, `context_files` and `go_files`, each unless an earlier rule of the
    package declared it."""
    if not native.existing_rule("all_files"):
        native.filegroup(
            name = "all_files",
            srcs = native.glob(["**"]),
            visibility = ["//visibility:public"],
        )
    if not native.existing_rule("context_files"):
        native.filegroup(
            name = "context_files",
            srcs = native.glob(["**"], exclude = CONTEXT_EXCLUDED),
            visibility = ["//visibility:public"],
        )
    if not native.existing_rule("go_files"):
        # Empty where the package holds only tests, or no Go at all.
        native.filegroup(
            name = "go_files",
            srcs = native.glob(["**/*.go"], exclude = ["**/*_test.go"], allow_empty = True),
            visibility = ["//visibility:public"],
        )

def go_library(**kwargs):
    all_files()
    _go_library(**kwargs)

def go_binary(**kwargs):
    all_files()
    _go_binary(**kwargs)

def go_test(name, data = [], tags = [], args = [], **kwargs):
    all_files()
    _go_test(
        name = name,
        args = [_PANIC_ON_EXIT0] + args,
        data = data + [":all_files", "//:bazel_pins"],
        tags = test_tags(tags),
        **kwargs
    )

def anchored(names):
    """The `-test.run` or `-test.skip` pattern that takes exactly the top-level tests names, as
    `^(A|B)$`; the `$` is written `$$`, since Bazel expands make variables in a test's args."""
    return "^(" + "|".join(names) + ")$$"

# The attributes a part takes from `of` unless the part gives its own: what its tests read and
# need from the runner (env, the variables it inherits, x_defs stamps) and how long and where they
# may run (size, timeout, tags). A part's tests are some of `of`'s, so each holds for them as it
# holds for `of`.
_PART_INHERITS = ["env", "env_inherit", "x_defs", "gc_goopts", "size", "timeout", "tags"]

def go_test_part(name, of, args, data = None, **kwargs):
    """A second go_test of the go_test `of` written before it in this package: the same sources,
    dependencies and embedded library, with `-test.paniconexit0` first, then its own selection args
    (a `-test.run` of the tests it takes).
    A test group of a package: `of` passes the complementary `-test.skip`, so a test added later
    lands in `of`. Gazelle writes `of`, and the part follows each change of it with no edit.

    The part reads what `of` reads: `of`'s data, unless `data` names the part's own (the package's
    all_files and //:bazel_pins are added to it); and `of`'s env, env_inherit, x_defs, gc_goopts,
    size, timeout and tags, unless the part gives its own."""
    base = native.existing_rule(of)
    if not base:
        fail("go_test_part %s: no go_test %s is written before it in this package" % (name, of))
    for attr in _PART_INHERITS:
        if attr not in kwargs and base.get(attr):
            kwargs[attr] = base[attr]
    kwargs["tags"] = test_tags(kwargs.get("tags", []))
    common = dict(
        name = name,
        srcs = base["srcs"],
        embed = base.get("embed", []),
        embedsrcs = base.get("embedsrcs", []),
        deps = base.get("deps", []),
        **kwargs
    )
    if data == None:
        # `of`'s data already holds the package's all_files and //:bazel_pins.
        _go_test(data = base["data"], args = [_PANIC_ON_EXIT0] + args, **common)
    else:
        go_test(data = data, args = args, **common)

def _go_vet(name, goos, goarch, race, data, tags):
    """The vet for goos of the Go module whose root is this package, the step_test of go_vet_darwin
    and go_vet_linux.

    The script sets goarch to `goarch`, a GOARCH or a command substitution that prints one, and
    runs one GOOS=<goos> GOARCH=<goarch> go vet for each tag set .github/scripts/go_build_tags.py
    reads off the module's own build constraints. With race, it then runs one go vet -race for each
    line `go_build_tags.py --race` prints, a set's flag and the packages that hold the files only a
    -race build compiles under it, each such file under the first set that compiles it. It runs in
    the checkout by the host go (step_test), so its data are what that go reads: the module's tree,
    go_build_tags.py, //:go_work (the root go.work and the module files it binds, which choose the
    toolchain and each module's version) and the trees of the other modules this one imports
    through go.work.
    """
    directory = native.package_name()
    scripts = "../" * (directory.count("/") + 1) + ".github/scripts"
    vet = "GOOS=" + goos + " GOARCH=\"$$goarch\" go vet"
    script = (
        "goarch=" + goarch + "; " +
        "flags=$$(python3 " + scripts + "/go_build_tags.py . " + goos + " \"$$goarch\"); " +
        "while IFS= read -r flag; do echo \"Vetting for " + goos + " with $$flag\"; " +
        vet + " \"$$flag\" ./...; done <<< \"$$flags\""
    )
    # checkout.sh expands each ${NAME} of an argument, a bare name between the braces; ${line[*]}
    # and ${line[@]} are no such form, so they reach bash as written. A linux -race build needs
    # cgo, and the step's environment need not turn it on (Bazel passes the test no CGO_ENABLED,
    # and a runner's image may set it to 0), so the -race vet sets CGO_ENABLED=1 itself.
    if race:
        script += (
            "; races=$$(python3 " + scripts + "/go_build_tags.py --race . " + goos +
            " \"$$goarch\"); " +
            "if [ -n \"$$races\" ]; then while read -ra line; do " +
            "echo \"Vetting for " + goos + " under -race with $${line[*]}\"; " +
            "CGO_ENABLED=1 " + vet + " -race \"$${line[@]}\"; done <<< \"$$races\"; fi"
        )
    step_test(
        name = name,
        timeout = "long",
        command = [
            "bash",
            "-eo",
            "pipefail",
            "-c",
            script,
        ],
        data = [
            ":tree",
            "//.github/scripts:go_build_tags.py",
            "//:go_work",
        ] + data,
        directory = directory,
        tags = tags + [
            "no-sandbox",
            "requires-network",
        ],
    )

def go_vet_darwin(name, data = [], tags = []):
    """The darwin vet of the Go module whose root is this package: GOOS=darwin GOARCH=arm64, one
    go vet for each tag set (_go_vet).

    Args:
      name: the target's name.
      data: the trees of the other modules the module imports.
      tags: tags beside no-sandbox and requires-network (exclusive, where a unit runs it alone).
    """
    _go_vet(name, "darwin", "arm64", False, data, tags)

def go_vet_linux(name, data = [], tags = []):
    """The linux vet of the Go module whose root is this package: the vet a native `go test` runs
    before a package's tests, which Bazel's go_test does not run, since the repository sets up no
    nogo (which would run in every Go compile of every job). It is the full go vet, whose analyzers
    include every one go test runs by default.

    GOOS=linux and the GOARCH of the runner's own go (`go env GOARCH`), so the vet reuses the
    objects of a build cache filled on the runner's architecture, the GOCACHE its step names: one
    go vet for each tag set, then the go vet -race of the packages of the files only a -race build
    compiles, such as a `//go:build race` file, which a `go test -race` vets and no tag set
    compiles (_go_vet).

    Args:
      name: the target's name.
      data: the trees of the other modules the module imports.
      tags: tags beside no-sandbox and requires-network (exclusive, where a unit runs it alone).
    """
    _go_vet(name, "linux", "$$(go env GOARCH)", True, data, tags)
