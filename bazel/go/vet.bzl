"""go vet as rules_go's nogo, and the vets of the platforms and tags a module's tests never build.

MODULE.bazel's go_sdk.nogo makes //bazel/go:vet, the analyzers of the SDK's cmd/vet (VET_ANALYZERS),
run beside each compile of a package of VET_MODULES, as a validation action of the target that
compiles it: a finding fails that target's build, and Bazel keeps each package's result until its
sources or the facts and export data of its imports change, so a change re-vets the packages it
changes and those whose imports' export data changed, nothing else. Every other Go package is
analyzed only for the facts those packages import, as go vet does a package's dependencies.

A test leg builds a package only for the platform and tags its tests run under, so go_vet builds a
module's packages for the rest: under each of its variants, a platform and a build-tag set, its
go_vet_test holds the vet sets of the packages of its `scope`, and the build of that test is their
vet. Its run does nothing. Each package of a vet module declares its own sets (defs.bzl's
all_files, through vet_sets): `vet_set` holds the package's go_library targets and the vet twin
of each of its Go tests, `vet_set_race_or_tagged` its go_library targets and the twin of each test
whose own build is a race or tagged one, and `vet_set_subtree` and
`vet_set_subtree_race_or_tagged` the package's set and the subtree sets of the packages directly
below it, or nothing in the root of a Go module of its own. With `twins = "race_or_tagged"`, for a
vet of the legs' own platform with no tag, go_vet takes the race-or-tagged sets, which leave out
the files only a plain build compiles (a `//go:build !race` file); a package a change adds joins
the sets above it with no edit.

A vet twin (`<test>_vet`, vet_twin) is a go_test of its test's sources, dependencies and embedded
library, with none of the test's own build settings (race, gotags), data or run attributes, tagged
ci-inner and manual: no leg selects it, no wildcard builds it, and its package's vet sets hold it
in their data as a wrapper holds its inner (bazel/test-inventory.sh), with the Bazel pin the twin
holds. A race test cannot be built for a platform without cgo, and a test's data would be built
for the variant's platform too; the twin has neither. Its one datum is the Bazel pin, which
graph_inputs.py's pin-inputs asks of every test target. A vet set gives no file, so a twin's test
binary is never linked.

A darwin_arm64 variant's tag sets are those .github/scripts/go_build_tags.py derives from the
module's own build constraints, so that between them they compile every file darwin builds under
some tag; `<name>_tag_sets` fails, naming the sets to write, once the module's files change them.
"""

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

def vet_subtrees(suffix = "", under = None):
    """The `vet_set_subtree<suffix>` label of each package directly below this one (native.subpackages),
    or of each at or under the directory `under`, but one under a go.mod of this package below its
    own directory, which starts a Go module of its own: in a legacy macro, or a BUILD file."""
    package = native.package_name()
    prefix = "//" + package + "/" if package else "//"
    modules = [path[:-len("go.mod")] for path in native.glob(["**/go.mod"], allow_empty = True) if path != "go.mod"]
    return [
        prefix + sub + ":vet_set_subtree" + suffix
        for sub in native.subpackages(include = [under, under + "/**"] if under else ["**"], allow_empty = True)
        if not [module for module in modules if sub.startswith(module)]
    ]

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

def _validated(target):
    return OutputGroupInfo in target and getattr(target[OutputGroupInfo], "_validation", None)

VetSetInfo = provider(
    doc = "What a go_vet_set vets: how many go_library targets and vet twins it holds, directly or through its subsets, carry a nogo validation.",
    fields = {"vetted": "That count."},
)

def _go_vet_set_impl(ctx):
    vetted = len([target for target in ctx.attr.libraries + ctx.attr.data if _validated(target)])
    for subset in ctx.attr.subsets:
        vetted += subset[VetSetInfo].vetted
    return [DefaultInfo(), VetSetInfo(vetted = vetted)]

go_vet_set = rule(
    implementation = _go_vet_set_impl,
    attrs = {
        "libraries": attr.label_list(doc = "The package's go_library targets."),
        "data": attr.label_list(doc = "The package's vet twins (vet_twin), and the Bazel pin each holds."),
        "subsets": attr.label_list(providers = [VetSetInfo], doc = "The sets of other packages this one holds."),
    },
    doc = "A package's vet set: the targets a go_vet_test builds, under its variants, to vet them. It gives no file.",
)

