"""Go vet as rules_go's nogo, with supplemental vet checks for specific platforms and tags.

MODULE.bazel's go_sdk.nogo makes //bazel/go:nogo, the analyzers of the SDK's cmd/vet (VET_ANALYZERS)
and packages/envoy's code rules (//packages/envoy/internal/lint:analyzers.bzl), run beside each
compile of a Go package in the configured modules as a validation action:
a finding fails that target's build, and Bazel keeps each package's result until its sources, the
files its build constraints leave out among them, or the facts and export data of its imports
change, so a change re-vets the packages it changes and those whose imports' export data changed,
nothing else. Every other Go package is analyzed only for the facts those packages import, as go
vet does a package's dependencies. A code rule reports only in packages/envoy's own files
(nogo_config.bzl).

A vet test reads nogo's findings under each requested platform and tag set. For a test's package
they are those of `<name>_vet`, the go_test_package that compiles the package for the vets and for
each binary that links its tests (test_package), so one configuration compiles a package once.

A darwin_arm64 variant's tag sets, and a host variant's where the vet says they are derived, follow
the module's build constraints. `<name>_tag_sets` compares them with bazel/go/go_build_tags.py.
A darwin_arm64 variant analyzes every Go target of the module on a platform with no registered
C/C++ toolchain, where rules_go compiles without cgo. So `vet_targets` fails the package of a vetted
target whose `cdeps` apply on every platform; the Go rules of //bazel/go:defs.bzl leave them out
where rules_go compiles without cgo.
Supplemental vets read findings from their library and test archive inputs. Files declared only
on a binary, such as the daemon's pre-push fixture, are vetted when Bazel builds that binary.
"""

load("@rules_go//go:def.bzl", "GoArchive", "GoTestPackage", "go_context", "go_rule", "go_test_package", "new_go_info")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel/tools:defs.bzl", "with_tools_test")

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

_COMPILED_APART = ["packages/envoy/infra/gcp"]

_PACKAGE_ATTRS = ["srcs", "deps", "embed", "embedsrcs", "importpath", "gc_goopts", "cgo", "cdeps", "cppopts", "copts", "cxxopts", "clinkopts"]

def test_package(name, attrs):
    """Declares `<name>_vet`, the package of the go_test `name` with attrs, in a module the vets read.

    A package of external tests alone has no import path to take from a library, and rules_go would
    name it after its target: it takes the name of the test's own binary.

    Returns:
      The test_package of the test's binaries, or None in another module and in _COMPILED_APART,
      where each binary compiles the package itself.
    """
    if not vet_module(native.package_name()):
        return None
    compiled = {attr: attrs[attr] for attr in _PACKAGE_ATTRS if attr in attrs}
    if not attrs.get("embed") and not attrs.get("importpath"):
        compiled["importpath"] = native.package_name() + "/" + name + "_inner"
    go_test_package(
        name = name + "_vet",
        tags = ["manual"],
        testonly = True,
        **compiled
    )
    if native.package_name() in _COMPILED_APART:
        return None
    return ":" + name + "_vet"

_PLATFORMS = "//command_line_option:platforms"
_TAGS = "@rules_go//go/config:tags"
_ORIGINAL_TAGS = "@rules_go//go/private/rules:original_tags"
_RACE = "@rules_go//go/config:race"

_PLATFORM_LABELS = {
    "darwin_arm64": Label("@rules_go//go/toolchain:darwin_arm64"),
}

def _variants_impl(settings, attr):
    """A tag set's configuration is the one the gotags of a go_test give, which records the tags it
    replaced, so the vets and the tests of a tag set share each package they both compile."""
    configurations = {}
    for platform, tag_sets in attr.variants.items():
        for joined in tag_sets:
            tags = sorted(joined.split(",")) if joined else []
            configurations[platform + ":" + joined] = {
                _PLATFORMS: settings[_PLATFORMS] if platform == "host" else [_PLATFORM_LABELS[platform]],
                _RACE: False,
                _TAGS: tags,
                _ORIGINAL_TAGS: json.encode(settings[_TAGS]) if tags != settings[_TAGS] else "",
            }
    return configurations

