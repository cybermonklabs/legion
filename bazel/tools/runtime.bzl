"""Local execution-platform tools, distinct from downloaded checker/tool pins.

The configured files are ordinary declared inputs of native actions, including
Linux's loader/library closure. macOS system libraries are part of its sealed
OS runtime, identified by the exact OS build and CPU in platform.json.
No caller PATH, LD_* or DYLD_* value configures this toolchain.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")

_EXECUTABLES = ["bash", "tar", "cp", "mkdir", "chmod", "rm", "cat", "gzip"]

def _system_tool(rctx, name):
    for directory in ["/usr/bin", "/bin"]:
        path = rctx.path(directory + "/" + name)
        rctx.watch(path)
        if path.exists:
            rctx.watch(path.realpath)
            return path.realpath
    fail("native POSIX runtime: this execution platform has no " + name)

def _execute(rctx, arguments):
    return rctx.execute(
        arguments,
        environment = {name: None for name in rctx.os.environ} | {"PATH": "/usr/bin:/bin", "LC_ALL": "C"},
    )

def _linux_libraries(rctx, executable):
    # ldd resolves the actual transitive DT_NEEDED closure using the platform's
    # native loader. No home, caller library path or preload participates.
    rctx.watch(executable)
    result = _execute(rctx, ["/usr/bin/ldd", str(executable)])
    output = result.stdout + result.stderr
    if "not a dynamic executable" in output or "statically linked" in output:
        return [], None
    if result.return_code:
        fail("native POSIX runtime: ldd %s exited %d\n%s" % (executable, result.return_code, output))
    libraries = []
    loader = None
    for line in output.splitlines():
        words = [word for word in line.replace("\t", " ").split(" ") if word]
        for word in words:
            if word.startswith("/"):
                libraries.append(word)
        if words and words[0].startswith("/"):
            loader = words[0]
    if not loader:
        fail("native POSIX runtime: ldd reported no ELF loader for %s\n%s" % (executable, output))
    return libraries, loader

def _native_posix_runtime_repository_impl(rctx):
    linux = rctx.os.name == "linux"
    if not linux and rctx.os.name not in ["mac os x", "darwin"]:
        fail("native POSIX runtime requires Linux or macOS, not " + rctx.os.name)
    # The lint launcher uses these only through this repository's declared bin/.
    programs = {name: _system_tool(rctx, name) for name in _EXECUTABLES + ["sh", "find", "sort", "touch", "jq", "tr", "mv", "ln", "dirname", "basename", "mktemp", "env", "git", "tee", "grep"]}
    sdk = rctx.path(rctx.attr.sdk_root).dirname
    # PATH resolves only these declared SDK/runtime files, never host namesakes.
    programs.update({"go": sdk.get_child("bin/go"), "bun": rctx.path(rctx.attr.bun), "node": rctx.path(rctx.attr.node)})
    if linux:
        rctx.watch("/usr/bin/ldd")
        rctx.watch("/etc/ld.so.cache")
    files = []
    libraries = {}
    dynamic = []
    loader = None
    for name, path in programs.items():
        destination = "bin/" + name
        rctx.symlink(path, destination)
        files.append(destination)
        if linux:
            dependencies, program_loader = _linux_libraries(rctx, path)
            if dependencies:
                dynamic.append(name)
                loader = program_loader
                for dependency in dependencies:
                    libraries[dependency] = True

    # SDK tools are declared separately by go_sdk_tool; include any system
    # libraries their prebuilt executables need in this same platform closure.
    sdk_programs = [sdk.get_child("bin/go"), sdk.get_child("bin/gofmt"), rctx.path(rctx.attr.biome_native)]
    tool_directory = sdk.get_child("pkg/tool")
    rctx.watch_tree(tool_directory)
    for platform in tool_directory.readdir():
        if platform.is_dir:
            sdk_programs.extend([path for path in platform.readdir() if not path.is_dir])
    if linux:
        for path in sdk_programs:
            dependencies, sdk_loader = _linux_libraries(rctx, path)
            if path == sdk_programs[0] and dependencies:
                dynamic.append("go")
            if sdk_loader:
                loader = sdk_loader
            for dependency in dependencies:
                libraries[dependency] = True
    for path in sorted(libraries):
        source = rctx.path(path)
        rctx.watch(source)
        rctx.watch(source.realpath)
        destination = "lib/" + source.basename
        rctx.symlink(source.realpath, destination)
        files.append(destination)
    if loader:
        rctx.symlink(rctx.path(loader).realpath, "loader")
        files.append("loader")
    rctx.file("lib/.root", "", executable = False)
    files.append("lib/.root")

    identity = {"os": rctx.os.name, "architecture": rctx.os.arch}
    if linux:
        identity["os_release"] = rctx.read("/etc/os-release")
    else:
        result = _execute(rctx, ["/usr/bin/sw_vers", "-buildVersion"])
        if result.return_code:
            fail("native POSIX runtime: sw_vers -buildVersion failed\n" + result.stderr)
        identity["os_build"] = result.stdout.strip()
        identity["system_version"] = rctx.read("/System/Library/CoreServices/SystemVersion.plist")
    rctx.file("platform.json", json.encode(identity) + "\n", executable = False)
    files.append("platform.json")
    # Repository preparation consumes this same configured closure, not another host scan.
    rctx.file("runtime_files.json", json.encode({
        "files": sorted(depset(files).to_list()),
        "programs": {name: "bin/" + name for name in programs},
        "library_root": "lib/.root",
    }) + "\n", executable = False)
    rctx.file("defs.bzl", "DYNAMIC_EXECUTABLES = %s\nSYSTEM_SHELL = %s\nHAS_LOADER = %s\n" % (repr(dynamic), repr(str(programs["bash"])), repr(loader != None)), executable = False)
    build = [
        'package(default_visibility = ["//visibility:public"])',
        "filegroup(name = \"files\", srcs = %s)" % repr(sorted(depset(files).to_list())),
        'exports_files(["lib/.root", "platform.json", "runtime_files.json"]%s)' % (" + [\"loader\"]" if loader else ""),
    ]
    for name in programs:
        build.append('filegroup(name = %s, srcs = [%s], data = [":files"])' % (repr(name), repr("bin/" + name)))
    rctx.file("BUILD.bazel", "\n".join(build) + "\n", executable = False)

native_posix_runtime_repository = repository_rule(
    implementation = _native_posix_runtime_repository_impl,
    attrs = {
        "sdk_root": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("ROOT"), allow_single_file = True),
        "bun": attr.label(default = "@bun//:bun", allow_single_file = True),
        "node": attr.label(default = "@node//:node", allow_single_file = True),
        "biome_native": attr.label(default = "@bun_deps//:biome_native", allow_single_file = True),
    },
    local = True,
    configure = True,
    doc = "Configure actual native POSIX programs and their execution-platform runtime inputs; install nothing.",
)

def _native_posix_runtime_impl(ctx):
    programs = {name: target[DefaultInfo].files.to_list()[0] for target, name in ctx.attr.programs.items()}
    files = depset(ctx.files.files + programs.values() + ctx.files.loader + [ctx.file.library_root])
    return [
        DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files)),
        platform_common.ToolchainInfo(
            programs = programs,
            loader = ctx.file.loader,
            library_root = ctx.file.library_root,
            dynamic = ctx.attr.dynamic,
            system_shell = ctx.attr.system_shell,
            files = files,
        ),
    ]

native_posix_runtime = rule(
    implementation = _native_posix_runtime_impl,
    attrs = {
        "programs": attr.label_keyed_string_dict(allow_files = True, cfg = "exec", mandatory = True),
        "loader": attr.label(allow_single_file = True, cfg = "exec"),
        "library_root": attr.label(allow_single_file = True, cfg = "exec", mandatory = True),
        "files": attr.label(allow_files = True, cfg = "exec", mandatory = True),
        "dynamic": attr.string_list(),
        "system_shell": attr.string(mandatory = True),
    },
    doc = "The declared native POSIX tools and runtime for an execution platform.",
)

def native_posix_argv(runtime, name, executable = None):
    """A standard executable's argv, selecting declared Linux loader/libraries when needed."""
    executable = executable or runtime.programs[name]
    if name in runtime.dynamic:
        return [runtime.loader.path, "--library-path", runtime.library_root.dirname, executable.path]
    return [executable.path]

