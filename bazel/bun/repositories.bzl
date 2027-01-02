"""The repository rules of the Bun targets.

bun_toolchain: the Bun binary for the host, of the version .bun-version pins, held to the digest
  of its row of .github/ci-tools.yaml, as .github/actions/setup-bun holds the Bun a CI job runs.
bun_install: the node_modules of a project, from `bun install --frozen-lockfile --ignore-scripts`
  over the bun.lock and package.json of the manifest's directory, every workspace manifest it
  lists, each file: tarball a manifest installs, and each patch its patchedDependencies names:
  the whole workspace at the root, or a project of its own, such as the worker image's CodeGraph
  plugin or CLI. Bun leaves out an optional package that it could not download and still exits 0,
  so an install that lacks one for this machine fails. After installation, missing bins of
  resolved dependencies in isolated-store dependency cycles are finalized without changing
  existing links. Each run writes a new install.id: the tree changes only when this rule runs, so
  a rule that reads the tree watches that file.
"""

load("//bazel:ci_tools.bzl", "ci_tools_row")

_BUN_ARCH = {
    "aarch64": "aarch64",
    "amd64": "x64",
    "arm64": "aarch64",
    "x86_64": "x64",
}

_NPM_ARCH = {
    "aarch64": "arm64",
    "amd64": "x64",
    "arm64": "arm64",
    "x86_64": "x64",
}

def _bun_toolchain_impl(rctx):
    version = rctx.read(rctx.attr.version_file).strip()
    arch = _BUN_ARCH.get(rctx.os.arch)
    if rctx.os.name != "linux" or not arch:
        fail("bun_toolchain: no Bun row of .github/ci-tools.yaml is for %s on %s" % (rctx.os.name, rctx.os.arch))
    name = "bun-linux-" + arch
    row = ci_tools_row(rctx.read(rctx.attr.ci_tools), name)
    if not row or not row.get("digest") or not row.get("npm_package") or not row.get("npm_member"):
        fail("bun_toolchain: .github/ci-tools.yaml has no row %s with a digest, an npm_package and an npm_member" % name)
    if row.get("version") != version:
        fail("bun_toolchain: the row %s of .github/ci-tools.yaml is Bun %s, and .bun-version pins %s" % (name, row.get("version"), version))
    digest = row["digest"]

    cached = rctx.download(
        url = "file:///nonexistent/bun-%s" % digest,
        output = "bun",
        sha256 = digest,
        executable = True,
        allow_fail = True,
    )
    if cached.success:
        _export_bun(rctx)
        return

    package = row["npm_package"]
    sources = [
        struct(
            url = "https://github.com/oven-sh/bun/releases/download/bun-v%s/%s.zip" % (version, name),
            member = name + "/bun",
        ),
        struct(
            url = "https://registry.npmjs.org/%s/-/%s-%s.tgz" % (package, package.split("/")[-1], version),
            member = row["npm_member"],
        ),
    ]
    failures = []
    for source in sources:
        fetched = rctx.download_and_extract(url = source.url, output = "archive", allow_fail = True)
        if not fetched.success:
            failures.append(source.url)
            rctx.delete("archive")
            continue
        held = rctx.download(
            url = "file://%s" % rctx.path("archive/" + source.member),
            output = "bun",
            sha256 = digest,
            executable = True,
            allow_fail = True,
        )
        rctx.delete("archive")
        if not held.success:
            fail("bun_toolchain: %s holds no %s whose sha256 is %s, the digest of the row %s of .github/ci-tools.yaml" % (source.url, source.member, digest, name))
        _export_bun(rctx)
        return
    fail("bun_toolchain: neither source of the row %s could be downloaded: %s" % (name, ", ".join(failures)))

def _export_bun(rctx):
    rctx.symlink("bun", "bunx")
    rctx.file("BUILD.bazel", _TOOLCHAIN_BUILD)

_TOOLCHAIN_BUILD = """exports_files(["bun", "bunx"], visibility = ["//visibility:public"])
"""

bun_toolchain = repository_rule(
    implementation = _bun_toolchain_impl,
    attrs = {
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The tool manifest whose bun rows hold the binary's digest."),
        "version_file": attr.label(allow_single_file = True, mandatory = True, doc = "The file that pins the Bun version: //:.bun-version."),
    },
    doc = "The Bun binary for the host, at .bun-version's release and its .github/ci-tools.yaml digest.",
)

