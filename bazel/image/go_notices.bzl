"""go_notices: the third-party notices of Go programs an image ships, written by the build.

go_notices(name, binaries, srcs) writes one file, `name`, by running
scripts/go-third-party-notices.sh over the main packages of `binaries`, go_binary targets of one Go
module of the workspace, as the image builds them: GOOS and GOARCH of the target platform, cgo off
(the images link their programs static). It runs from that module's directory in a copy of the
sources of the binaries' packages and of every package of this repository they import (as
bazel/go/srcs.bzl's go_srcs takes them), the workspace's module files (//:go_work), and `srcs`, the
other files the script reads, such as the LICENSE of a package that embeds third-party code. The
script runs the go-licenses of //bazel/tools:go-licenses, the one this repository builds from its
pin, which it holds to tools/pinned/go-licenses; every module comes from @go_module_proxy, the tree
of those go.work names, with no network. The build fails where a module's license is missing,
unknown or not allowed (bazel/image/go-notices.sh).
"""

load("//bazel/go:inner_archive.bzl", "go_archive")

def _module_of(ctx, package, modules):
    found = ""
    for module in modules:
        if (package == module or package.startswith(module + "/")) and len(module) > len(found):
            found = module
    if not found:
        fail("go_notices %s: %s is in no Go module of the workspace %s" % (ctx.label, package, sorted(modules)))
    return found

def _go_notices_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    modules = [f.dirname for f in ctx.files._go_work if f.basename == "go.mod"]
    module = None
    packages = []
    sources = []
    for binary in ctx.attr.binaries:
        archive = go_archive("go_notices", binary)
        package = binary.label.package
        binary_module = _module_of(ctx, package, modules)
        if module == None:
            module = binary_module
        elif binary_module != module:
            fail("go_notices %s: %s is in the module %s and %s in %s; the notices of one go_notices are one module's" % (ctx.label, binary.label, binary_module, ctx.attr.binaries[0].label, module))
        packages.append("./" + package.removeprefix(module).removeprefix("/") if package != module else ".")
        for dependency in archive.transitive.to_list():
            if not dependency.label.workspace_name:
                sources.extend([f for f in dependency.srcs + dependency._embedsrcs if f.is_source])
    files = depset(sources + ctx.files._go_work + ctx.files._script_inputs + ctx.files.srcs).to_list()
    manifest = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(manifest, "".join(["%s\t%s\n" % (f.path, f.short_path) for f in files]))
    out = ctx.actions.declare_file(ctx.label.name)
    go_licenses = ctx.executable._go_licenses
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [
            ctx.file._script.path,
            sdk.go.path,
            go_licenses.path,
            ctx.file._proxy.path,
            manifest.path,
            module,
            out.path,
        ] + packages,
        inputs = depset(
            files + [manifest, ctx.file._script, ctx.file._proxy, sdk.root_file, sdk.package_list, sdk.license],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [sdk.go, go_licenses],
        outputs = [out],
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
            "PATH": "/usr/bin:/bin",
        },
        mnemonic = "GoNotices",
        progress_message = "Writing the Go notices of %{label}",
    )
    return [DefaultInfo(files = depset([out]))]

go_notices = rule(
    implementation = _go_notices_impl,
    attrs = {
        "binaries": attr.label_list(mandatory = True, allow_empty = False, doc = "The go_binary targets, of one Go module, whose notices the file holds."),
        "srcs": attr.label_list(allow_files = True, doc = "Other files of this repository the notices read, at their paths."),
        "_go_licenses": attr.label(default = Label("//bazel/tools:go-licenses"), executable = True, cfg = "exec"),
        "_go_work": attr.label(default = Label("//:go_work"), allow_files = True),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True),
        "_script": attr.label(default = Label("//bazel/image:go-notices.sh"), allow_single_file = True),
        "_script_inputs": attr.label_list(
            default = [
                Label("//scripts:go-third-party-notices.sh"),
                Label("//tools:pinned_go_licenses"),
            ],
            allow_files = True,
        ),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The third-party notices of the main packages of binaries, one Go module's, as a build writes them.",
)
