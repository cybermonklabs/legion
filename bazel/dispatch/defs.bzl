"""The build of one Dispatch release, which the two-build tests run beside this tree.

dispatch_build: the directory packages/envoy/scripts/build-dispatch-build.sh writes for one
  source, as the target's one output: the server, its web app, its `dispatch` command, the test
  data the two-build tests read and COMMIT. Its one action runs that script with the Go SDK and the
  Bun that Bazel fetched for this tree, over one of two sources:
  - archive and pin: a release, GitHub's archive of the commit the pin file names
    (@<repository>//:source.tar.gz of dispatch_release_source, repositories.bzl), stamped with
    that commit;
  - srcs and stamp: this tree, from the files of it srcs names (each a source file of this
    repository, at its own path), stamped with stamp. A Bun package's filegroups hold its
    manifest's fields too (package_fields.json, bun_manifest_fields of bazel/bun/defs.bzl), a file
    generated from a manifest the build's srcs hold whole (//:bun_frozen_install_inputs), so the
    copy leaves each such file out.
  The action reads nothing of the checkout but its inputs, and its output is a function of them:
  the script builds with GOTOOLCHAIN=local, -trimpath, -buildvcs=false and CGO_ENABLED=0, and its
  stamp is the pin's commit or stamp. It downloads the source's Go modules and Bun packages, which
  its lock files pin, so it is tagged requires-network, and it runs outside the sandbox
  (no-sandbox), as the script's installs need a writable HOME and caches. It reads them from the
  Go module cache and Bun's install cache that .bazelrc's ci configuration names
  (--action_env), which .github/workflows/ci-caches.yaml fills on main for each pinned release.
  The Go SDK's files it holds are the go command, the SDK's tools and its standard library's
  sources and headers, which rules_go's toolchain names; the go command's digest decides the
  SDK's version. The action also holds the target's marker of @cache_fetch_drill
  (bazel/fetch/defs.bzl), so the outage drill's forced run executes it again.
"""

load("//bazel/fetch:defs.bzl", "fetch_marker")

def _is_hex(text, length):
    return len(text) == length and all([c in "0123456789abcdef" for c in text.elems()])

def _dispatch_build_impl(ctx):
    out = ctx.actions.declare_directory(ctx.label.name)
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    args = ctx.actions.args()
    if ctx.attr.archive and not ctx.attr.srcs:
        if not ctx.file.pin or ctx.attr.stamp:
            fail("%s: a release build takes archive and pin, and no stamp" % ctx.label)
        sources = [ctx.file.archive]
        commit_file = ctx.file.pin
        args.add("--archive", ctx.file.archive)
    elif ctx.attr.srcs and not ctx.attr.archive:
        if ctx.file.pin or not _is_hex(ctx.attr.stamp, 40):
            fail("%s: a build of this tree takes srcs and a stamp of 40 lower-case hex, and no pin" % ctx.label)
        sources = []
        for file in ctx.files.srcs:
            if not file.is_source and not file.owner.workspace_name and file.basename == "package_fields.json":
                continue
            if not file.is_source or file.owner.workspace_name:
                fail("%s: %s is no source file of this repository, and srcs copies each file to its own path in this tree" % (ctx.label, file.path))
            sources.append(file)
        listing = ctx.actions.declare_file(ctx.label.name + ".files")
        ctx.actions.write(listing, "".join([file.path + "\n" for file in sources]))
        commit_file = ctx.actions.declare_file(ctx.label.name + ".commit")
        ctx.actions.write(commit_file, ctx.attr.stamp + "\n")
        sources = sources + [listing]
        args.add("--files", listing)
    else:
        fail("%s: takes either archive (a release) or srcs (this tree), and exactly one" % ctx.label)
    args.add("--commit-file", commit_file)
    args.add("--go", sdk.go)
    args.add("--bun", ctx.file._bun)
    args.add("--out", out.path)
    ctx.actions.run(
        executable = ctx.executable._script,
        arguments = [args],
        inputs = depset(
            sources + [commit_file, ctx.file._bun, sdk.go, sdk.root_file] + ctx.files.fetch_markers,
            transitive = [sdk.srcs, sdk.headers, sdk.tools],
        ),
        outputs = [out],
        mnemonic = "DispatchBuild",
        progress_message = "Building the Dispatch build %{label}",
        execution_requirements = {
            "no-sandbox": "1",
            "requires-network": "1",
        },
        # The action's PATH (tar, gzip, cp, git-free coreutils) and any cache location an
        # --action_env names (GOMODCACHE, GOCACHE, BUN_INSTALL_CACHE_DIR, GOPROXY).
        use_default_shell_env = True,
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

def dispatch_build(name, **kwargs):
    """One Dispatch build (_dispatch_build), holding its fetch marker where bazel/fetch/targets.json lists it.

    Args:
      name: the target's name.
      **kwargs: the rule's attributes.
    """
    _dispatch_build(name = name, fetch_markers = fetch_marker(name), **kwargs)

_dispatch_build = rule(
    implementation = _dispatch_build_impl,
    attrs = {
        "archive": attr.label(
            allow_single_file = [".tar.gz"],
            doc = "A release: GitHub's archive of its commit, @<repository>//:source.tar.gz.",
        ),
        "pin": attr.label(
            allow_single_file = True,
            doc = "With archive: the pin file whose first line is the commit the build is stamped with.",
        ),
        "srcs": attr.label_list(
            allow_files = True,
            doc = "This tree: every file of it the build reads, each copied to its own path.",
        ),
        "stamp": attr.string(
            doc = "With srcs: the 40 lower-case hex the build of this tree is stamped with.",
        ),
        "fetch_markers": attr.label_list(
            allow_files = True,
            doc = "The target's marker of @cache_fetch_drill, which dispatch_build gives it: an input of the action.",
        ),
        "_bun": attr.label(
            default = "@bun//:bun",
            allow_single_file = True,
            cfg = "exec",
        ),
        "_script": attr.label(
            default = "//packages/envoy/scripts:build-dispatch-build.sh",
            allow_single_file = True,
            executable = True,
            cfg = "exec",
        ),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "One Dispatch build: build-dispatch-build.sh's directory for a release's archive or for this tree's files.",
)
