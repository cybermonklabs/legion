"""go vet as rules_go's nogo, and the vets of the platforms and tags a module's tests never build.

MODULE.bazel's go_sdk.nogo makes //bazel/go:vet, the analyzers of the SDK's cmd/vet (VET_ANALYZERS)
and packages/envoy's code rules (//packages/envoy/internal/lint:analyzers.bzl), run beside each
compile of a package of VET_MODULES, as a validation action of the target that compiles it: a
finding fails that target's build, and Bazel keeps each package's result until its sources, the
files its build constraints leave out among them, or the facts and export data of its imports
change, so a change re-vets the packages it changes and those whose imports' export data changed,
nothing else. Every other Go package is analyzed only for the facts those packages import, as go
vet does a package's dependencies. A code rule reports only in packages/envoy's own files
(nogo_config).

A test leg builds a package only for the platform and tags its tests run under, so go_vet builds a
module's packages for the rest: under each of its variants, a platform and a build-tag set, its
go_vet_test holds the module's go_library targets (`libraries`) and vet twins of its Go tests
(`data`), and the build of that test is their vet. Its run does nothing. The packages of its
`scope` are those bazel/tree-aggregates.sh writes into both lists: with `twins = "every"`, the
twin of each test; with `twins = "race_or_tagged"`, for a vet of the legs' own platform with no
tag, the twin of each test whose own build is a race or tagged one, which leaves out the files
only a plain build compiles (a `//go:build !race` file).

A vet twin (`<test>_vet`, vet_twin) is a go_test of its test's sources, dependencies and embedded
library, with none of the test's own build settings (race, gotags), data or run attributes, tagged
ci-inner and manual: no leg selects it, no wildcard builds it, and go_vet_test holds it in its data
as a wrapper holds its inner (bazel/test-inventory.sh). A race test cannot be built for a platform
without cgo, and a test's data would be built for the variant's platform too; the twin has neither.
Its one datum is the Bazel pin, which graph_inputs.py's pin-inputs asks of every test target.
go_vet_test puts no twin in its runfiles, so a twin's test binary is never linked.

A darwin_arm64 variant's tag sets, and a host variant's where the vet says they are derived, are
those .github/scripts/go_build_tags.py derives from the module's own build constraints, so that
between them they compile every file that platform builds under some tag; `<name>_tag_sets`
fails, naming the sets to write, once the module's files change them.
"""

load("@rules_go//go:def.bzl", "go_context", "go_rule", "new_go_info")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel/tools:defs.bzl", "with_tools_test")

# The analyzers of `go vet`: the SDK's cmd/vet runs golang.org/x/tools/go/analysis/suite/vet's Suite,
# vendored in the SDK (src/cmd/vendor/golang.org/x/tools/go/analysis/suite/vet/vet.go), which
# //bazel/go:vet_suite_test holds this list to. nogo runs each from the version of
# golang.org/x/tools the modules require.
VET_ANALYZERS = [
    "appends",
    "asmdecl",
    "assign",
    "atomic",
    "bools",
    "buildtag",
    "cgocall",
    "composite",
    "copylock",
    "defers",
    "directive",
    "errorsas",
    "framepointer",
    "hostport",
    "httpresponse",
    "ifaceassert",
    "loopclosure",
    "lostcancel",
    "nilfunc",
    "printf",
    "shift",
    "sigchanyzer",
    "slog",
    "stdmethods",
    "stdversion",
    "stringintconv",
    "structtag",
    "testinggoroutine",
    "tests",
    "timeformat",
    "unmarshal",
    "unreachable",
    "unsafeptr",
    "unusedresult",
    "waitgroup",
]

# The Go modules whose packages nogo reports on (MODULE.bazel's go_sdk.nogo includes) and whose
# tests get vet twins: the modules go vet ran over before nogo, packages/envoy/infra among
# packages/envoy's subpackages.
VET_MODULES = ["packages/daemon", "packages/envoy"]

def vets_package(package):
    return any([package == module or package.startswith(module + "/") for module in VET_MODULES])

# What a twin keeps of its test: what decides which files compile and against what.
_TWIN_ATTRS = ["srcs", "deps", "embed", "embedsrcs", "importpath", "x_defs", "gc_goopts", "cgo", "cdeps", "copts", "clinkopts"]