def _copy(rctx, base, path, prefix):
    rctx.file(prefix + path, rctx.read(base.get_child(path)), executable = False, legacy_utf8 = False)

def bun_install_inputs(rctx, base):
    """The paths below base of the install's manifests, lockfile, file dependencies and the patches it names, and its workspaces."""
    manifest = json.decode(rctx.read(base.get_child("package.json")))
    inputs = ["bun.lock", "package.json"]
    workspaces = manifest.get("workspaces", [])
    for workspace in workspaces:
        path = workspace + "/package.json"
        inputs.append(path)
        for field in ["dependencies", "devDependencies", "optionalDependencies"]:
            for spec in json.decode(rctx.read(base.get_child(path))).get(field, {}).values():
                if spec.startswith("file:"):
                    inputs.append(_normalize(workspace + "/" + spec[len("file:"):]))

    # Bun applies only the patches that patchedDependencies names, so only those files are
    # inputs, and reading each one watches it. Watching the patches directory instead fails the
    # build in Bazel 8.9.0 once a checkout deletes that directory (bazelbuild/bazel#30883, fixed
    # in Bazel 9.3.0 only).
    for patch in manifest.get("patchedDependencies", {}).values():
        inputs.append(_normalize(patch))
    return inputs, workspaces

def copy_bun_install_inputs(rctx, package_json, prefix = ""):
    """Copy the install's inputs, and answer its workspaces."""
    base = rctx.path(package_json).dirname
    inputs, workspaces = bun_install_inputs(rctx, base)
    for path in inputs:
        _copy(rctx, base, path, prefix)
    return workspaces

