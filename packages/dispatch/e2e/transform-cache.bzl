"""e2e_transform_cache: Playwright's compile cache of one project, built once for all its parts.

Before a Playwright run starts a test, its runner compiles the TypeScript of the config, the
reporters, the specs and every module they import, and keeps the result in PWTEST_CACHE_DIR. A
test that runs Playwright in its own copy of the tree starts with an empty cache. This rule's
action copies the declared files of this repository (the runner copies no other repository's
runfiles) to their paths from the root, as bazel/bun/runner.sh copies a test's runfiles,
publishes the workspace's Bun install beside them, and runs `playwright test --list` there:
listing loads the config, the reporters and every spec of the project, so it compiles each of
them. Its output is the cache directory. With PWTEST_CACHE_ROOT set, the patched Playwright
(patches/playwright@1.64.1.patch) keys an entry by the file's path from that root, its whole
content hash and the Node.js version, so a test in another copy of the tree finds these entries,
and compiles again any source that differs.
"""

def _e2e_transform_cache_impl(ctx):
    sources = {}
    generated = {}
    for file in ctx.files.srcs:
        if file.short_path.startswith("../"):
            continue
        if file.is_source:
            sources[file.path] = file
        elif file.path == ctx.bin_dir.path + "/" + file.short_path:
            generated[file.short_path] = file
        else:
            fail("%s: %s is built outside %s" % (ctx.label, file.path, ctx.bin_dir.path))
    source_listing = ctx.actions.declare_file(ctx.label.name + ".sources")
    ctx.actions.write(source_listing, "".join([path + "\n" for path in sorted(sources)]))
    generated_listing = ctx.actions.declare_file(ctx.label.name + ".generated")
    ctx.actions.write(generated_listing, "".join([path + "\n" for path in sorted(generated)]))
    files = sources.values() + generated.values()
    listing = [source_listing, generated_listing]
    output = ctx.actions.declare_directory(ctx.label.name)
    install = ctx.attr._install_archive[DefaultInfo]
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [
            ctx.file._node.path,
            ctx.file._publisher.path,
            ctx.file._install_archive.path,
            source_listing.path,
            generated_listing.path,
            ctx.bin_dir.path,
            output.path,
            ctx.attr.directory or ctx.label.package,
            str(len(ctx.files.overlays)),
        ] + [overlay.path for overlay in ctx.files.overlays] + ctx.attr.playwright_args,
        inputs = depset(
            listing + [ctx.file._node, ctx.file._publisher] + files + ctx.files.overlays,
            transitive = [install.default_runfiles.files, install.files],
        ),
        outputs = [output],
        env = dict(ctx.attr.env, PATH = "/usr/bin:/bin"),
        mnemonic = "PlaywrightTransformCache",
        progress_message = "Compiling the Playwright sources of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

e2e_transform_cache = rule(
    implementation = _e2e_transform_cache_impl,
    attrs = {
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the listing reads: the parts' declared files that are no build of the server or the web app.",
        ),
        "directory": attr.string(doc = "The directory, from the root, Playwright runs in; this package's when empty."),
        "env": attr.string_dict(doc = "The environment the parts' config reads to choose what it compiles."),
        "overlays": attr.label_list(
            allow_files = True,
            doc = "Directories whose contents go over the root, as the parts' `overlay` (bazel/bun/runner.sh --overlay).",
        ),
        "playwright_args": attr.string_list(
            mandatory = True,
            doc = "The arguments after `playwright test --list`: the parts' config, project and custom reporters.",
        ),
        "_build": attr.label(
            default = "//packages/dispatch:e2e/build-transform-cache.sh",
            allow_single_file = True,
            executable = True,
            cfg = "exec",
        ),
        "_install_archive": attr.label(default = "@bun_checkout//:install", allow_single_file = True),
        "_node": attr.label(default = "//bazel/tools:node", allow_single_file = True, cfg = "exec"),
        "_publisher": attr.label(default = "//bazel/tools:bun-checkout.sh", allow_single_file = True),
    },
    doc = "Playwright's compile cache of one project's runner, built in a copy of the declared files.",
)