def vet_twin(go_test, name, attrs):
    """Declares `<name>_vet`, the vet twin of the go_test `name` of attrs, in a vet module."""
    if not vets_package(native.package_name()):
        return
    go_test(
        name = name + "_vet",
        data = ["//:bazel_pins"],
        tags = [
            "ci-inner",
            "manual",
        ],
        visibility = ["//packages:__subpackages__"],
        **{attr: attrs[attr] for attr in _TWIN_ATTRS if attr in attrs}
    )

_PLATFORMS = "//command_line_option:platforms"
_TAGS = "@rules_go//go/config:tags"
_RACE = "@rules_go//go/config:race"

# The platforms a variant may name beside "host", the leg's own: rules_go's, which have no cgo, as
# GOOS=darwin go vet on Linux compiles none.
_PLATFORM_LABELS = {
    "darwin_arm64": Label("@rules_go//go/toolchain:darwin_arm64"),
}

# No variant is a race build, whatever the command's --config: a platform without cgo cannot build
# one, and a race build leaves out the //go:build !race files a race test's twin is there to vet.
def _variants_impl(settings, attr):
    configurations = {}
    for platform, tag_sets in attr.variants.items():
        for tags in tag_sets:
            configurations[platform + ":" + tags] = {
                _PLATFORMS: settings[_PLATFORMS] if platform == "host" else [_PLATFORM_LABELS[platform]],
                _RACE: False,
                _TAGS: sorted(tags.split(",")) if tags else [],
            }
    return configurations

_variants = transition(
    implementation = _variants_impl,
    inputs = [_PLATFORMS],
    outputs = [_PLATFORMS, _RACE, _TAGS],
)

def _go_vet_test_impl(ctx):
    vetted = [
        target
        for target in ctx.attr.libraries + ctx.attr.data
        if OutputGroupInfo in target and getattr(target[OutputGroupInfo], "_validation", None)
    ]
    if not vetted:
        fail("%s vets no package: none of its libraries or twins has a nogo validation" % ctx.label)
    executable = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(executable, "#!/bin/sh\nexit 0\n", is_executable = True)
    return [DefaultInfo(executable = executable)]

go_vet_test = rule(
    implementation = _go_vet_test_impl,
    attrs = {
        "variants": attr.string_list_dict(
            mandatory = True,
            doc = "Each platform (host, or a key of _PLATFORM_LABELS) and the build-tag sets, each comma-joined, to vet it under.",
        ),
        "libraries": attr.label_list(
            cfg = _variants,
            doc = "The go_library targets vetted under each variant.",
        ),
        "data": attr.label_list(
            cfg = _variants,
            doc = "The vet twins vetted under each variant (vet_twin).",
        ),
    },
    test = True,
    doc = "The nogo vet of a module's packages under each variant: its build is the vet, its run does nothing.",
)

_TWINS = ["every", "race_or_tagged"]

def go_vet(name, scope, variants, libraries, data = [], twins = "every", derived_host = False):
    """The vet `name` of this module's packages in scope (go_vet_test), and, for a darwin_arm64
    variant or a host variant whose sets are derived, `<name>_tag_sets`:
    .github/scripts/go_build_tags.py over the module's declared files (:tree, in a tree of real
    files), which fails unless it prints that variant's sets.

    Args:
      name: the vet's name.
      scope: the packages it vets, as patterns from this directory, read by bazel/tree-aggregates.sh:
        "..." for every package outside a Go module of its own below it, a directory for its
        package, "<directory>/..." for each package under it.
      variants: go_vet_test's.
      libraries: the go_library targets of the packages of scope; bazel/tree-aggregates.sh writes it.
      data: the vet twins of their tests that `twins` names; bazel/tree-aggregates.sh writes it.
      twins: "every", or "race_or_tagged" (the module docstring says which).
      derived_host: whether the host variant's sets are those go_build_tags.py derives for linux on
        the leg's architecture, which `<name>_tag_sets` then checks; a vet takes one variant whose
        sets are derived.
    """
    if twins not in _TWINS:
        fail("//%s:%s: twins is %s, not one of %s" % (native.package_name(), name, twins, ", ".join(_TWINS)))
    for platform in variants:
        if platform != "host" and platform not in _PLATFORM_LABELS:
            fail("//%s:%s: variant platform %s is neither host nor one of %s" % (native.package_name(), name, platform, ", ".join(_PLATFORM_LABELS)))
    go_vet_test(name = name, variants = variants, libraries = libraries, data = data + ["//:bazel_pins"])
    derived = []
    if variants.get("darwin_arm64"):
        derived.append(("darwin", "arm64", variants["darwin_arm64"]))
    if derived_host:
        # vet-tag-sets.sh reads "host" as the architecture of the go it runs, the leg's own.
        derived.append(("linux", "host", variants["host"]))
    if not derived:
        return
    if len(derived) > 1:
        fail("//%s:%s: a vet takes one variant whose sets are derived, darwin_arm64 or the host" % (native.package_name(), name))
    goos, goarch, sets = derived[0]
    package = native.package_name()
    sh_binary(
        name = name + "_tag_sets_command",
        srcs = ["//bazel/sh:checkout.sh"],
        data = [
            ":tree",
            "//.github/scripts:go_build_tags.py",
            "//:bazel_pins",
            "//bazel/go:vet-tag-sets.sh",
        ],
    )
    with_tools_test(
        name = name + "_tag_sets",
        args = ["--in", package, "bazel/go/vet-tag-sets.sh", "//%s:%s" % (package, name), goos, goarch] + sets,
        test = ":%s_tag_sets_command" % name,
        tools = [
            "go",
            "source_tree",
        ],
    )