def native_posix_command(runtime, name, executable = None):
    """Quote a standard-tool command for an explicitly invoked native shell."""
    return " ".join([shell.quote(argument) for argument in native_posix_argv(runtime, name, executable)])

def native_posix_functions(runtime):
    """Shell bindings to declared files, never executable lookups through an ambient PATH."""
    return "\n".join([
        "native_%s() { %s \"$@\"; }" % (name, native_posix_command(runtime, name))
        for name in _EXECUTABLES
        if name != "bash"
    ])

def _runfile(file):
    path = file.short_path
    return path[3:] if path.startswith("../") else "_main/" + path

def native_posix_receipt(runtime, log):
    """A log-only test with the same declared interpreter/cat runtime as its action."""
    def_path = '"${TEST_SRCDIR:?}/%s"'
    command = []
    if "cat" in runtime.dynamic:
        command = [
            def_path % _runfile(runtime.loader),
            "--library-path",
            def_path % _runfile(runtime.library_root)[:-len("/.root")],
        ]
    command.extend([
        def_path % _runfile(runtime.programs["cat"]),
        def_path % _runfile(log),
    ])
    # Bazel starts shell tests through its own native test setup. The shebang
    # names this configured platform interpreter, whose bytes and runtime are
    # also declared test inputs; every command in the test uses runfiles paths.
    return "#!" + runtime.system_shell + "\nexec " + " ".join(command) + "\n"