_variants = transition(
    implementation = _variants_impl,
    inputs = [_PLATFORMS, _TAGS],
    outputs = [_PLATFORMS, _RACE, _TAGS, _ORIGINAL_TAGS],
)

_VetInputs = provider(fields = ["archives", "findings"])

def _archives(targets):
    """The GoArchiveData of every package that the targets compile or read."""
    transitive = []
    for target in targets:
        if _VetInputs in target:
            transitive.append(target[_VetInputs].archives)
        elif GoArchive in target:
            transitive.append(target[GoArchive].transitive)
        elif GoTestPackage in target:
            transitive.append(target[GoTestPackage].external.transitive)
    return depset(transitive = transitive)

def _findings(targets):
    return depset(transitive = [
        target[_VetInputs].findings if _VetInputs in target else target[OutputGroupInfo].nogo_fix
        for target in targets
        if _VetInputs in target or (OutputGroupInfo in target and hasattr(target[OutputGroupInfo], "nogo_fix"))
    ])

def _vet_inputs_impl(ctx):
    return [_VetInputs(archives = _archives(ctx.attr.deps), findings = _findings(ctx.attr.deps))]

_vet_inputs = rule(
    implementation = _vet_inputs_impl,
    attrs = {"deps": attr.label_list()},
)

def _vet_targets_impl(name, visibility, children):
    targets = [
        target
        for target in native.existing_rules().values()
        if target["kind"] in ["go_library", "go_test_package"]
    ]
    for target in targets:
        if type(target.get("cdeps")) != "select" and target.get("cdeps"):
            fail((
                "//%s:%s: its cdeps apply on every platform, so a darwin_arm64 vet cannot analyze it: " +
                "that platform has no C/C++ toolchain. Declare it with go_library or go_test of " +
                "//bazel/go:defs.bzl, which leave cdeps out where rules_go compiles without cgo."
            ) % (native.package_name(), target["name"]))
    local = sorted([":" + target["name"] for target in targets])
    _vet_inputs(name = name, deps = local, tags = ["manual"], testonly = True, visibility = visibility)
    _vet_inputs(
        name = name + "_tree",
        deps = local + children,
        tags = ["manual"],
        testonly = True,
        visibility = visibility,
    )

vet_targets = macro(
    implementation = _vet_targets_impl,
    attrs = {"children": attr.label_list()},
    finalizer = True,
)

def _nogo_log(file):
    return file.path if file.basename == "nogo.log" else None

def _go_vet_test_impl(ctx):
    manifest = ctx.actions.declare_file(ctx.label.name + ".findings")
    entries = []
    reports = []
    for index, (variant, targets) in enumerate(sorted(ctx.split_attr._variant_inputs.items())):
        findings = _findings(targets)
        if not findings.to_list():
            fail("%s: %s has no nogo findings directories" % (ctx.label, variant))

        report = ctx.actions.declare_file("%s.variant-%d.log" % (ctx.label.name, index))
        logs = ctx.actions.args()
        logs.add_all(findings, map_each = _nogo_log)
        logs.set_param_file_format("multiline")
        logs.use_param_file("%s", use_always = True)
        ctx.actions.run_shell(
            inputs = findings,
            outputs = [report],
            arguments = [report.path, logs],
            command = """set -eu
while IFS= read -r log; do
  cat -- "$log"
  printf '\\n'
done < "$2" > "$1"
""",
            mnemonic = "CollectNogoFindings",
            use_default_shell_env = True,
        )
        reports.append(report)
        entries.append("%s\t%s\n" % (variant, report.short_path))
    ctx.actions.write(manifest, "".join(entries))
    executable = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.expand_template(
        template = ctx.file._check,
        output = executable,
        substitutions = {"@@MANIFEST@@": manifest.short_path},
        is_executable = True,
    )
    return [DefaultInfo(
        executable = executable,
        runfiles = ctx.runfiles(files = [manifest] + reports),
    )]

def _variant_input_labels(input_labels):
    return [Label(label) for label in input_labels]

