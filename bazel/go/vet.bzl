"""go vet as rules_go's nogo, and the vets of the platforms and tags a module's tests never build.

MODULE.bazel's go_sdk.nogo makes //bazel/go:vet, the analyzers of the SDK's cmd/vet (VET_ANALYZERS)
and packages/envoy's code rules (//packages/envoy/internal/lint:analyzers.bzl), run beside each
compile of a Go package in the configured modules as a validation action:
a finding fails that target's build, and Bazel keeps each package's result until its sources, the
files its build constraints leave out among them, or the facts and export data of its imports
change, so a change re-vets the packages it changes and those whose imports' export data changed,
nothing else. Every other Go package is analyzed only for the facts those packages import, as go
vet does a package's dependencies. A code rule reports only in packages/envoy's own files
(nogo_config).

A vet test builds the libraries and test sources under its requested platform and tags.
Its vet twins keep the test's build inputs without its runfiles, race flag or tags;
Bazel does not link their binaries. The actual lint result is the validation action.

A darwin_arm64 variant's tag sets, and a host variant's where the vet says they are derived, are
those .github/scripts/go_build_tags.py derives from the module's own build constraints, so that
between them they compile every file that platform builds under some tag; `<name>_tag_sets`
fails, naming the sets to write, once the module's files change them.
"""

load("@rules_go//go:def.bzl", "go_context", "go_rule", "new_go_info")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel:tree_files.bzl", "tree_files")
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

_VET_MODULES = ["packages/daemon", "packages/envoy", "packages/envoy/infra"]

def vet_module(package):
    for module in reversed(_VET_MODULES):
        if package == module or package.startswith(module + "/"):
            return module
    return None

# What a twin keeps of its test: what decides which files compile and against what.
_TWIN_ATTRS = ["srcs", "deps", "embed", "embedsrcs", "importpath", "x_defs", "gc_goopts", "cgo", "cdeps", "copts", "clinkopts"]

def vet_twin(go_test, name, attrs):
    """Declares a compile-only variant of the test for the vet aggregates."""
    if not vet_module(native.package_name()):
        return
    go_test(
        name = name + "_vet",
        data = ["//:bazel_pins"],
        tags = [
            "ci-excluded",
            "manual",
        ],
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

_VetInputs = provider(fields = ["validations"])

def _validations(targets):
    return depset(transitive = [
        target[_VetInputs].validations if _VetInputs in target else target[OutputGroupInfo]._validation
        for target in targets
        if _VetInputs in target or (OutputGroupInfo in target and hasattr(target[OutputGroupInfo], "_validation"))
    ])

def _vet_inputs_impl(ctx):
    return [_VetInputs(validations = _validations(ctx.attr.deps))]

_vet_inputs = rule(
    implementation = _vet_inputs_impl,
    attrs = {"deps": attr.label_list()},
)

def _vet_targets_impl(name, visibility, children):
    local = sorted([
        ":" + target["name"]
        for target in native.existing_rules().values()
        if target["kind"] == "go_library" or (
            target["kind"] == "go_test" and "ci-excluded" in (target.get("tags") or []) and
            target["name"].endswith("_vet")
        )
    ])
    _vet_inputs(name = name, deps = local, tags = ["manual"], testonly = True, visibility = visibility)
    _vet_inputs(
        name = name + "_tree",
        deps = local + children,
        tags = ["manual"],
        testonly = True,
        visibility = visibility,
    )

# Use Bazel's package tree rather than a generated list that can miss new packages.
vet_targets = macro(
    implementation = _vet_targets_impl,
    attrs = {"children": attr.label_list()},
    finalizer = True,
)

def _go_vet_test_impl(ctx):
    for variant, targets in ctx.split_attr.data.items():
        if not _validations(targets).to_list():
            fail("%s: %s has no nogo validation" % (ctx.label, variant))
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
        "data": attr.label_list(
            cfg = _variants,
            doc = "The package aggregates to vet under each variant.",
        ),
    },
    test = True,
    doc = "The nogo vet of a module's packages under each variant: its build is the vet, its run does nothing.",
)

def vet_subpackages(directory):
    """Vet a subtree whose directory is not itself a Bazel package."""
    return ["//" + native.package_name() + "/" + sub + ":vet_inputs_tree" for sub in native.subpackages(include = [directory + "/**"])]

def go_vet(name, variants, data = [":vet_inputs_tree"], derived_host = False, tags = []):
    """Vets the given package aggregates and checks any derived tag matrix."""
    # CI names these tests explicitly. A wildcard build vets its ordinary packages without
    # multiplying the build graph by the supplemental platforms and tags.
    go_vet_test(name = name, variants = variants, data = data + ["//:bazel_pins"], tags = tags + ["manual"])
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
    tree_files(
        name = name + "_tag_sources",
        srcs = [":tree"],
        name_suffixes = [".go"],
        names = ["go.mod", "go.sum"],
    )
    sh_binary(
        name = name + "_tag_sets_command",
        srcs = ["//bazel/sh:checkout.sh"],
        data = [
            ":" + name + "_tag_sources",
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
