"""The worker image's GNU tar build on musl, beside tar_src.bzl.

musl_output(name, src, output_group = None): src, or that output group of it, built for
:musl_x86_64, the platform whose C toolchain is toolchains_musl's. The C targets of this package are
compatible with that platform alone, so a test, the image or `bazel build ...` reaches each of them
through one musl_output, which builds it once.

musl_tool(name, tool): the program `tool` of the resolved C toolchain's binutils (nm, readelf, ar),
as the toolchain's own file, for a test to run.

musl_strip(name, src): src stripped of its symbols by the resolved C toolchain's strip.

musl_cc_binary(name, src, sysroot, flags): the one C file src compiled and linked by the resolved C
toolchain's gcc with flags alone, taking headers from sysroot/usr/include and start files and
libraries from sysroot/usr/lib, as a gcc command line of main's Dockerfile builds it. cc_binary
cannot name the sysroot, a folder, in its flags.

dir_variables(name, dirs): for each label of dirs, the make variable its value names, set to the
topmost folder of the label's files relative to the execution root, for a configure_make's env to
put on PATH or on an include path, where rules_foreign_cc takes a folder and `$(execpath)` names
a file. Its files are the labels' files with their runfiles, which a configure_make stages from its
`toolchains`.
"""

load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("@bazel_tools//tools/cpp:toolchain_utils.bzl", "find_cpp_toolchain", "use_cpp_toolchain")

def musl_output(name, src, output_group = None, **kwargs):
    selected = src
    if output_group:
        selected = name + "_" + output_group
        native.filegroup(
            name = selected,
            srcs = [src],
            output_group = output_group,
        )
    platform_transition_filegroup(
        name = name,
        srcs = [selected],
        target_platform = Label(":musl_x86_64"),
        **kwargs
    )

def _toolchain_file(cc, tool):
    # The toolchain names each binutils program <triple>-<tool>, as it names nm.
    path = cc.nm_executable.rpartition("-")[0] + "-" + tool
    found = [file for file in cc.all_files.to_list() if file.path == path]
    if len(found) != 1:
        fail("the C toolchain holds %d files at %s, not one" % (len(found), path))
    return found[0]

def _musl_tool_impl(ctx):
    return [DefaultInfo(files = depset([_toolchain_file(find_cpp_toolchain(ctx), ctx.attr.tool)]))]

musl_tool = rule(
    implementation = _musl_tool_impl,
    attrs = {
        "tool": attr.string(mandatory = True, values = ["ar", "nm", "readelf"], doc = "The binutils program."),
        "_cc_toolchain": attr.label(default = Label("@bazel_tools//tools/cpp:current_cc_toolchain")),
    },
    toolchains = use_cpp_toolchain(),
    doc = "The resolved C toolchain's binutils program `tool`.",
)

def _musl_strip_impl(ctx):
    cc = find_cpp_toolchain(ctx)
    out = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.run(
        executable = _toolchain_file(cc, "strip"),
        arguments = ["-o", out.path, ctx.file.src.path],
        inputs = [ctx.file.src],
        outputs = [out],
        mnemonic = "MuslStrip",
        progress_message = "Stripping %{input}",
    )
    return [DefaultInfo(files = depset([out]))]

musl_strip = rule(
    implementation = _musl_strip_impl,
    attrs = {
        "src": attr.label(mandatory = True, allow_single_file = True, doc = "The binary to strip."),
        "_cc_toolchain": attr.label(default = Label("@bazel_tools//tools/cpp:current_cc_toolchain")),
    },
    toolchains = use_cpp_toolchain(),
    doc = "src, stripped by the resolved C toolchain's strip.",
)

def _musl_cc_binary_impl(ctx):
    cc = find_cpp_toolchain(ctx)
    sysroot = ctx.file.sysroot
    out = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.run(
        executable = cc.compiler_executable,
        # As the toolchain's own actions do, gcc finds its programs beside the path it was called
        # by, so it reads only the toolchain files the action stages.
        arguments = ["-no-canonical-prefixes"] + ctx.attr.flags + [
            "-isystem",
            sysroot.path + "/usr/include",
            "-B" + sysroot.path + "/usr/lib",
            "-o",
            out.path,
            ctx.file.src.path,
        ],
        inputs = depset([ctx.file.src, sysroot], transitive = [cc.all_files]),
        outputs = [out],
        mnemonic = "MuslCcBinary",
        progress_message = "Compiling and linking %{output}",
    )
    return [DefaultInfo(files = depset([out]), executable = out)]

musl_cc_binary = rule(
    implementation = _musl_cc_binary_impl,
    attrs = {
        "flags": attr.string_list(doc = "gcc's flags, before the sysroot's."),
        "src": attr.label(mandatory = True, allow_single_file = [".c"], doc = "The C file."),
        "sysroot": attr.label(mandatory = True, allow_single_file = True, doc = "The musl sysroot, a folder holding usr/include and usr/lib."),
        "_cc_toolchain": attr.label(default = Label("@bazel_tools//tools/cpp:current_cc_toolchain")),
    },
    executable = True,
    toolchains = use_cpp_toolchain(),
    doc = "One C file built into a program by the resolved C toolchain's gcc against a musl sysroot.",
)

def _dir_variables_impl(ctx):
    variables = {}
    files = []
    runfiles = []
    for target, name in ctx.attr.dirs.items():
        target_files = target[DefaultInfo].files.to_list()
        root = None
        for file in target_files:
            if root == None or root.startswith(file.dirname):
                root = file.dirname
        if root == None:
            fail("%s holds no file" % target.label)
        for file in target_files:
            if not file.dirname.startswith(root):
                fail("%s: %s is outside %s, the folder of its other files" % (target.label, file.path, root))
        if variables.get(name, root) != root:
            fail("%s names %s and %s" % (name, variables[name], root))
        variables[name] = root
        files.append(target[DefaultInfo].files)
        runfiles.append(target[DefaultInfo].default_runfiles)
    all_files = depset(transitive = files)
    return [
        DefaultInfo(files = all_files, runfiles = ctx.runfiles(transitive_files = all_files).merge_all(runfiles)),
        platform_common.TemplateVariableInfo(variables),
    ]

dir_variables = rule(
    implementation = _dir_variables_impl,
    attrs = {
        "dirs": attr.label_keyed_string_dict(mandatory = True, allow_files = True, doc = "Each label, and the make variable its folder sets."),
    },
    doc = "A make variable for each label of dirs: the topmost folder of its files.",
)