go_vet_test = rule(
    implementation = _go_vet_test_impl,
    attrs = {
        "variants": attr.string_list_dict(
            mandatory = True,
            doc = "Each platform (host, or a key of _PLATFORM_LABELS) and the build-tag sets, each comma-joined, to vet it under.",
        ),
        "input_labels": attr.string_list(mandatory = True),
        "_variant_inputs": attr.label_list(default = _variant_input_labels, cfg = _variants),
        "_check": attr.label(default = Label("//bazel/go:vet-variant-check.sh"), allow_single_file = True),
    },
    test = True,
    doc = "Fails on any nogo finding in a module's packages across the given platforms and build tags.",
)

def _go_own_tags_test_impl(ctx):
    archives = _archives([target for targets in ctx.split_attr._variant_inputs.values() for target in targets] + ctx.attr._test_main)
    sources = depset([
        source
        for archive in archives.to_list()
        if archive.label.repo_name
        for source in archive.srcs
        if source.extension == "go"
    ])
    report = ctx.actions.declare_file(ctx.label.name + ".report")
    scanned = ctx.actions.args()
    scanned.add_all(sources)
    scanned.set_param_file_format("multiline")
    scanned.use_param_file("%s", use_always = True)
    ctx.actions.run(
        executable = ctx.file._check,
        arguments = ["scan", report.path, "|".join(ctx.attr.own_tags), scanned],
        inputs = sources,
        outputs = [report],
        mnemonic = "ScanOwnTags",
        use_default_shell_env = True,
    )
    executable = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(
        executable,
        "#!/usr/bin/env bash\nexec bash %s judge %s\n" % (ctx.file._check.short_path, report.short_path),
        is_executable = True,
    )
    return [DefaultInfo(
        executable = executable,
        runfiles = ctx.runfiles(files = [ctx.file._check, report]),
    )]

go_own_tags_test = rule(
    implementation = _go_own_tags_test_impl,
    attrs = {
        "input_labels": attr.string_list(mandatory = True),
        "own_tags": attr.string_list(mandatory = True),
        "variants": attr.string_list_dict(mandatory = True),
        "_check": attr.label(default = Label("//bazel/go:own-tags-check.sh"), allow_single_file = True),
        "_test_main": attr.label_list(default = ["@rules_go//go/tools/bzltestutil"], providers = [GoArchive]),
        "_variant_inputs": attr.label_list(default = _variant_input_labels, cfg = _variants),
    },
    test = True,
    doc = "Fails where a Go file of another module, in the packages of input_labels, names one of own_tags in a build constraint.",
)

def vet_subpackages(directory):
    """Vet a subtree whose directory is not itself a Bazel package."""
    return ["//" + native.package_name() + "/" + sub + ":vet_inputs_tree" for sub in native.subpackages(include = [directory + "/**"])]

_TAG_SCAN_EXCLUDED = [
    "**/.*",
    "**/.*/**",
    "**/_*",
    "**/_*/**",
    "**/node_modules/**",
    "**/testdata/**",
]

def _tag_scan_skips_dir(part):
    return part.startswith((".", "_")) or part in ["node_modules", "testdata"]

def vet_tag_files():
    """Declare the Go files the tag scanner can read below this Bazel package."""
    nested = native.glob(["**/go.mod"], exclude = _TAG_SCAN_EXCLUDED + ["go.mod"], allow_empty = True)
    native.filegroup(
        name = "vet_tag_files",
        srcs = native.glob(
            ["**/*.go"],
            exclude = _TAG_SCAN_EXCLUDED + [path[:-len("go.mod")] + "**" for path in nested],
            allow_empty = True,
        ),
        visibility = ["//" + vet_module(native.package_name()) + ":__pkg__"],
    )

def vet_tag_sources(packages):
    """Select the tag scanner's Go sources and metadata for the calling Go module."""
    module = native.package_name()
    return ["go.mod", "go.sum"] + [
        "//" + package + ":vet_tag_files"
        for package, owner in packages
        if owner == module and not any([_tag_scan_skips_dir(part) for part in package[len(module):].split("/")])
    ]

