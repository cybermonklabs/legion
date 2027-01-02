"""go_library and go_binary, which bazel/go/defs.bzl re-exports, with the helpers go_library
shares with defs.bzl's go_test.

They are apart from bazel/go/defs.bzl because bazel-diff hashes each target with the text, not the
loads, of each .bzl file on its instantiation stack. The targets these two macros declare, among
them each go_library with its control-patched sources, then do not have defs.bzl on their stack.
That reaches past those targets: bazel-diff's node for an external repository such as @bun
reaches the nogo analyzers, which are go_library targets, through //bazel/go:nogo.
"""

load("@rules_go//go:def.bzl", _go_binary = "go_binary", _go_library = "go_library")
load("//bazel/control:defs.bzl", "control_sources")
load("//bazel/go:all_files.bzl", "all_files")
load("//bazel/recorded:defs.bzl", "LEGIONRAN", "RAN", "RECORD_ON", "recordable_importpath")
load("@incremental//bazel/go:record.bzl", "go_recorded_srcs")

def _label(name):
    return "//%s:%s" % (native.package_name(), name)

def _control_selects(name, srcs, embedsrcs, record = None):
    """srcs and embedsrcs, each a select of its control-patched copy (control_sources, in
    bazel/control/defs.bzl) when //bazel/control:library names this target, as a
    go_control_run_test's transition sets it, and of the sources as given otherwise."""
    match = name + "_control_enabled"
    mutant = name + "_control_sources"
    native.config_setting(
        name = match,
        flag_values = {"//bazel/control:library": _label(name)},
        visibility = ["//visibility:private"],
    )
    control_sources(
        name = mutant,
        srcs = srcs,
        embedsrcs = embedsrcs,
        tags = ["manual"],
        visibility = ["//visibility:private"],
    )
    original = {"srcs": srcs, "embedsrcs": embedsrcs}
    selected = {}
    for attr_name, sources in original.items():
        patched = mutant + "_" + attr_name
        native.filegroup(
            name = patched,
            srcs = [":" + mutant],
            output_group = attr_name,
            tags = ["manual"],
            visibility = ["//visibility:private"],
        )
        if type(sources) == "select":
            group = name + "_original_" + attr_name
            native.filegroup(name = group, srcs = sources, visibility = ["//visibility:private"])
            sources = [":" + group]
        branches = {":" + match: [":" + patched]}
        if record and attr_name == "srcs":
            # RecordInside Job only: gotests' copies in the recorded configuration (bazel/recorded/defs.bzl).
            go_recorded_srcs(
                name = name + "_recorded_srcs",
                srcs = sources,
                importpath = record.importpath,
                test = record.test,
                ran = RAN,
                tags = ["manual"],
                testonly = record.testonly,
                visibility = ["//visibility:private"],
            )
            branches[RECORD_ON] = [":" + name + "_recorded_srcs"]
        branches["//conditions:default"] = sources
        selected[attr_name] = select(branches)
    return selected

_CGO_OFF = Label("@rules_go//go/toolchain:cgo_off")

def _cgo_cdeps(name, kwargs):
    """kwargs with cdeps left out on a platform where rules_go compiles without cgo (bazel/go/defs.bzl's module docstring)."""
    cdeps = kwargs.get("cdeps")
    if not cdeps:
        return kwargs
    if type(cdeps) == "select":
        fail("%s: give cdeps as a list; the rule selects it per platform" % name)
    return kwargs | {"cdeps": select({_CGO_OFF: [], "//conditions:default": cdeps})}

def recorded(kwargs, importpath, test):
    """kwargs with legionran in deps in the recorded configuration, and what _control_selects needs to copy
    the sources there, or None where the package is not recorded (RecordInside Job only)."""
    if not importpath:
        return kwargs, None
    kwargs = dict(kwargs, deps = kwargs.get("deps", []) + select({RECORD_ON: [LEGIONRAN], "//conditions:default": []}))
    return kwargs, struct(importpath = importpath, test = test, testonly = test or kwargs.get("testonly", False))

def recorded_sources(name, srcs, importpath, test):
    """srcs, as a select of gotests' copies in the recorded configuration (RecordInside Job only)."""
    if type(srcs) == "select":
        group = name + "_unrecorded_srcs"
        native.filegroup(name = group, srcs = srcs, testonly = test, visibility = ["//visibility:private"])
        srcs = [":" + group]
    go_recorded_srcs(
        name = name + "_recorded_srcs",
        srcs = srcs,
        importpath = importpath,
        test = test,
        ran = RAN,
        tags = ["manual"],
        testonly = test,
        visibility = ["//visibility:private"],
    )
    return select({RECORD_ON: [":" + name + "_recorded_srcs"], "//conditions:default": srcs})

def go_library(name, srcs = [], embedsrcs = [], **kwargs):
    all_files()
    kwargs, record = recorded(kwargs, kwargs.get("importpath") if recordable_importpath(native.package_name()) else None, False)
    _go_library(name = name, **(_cgo_cdeps(name, kwargs) | _control_selects(name, srcs, embedsrcs, record)))

def go_binary(**kwargs):
    all_files()
    _go_binary(**kwargs)

package_label = _label

control_selects = _control_selects

cgo_cdeps = _cgo_cdeps

recorded_kwargs = recorded

recorded_srcs = recorded_sources