def _go_vet_suite_test_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    suite = [f for f in sdk.srcs.to_list() if f.path.endswith("/src/cmd/vendor/golang.org/x/tools/go/analysis/suite/vet/vet.go")]
    if len(suite) != 1:
        fail("%s: the Go SDK holds %d copies of cmd/vet's suite, not one" % (ctx.label, len(suite)))
    expected = ctx.actions.declare_file(ctx.label.name + ".analyzers")
    ctx.actions.write(expected, "".join([name + "\n" for name in sorted(VET_ANALYZERS)]))
    executable = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.expand_template(
        template = ctx.file._check,
        output = executable,
        substitutions = {
            "@@EXPECTED@@": expected.short_path,
            "@@SUITE@@": suite[0].short_path,
        },
        is_executable = True,
    )
    return [DefaultInfo(executable = executable, runfiles = ctx.runfiles(files = [expected, suite[0]] + ctx.files.data))]

go_vet_suite_test = rule(
    implementation = _go_vet_suite_test_impl,
    attrs = {
        "data": attr.label_list(allow_files = True),
        "_check": attr.label(default = ":vet-suite-check.sh", allow_single_file = True),
    },
    test = True,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "Fails when VET_ANALYZERS is not the suite the Go SDK's cmd/vet runs.",
)

# Where the code rules of packages/envoy (//packages/envoy/internal/lint:analyzers.bzl) report: in
# that module's own files, so a rule judges no other module. They run beside each compile nogo
# vets, as go vet's analyzers do, and on the packages of other modules a rule finds nothing it
# reads; packages/envoy/infra, a Go module of its own whose import paths start with
# packages/envoy's, is the one other module whose packages they read as their own.
_ENVOY_FILES = {"^packages/envoy/": "packages/envoy, the module whose code rules these are"}
_ENVOY_OTHER_MODULES = {"^packages/envoy/infra/": "packages/envoy/infra, a Go module of its own"}

def _nogo_config_impl(ctx):
    config = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(config, json.encode_indent({
        name: {
            "exclude_files": _ENVOY_OTHER_MODULES,
            "only_files": _ENVOY_FILES,
        }
        for name in ctx.attr.envoy
    }))
    return [DefaultInfo(files = depset([config]))]

nogo_config = rule(
    implementation = _nogo_config_impl,
    attrs = {
        "envoy": attr.string_list(mandatory = True, doc = "The names of packages/envoy's code-rule analyzers."),
    },
    doc = "The config of //bazel/go:vet: each code rule of packages/envoy reports in that module's files alone.",
)

def _nogo_findings_impl(ctx):
    go = go_context(ctx, importpath = ctx.attr.importpath)
    findings = go.archive(go, new_go_info(go, ctx.attr)).data._nogo_diagnostics
    if not findings:
        fail("%s: no nogo ran on the package" % ctx.label)
    return [DefaultInfo(files = depset([findings]))]

# The nogo findings of a package compiled from srcs, as a directory: nogo.log holds them where there
# are any. It is the directory a go_library's nogo validation reads, without the validation, so a
# finding fails no build and a test can read it.
nogo_findings = go_rule(
    _nogo_findings_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = [".go"], doc = "The package's Go files, whatever their build constraints."),
        "importpath": attr.string(mandatory = True),
        "_go_context_data": attr.label(default = "@rules_go//:go_context_data"),
        "_nogo": attr.label(default = "//bazel/go:vet", cfg = "exec"),
    },
    doc = "What //bazel/go:vet reports on a package, for a test of nogo itself.",
)