def go_vet(name, variants, data = [":vet_inputs_tree"], derived_host = False, tags = [], tag_sources = [], tag_set_test_tags = []):
    """Vets the given package aggregates and checks any derived tag matrix."""
    go_vet_test(
        name = name,
        size = "small",
        input_labels = [str(native.package_relative_label(label)) for label in data],
        tags = tags + ["block-network"],
        variants = variants,
    )
    derived = []
    if variants.get("darwin_arm64"):
        derived.append(("darwin", "arm64", variants["darwin_arm64"]))
    if derived_host:
        derived.append(("linux", "host", variants["host"]))
    if not derived:
        return
    if len(derived) > 1:
        fail("//%s:%s: a vet takes one variant whose sets are derived, darwin_arm64 or the host" % (native.package_name(), name))
    goos, goarch, sets = derived[0]
    package = native.package_name()
    if not tag_sources:
        fail("//%s:%s: a derived variant requires Go sources and module metadata" % (package, name))
    sh_binary(
        name = name + "_tag_sets_command",
        srcs = ["//bazel/sh:checkout.sh"],
        data = tag_sources + [
            "//bazel/go:go_build_tags.py",
            "//bazel/go:vet-tag-sets.sh",
        ],
    )
    with_tools_test(
        name = name + "_tag_sets",
        size = "small",
        args = ["--in", package, "bazel/go/vet-tag-sets.sh", "//%s:%s" % (package, name), goos, goarch] + sets,
        test = ":%s_tag_sets_command" % name,
        tags = tag_set_test_tags,
        tools = [
            "go",
            "source_tree",
        ],
    )

def _go_vet_suite_test_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    vet = [f for f in sdk.tools.to_list() if f.basename == "vet" or f.basename == "vet.exe"]
    if len(vet) != 1:
        fail("%s: wanted one cmd/vet binary from the Go SDK, found %d" % (ctx.label, len(vet)))
    executable = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.expand_template(
        template = ctx.file._check,
        output = executable,
        substitutions = {
            "@@CODE_RULES@@": ctx.executable.code_rules.short_path,
            "@@NOGO@@": ctx.executable.nogo.short_path,
            "@@NOGO_RACE@@": ctx.executable.nogo_race.short_path,
            "@@SDK_VET@@": vet[0].short_path,
        },
        is_executable = True,
    )
    return [DefaultInfo(
        executable = executable,
        runfiles = ctx.runfiles(
            files = [vet[0], ctx.executable.code_rules, ctx.executable.nogo, ctx.executable.nogo_race] + ctx.files.data,
        ),
    )]

go_vet_suite_test = rule(
    implementation = _go_vet_suite_test_impl,
    attrs = {
        "code_rules": attr.label(mandatory = True, cfg = "target", executable = True),
        "data": attr.label_list(allow_files = True),
        "nogo": attr.label(mandatory = True, cfg = "exec", executable = True),
        "nogo_race": attr.label(mandatory = True, cfg = "exec", executable = True),
        "_check": attr.label(default = ":vet-suite-check.sh", allow_single_file = True),
    },
    test = True,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "Compares the analyzers in the built nogo tools with cmd/vet and cmd/code-rules.",
)

def _nogo_findings_impl(ctx):
    go = go_context(ctx, importpath = ctx.attr.importpath)
    findings = go.archive(go, new_go_info(go, ctx.attr)).data._nogo_diagnostics
    if not findings:
        fail("%s: no nogo ran on the package" % ctx.label)
    return [DefaultInfo(files = depset([findings]), runfiles = ctx.runfiles(files = [findings]))]

nogo_findings = go_rule(
    _nogo_findings_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = [".go"], doc = "The package's Go files, whatever their build constraints."),
        "importpath": attr.string(mandatory = True),
        "_go_context_data": attr.label(default = "@rules_go//:go_context_data"),
        "_nogo": attr.label(default = "//bazel/go:nogo", cfg = "exec"),
    },
    doc = "What //bazel/go:nogo reports on a package, for a test of nogo itself.",
)