def _bun_install_impl(rctx):
    workspaces = copy_bun_install_inputs(rctx, rctx.attr.package_json)
    rctx.watch(rctx.attr.bun)
    rctx.watch(rctx.attr._cyclic_bin_finalizer)
    rctx.watch(rctx.attr._optional_check)

    shared_cache = rctx.getenv("BUN_INSTALL_CACHE_DIR")
    home = rctx.path(".home")
    environment = {
        "BUN_INSTALL_CACHE_DIR": shared_cache or str(rctx.path(".bun-cache")),
        "DO_NOT_TRACK": "1",
        "HOME": str(home),
    }
    result = rctx.execute(
        [rctx.path(rctx.attr.bun), "install", "--frozen-lockfile", "--ignore-scripts"],
        timeout = 1800,
        quiet = False,
        environment = environment,
    )
    if result.return_code != 0:
        fail("bun install failed:\n" + result.stdout + result.stderr)

    result = rctx.execute(
        [rctx.path(rctx.attr.bun), rctx.path(rctx.attr._optional_check), str(rctx.path("."))],
        timeout = 180,
        quiet = False,
        environment = environment,
    )
    if result.return_code != 0:
        fail("bun install left out an optional package:\n" + result.stdout + result.stderr)

    result = rctx.execute(
        [rctx.path(rctx.attr.bun), rctx.path(rctx.attr._cyclic_bin_finalizer), str(rctx.path("."))],
        timeout = 180,
        quiet = False,
        environment = environment,
    )
    if result.return_code != 0:
        fail("bun cyclic-bin finalization failed:\n" + result.stdout + result.stderr)
    if not shared_cache:
        rctx.delete(".bun-cache")
    rctx.delete(home)

    rctx.file("workspaces.txt", "".join([workspace + "\n" for workspace in workspaces]))
    rctx.file("install.id", rctx.read("/proc/sys/kernel/random/uuid", watch = "no"), executable = False)
    exported = ["package.json", "workspaces.txt"]
    for file in rctx.attr.export_files:
        if not rctx.path(file).exists:
            parent = rctx.attr.resolve_from.get(file, "")
            if not parent:
                fail("pinned Bun install is missing " + file)

            parts = file.split("/")
            if len(parts) < 3 or parts[0] != "node_modules":
                fail("resolve_from entry must be a node_modules path: " + file)
            mod = "/".join(parts[1:])
            resolve = rctx.execute(
                [
                    rctx.path(rctx.attr.bun),
                    "-e",
                    "const p=require('path');" +
                    "const ctx=p.dirname(require.resolve('" + parent + "/package.json'));" +
                    "console.log(require.resolve('" + mod + "',{paths:[ctx]}))",
                ],
                timeout = 30,
                quiet = False,
                environment = environment,
            )
            resolved = resolve.stdout.strip()
            if resolve.return_code != 0 or not resolved:
                fail(
                    "pinned Bun install is missing " + file +
                    " (resolved from " + parent + "):\n" +
                    resolve.stdout + resolve.stderr,
                )
            dest = rctx.path(file)
            rctx.execute(["mkdir", "-p", str(dest.dirname)])
            cp = rctx.execute(["cp", "-L", resolved, str(dest)])
            if cp.return_code != 0:
                fail(
                    "failed to stage " + file + " from " + resolved + ":\n" +
                    cp.stdout + cp.stderr,
                )
        exported.append(file)
    npm_arch = _NPM_ARCH.get(rctx.os.arch, "")
    for name, template in rctx.attr.platform_binary.items():
        if not npm_arch:
            fail("bun_install: no npm arch mapping for %s; cannot resolve platform_binary %s" % (rctx.os.arch, name))
        source_path = template.replace("{arch}", npm_arch)
        source = rctx.path(source_path)
        if not source.exists:
            parent = rctx.attr.resolve_from.get(template, rctx.attr.resolve_from.get(source_path, ""))
            if not parent:
                fail((
                    "bun_install: platform binary %s not found at %s (template %s, arch %s) " +
                    "and no resolve_from entry for it"
                ) % (name, source, template, npm_arch))
            parts = source_path.split("/")
            if len(parts) < 3 or parts[0] != "node_modules":
                fail("resolve_from entry must be a node_modules path: " + source_path)
            mod = "/".join(parts[1:])
            resolve = rctx.execute(
                [
                    rctx.path(rctx.attr.bun),
                    "-e",
                    "const p=require('path');" +
                    "const ctx=p.dirname(require.resolve('" + parent + "/package.json'));" +
                    "console.log(require.resolve('" + mod + "',{paths:[ctx]}))",
                ],
                timeout = 30,
                quiet = False,
                environment = environment,
            )
            resolved = resolve.stdout.strip()
            if resolve.return_code != 0 or not resolved:
                fail((
                    "bun_install: platform binary %s not found at %s " +
                    "(resolved from %s):\n%s%s"
                ) % (name, source_path, parent, resolve.stdout, resolve.stderr))
            source = rctx.path(resolved)
        cp = rctx.execute(["cp", "-L", str(source), name])
        if cp.return_code != 0:
            fail("bun_install: failed to stage platform binary %s from %s:\n%s%s" % (name, source, cp.stdout, cp.stderr))
        rctx.execute(["chmod", "+x", name])
        exported.append(name)
    rctx.file(
        "BUILD.bazel",
        'exports_files(%s, visibility = ["//visibility:public"])\n' % repr(exported),
    )

def _normalize(path):
    parts = []
    for part in path.split("/"):
        if part == "..":
            parts.pop()
        elif part and part != ".":
            parts.append(part)
    return "/".join(parts)

bun_install = repository_rule(
    implementation = _bun_install_impl,
    attrs = {
        "bun": attr.label(allow_single_file = True, mandatory = True, doc = "The Bun binary: @bun//:bun."),
        "export_files": attr.string_list(doc = "Specific installed files that a separate Bazel action reads."),
        "package_json": attr.label(allow_single_file = True, mandatory = True, doc = "The project's manifest: //:package.json for the workspace."),
        "platform_binary": attr.string_dict(
            doc = "Map from a stable output name to a node_modules path template with {arch}.  " +
                  "The rule substitutes the host's npm arch (x64, arm64) and copies the binary " +
                  "to the output name, so downstream rules reference one label on every platform.",
        ),
        "resolve_from": attr.string_dict(
            doc = "Map from an export_files entry to the npm package that owns it.  " +
                  "When the file is not at the top level (Bun workspace layout), " +
                  "the rule resolves it through the named package and copies it in.",
        ),
        "_cyclic_bin_finalizer": attr.label(default = "//bazel/bun:finalize-cyclic-bins.mjs", allow_single_file = True),
        "_optional_check": attr.label(default = "//bazel/bun:check-optional-packages.mjs", allow_single_file = True),
    },
    environ = ["BUN_INSTALL_CACHE_DIR"],
    doc = "A project's frozen, script-free install, with missing cyclic dependency bins finalized.",
)