def _vet_sets_impl(name, visibility, subtrees, module_root):
    rules = native.existing_rules().values()
    libraries = sorted([":" + rule["name"] for rule in rules if rule["kind"] == "go_library"])
    twins = sorted([rule["name"] for rule in rules if rule["kind"] == "go_test" and rule["name"].endswith("_vet") and "ci-inner" in rule.get("tags", [])])

    # The twin of a test whose own build is a race or tagged one: a go_test macro's twin is
    # `<its name>_vet`, and a wrapper's inner, `<its name>_inner`, carries its build.
    unplain = [
        rule["name"].removesuffix("_inner") + "_vet"
        for rule in rules
        if rule["kind"] == "go_test" and (rule.get("race") == "on" or rule.get("gotags"))
    ]
    for suffix, held in (("", twins), ("_race_or_tagged", [twin for twin in twins if twin in unplain])):
        go_vet_set(
            name = name + suffix,
            libraries = libraries,
            data = [":" + twin for twin in held] + (["//:bazel_pins"] if held else []),
            tags = ["manual"],
            testonly = True,
            visibility = visibility,
        )
        go_vet_set(
            name = name + "_subtree" + suffix,
            subsets = [] if module_root else [":" + name + suffix] + [subtree + suffix for subtree in subtrees],
            tags = ["manual"],
            testonly = True,
            visibility = visibility,
        )

# A package's vet sets (the module docstring says each): a finalizer, since it reads every rule of
# the package. defs.bzl's all_files declares them in each package of VET_MODULES.
vet_sets = macro(
    implementation = _vet_sets_impl,
    attrs = {
        "subtrees": attr.string_list(
            configurable = False,
            doc = "The vet_set_subtree label of each package directly below this one in its Go module.",
        ),
        "module_root": attr.bool(
            configurable = False,
            doc = "Whether the package holds a go.mod, the root of a Go module of its own, whose subtree sets hold nothing.",
        ),
    },
    finalizer = True,
    doc = "The package's vet_set, vet_set_race_or_tagged, vet_set_subtree and vet_set_subtree_race_or_tagged.",
)

def _go_vet_test_impl(ctx):
    if not [vet_set for vet_set in ctx.attr.sets if vet_set[VetSetInfo].vetted]:
        fail("%s vets no package: none of the go_library targets or twins of its sets has a nogo validation" % ctx.label)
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
        "sets": attr.label_list(
            cfg = _variants,
            providers = [VetSetInfo],
            doc = "The vet sets built under each variant.",
        ),
        "data": attr.label_list(doc = "The Bazel pin."),
    },
    test = True,
    doc = "The nogo vet of a module's packages under each variant: its build is the vet, its run does nothing.",
)

_TWINS = ["every", "race_or_tagged"]

def go_vet(name, scope, variants, twins = "every"):
    """The vet `name` of this module's packages in scope (go_vet_test), and, for a darwin_arm64
    variant, `<name>_tag_sets`: .github/scripts/go_build_tags.py over the module's declared files
    (:tree, in a tree of real files), which fails unless it prints that variant's sets.

    Args:
      name: the vet's name.
      scope: the packages it vets, as patterns from this directory: "..." for every package outside
        a Go module of its own below it, a directory for its package, "<directory>/..." for each
        package under it, that directory's among them.
      variants: go_vet_test's.
      twins: "every", or "race_or_tagged" (the module docstring says which).
    """
    if twins not in _TWINS:
        fail("//%s:%s: twins is %s, not one of %s" % (native.package_name(), name, twins, ", ".join(_TWINS)))
    for platform in variants:
        if platform != "host" and platform not in _PLATFORM_LABELS:
            fail("//%s:%s: variant platform %s is neither host nor one of %s" % (native.package_name(), name, platform, ", ".join(_PLATFORM_LABELS)))
    package = native.package_name()
    suffix = "" if twins == "every" else "_race_or_tagged"
    vetted = []
    for pattern in scope:
        if pattern == "...":
            vetted += [":vet_set" + suffix] + vet_subtrees(suffix)
        elif pattern.endswith("/..."):
            # The directory's own subtree set; where the directory is no package, those of the
            # packages directly under it. A directory below another package of this one must be a
            # package itself, whose label no package lists here.
            directory = pattern[:-len("/...")]
            below = vet_subtrees(suffix, under = directory)
            own = "//%s/%s:vet_set_subtree%s" % (package, directory, suffix)
            vetted += [own] if own in below or not below else below
        else:
            vetted.append("//%s/%s:vet_set%s" % (package, pattern, suffix))
    go_vet_test(name = name, variants = variants, sets = vetted, data = ["//:bazel_pins"])
    sets = variants.get("darwin_arm64")
    if not sets:
        return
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
        args = ["--in", package, "bazel/go/vet-tag-sets.sh", "//%s:%s" % (package, name), "darwin", "arm64"] + sets,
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
