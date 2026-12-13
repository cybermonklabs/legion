"""Repositories for the declared test tools and the existing pinned Bun install."""

def _bun_checkout_impl(rctx):
    # @bun_deps already performs the frozen, script-free install. Its package.json
    # is the existing public binding; no projected manifest or second install is needed.
    root = rctx.path(rctx.attr.install).dirname
    rctx.watch_tree(root)
    workspaces = rctx.read(root.get_child("workspaces.txt")).splitlines()
    members = ["node_modules"]
    for workspace in workspaces:
        if root.get_child(workspace + "/node_modules").exists:
            members.append(workspace + "/node_modules")
    # An archive is a runfile of the actual install bytes, not a glob that follows
    # node_modules' workspace links recursively. bun-checkout.sh writes it in the one canonical
    # form that its publisher also verifies an existing install in.
    if rctx.which("tar") == None:
        fail("bun_checkout requires GNU tar")
    result = rctx.execute(
        ["bash", rctx.path(rctx.attr.tool), "archive", str(root), str(rctx.path("install.tar"))] + members,
        timeout = 180,
    )
    if result.return_code != 0:
        fail("bun_checkout: cannot archive the pinned install: " + result.stderr)
    digest = rctx.execute(["sha256sum", rctx.path("install.tar")])
    if digest.return_code != 0:
        fail("bun_checkout: cannot hash the pinned install: " + digest.stderr)
    rctx.file("install.sha256", digest.stdout.split(" ")[0] + "\n", executable = False)
    rctx.file("members.txt", "\n".join(members) + "\n", executable = False)
    rctx.file("workspaces.txt", "\n".join(workspaces) + "\n", executable = False)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])
exports_files(["install.tar"])
filegroup(
    name = "install",
    srcs = ["install.tar"],
    data = ["install.sha256", "members.txt", "workspaces.txt"],
)
""")

bun_checkout = repository_rule(
    implementation = _bun_checkout_impl,
    attrs = {
        "install": attr.label(default = "@bun_deps//:package.json", allow_single_file = True),
        "tool": attr.label(default = "//bazel/tools:bun-checkout.sh", allow_single_file = True),
    },
    doc = "The complete existing Bun install, with deterministic archive metadata.",
)

def _quint_tools_impl(rctx):
    # The installer resolves its manifest and fetcher relative to itself.
    inputs = {
        ".github/actions/install-model-tools/install.sh": rctx.attr.installer,
        ".github/ci-tools.yaml": rctx.attr.ci_tools,
        ".github/scripts/ci-tools.sh": rctx.attr.fetcher,
    }
    for path, label in inputs.items():
        rctx.file("_inputs/" + path, rctx.read(label), executable = False, legacy_utf8 = False)
    rctx.file("_tmp/.keep", "", executable = False)
    rctx.file("_home/.keep", "", executable = False)
    result = rctx.execute(
        ["bash", rctx.path("_inputs/.github/actions/install-model-tools/install.sh"), str(rctx.path("tools"))],
        timeout = 600,
        environment = {
            "HOME": str(rctx.path("_home")),
            "RUNNER_TEMP": str(rctx.path("_tmp")),
            "TMPDIR": str(rctx.path("_tmp")),
        },
    )
    if result.return_code != 0:
        fail("quint_tools: the pinned model tools installer failed:\n" + result.stdout + result.stderr)
    settings = dict([line.split("=", 1) for line in result.stdout.splitlines()])
    marker = "tools/quint-home/.bazel-quint-home"
    rctx.file(marker, "", executable = False)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])
filegroup(
    name = "quint",
    srcs = ["tools/quint-%s/quint"],
)
filegroup(
    name = "quint_home",
    srcs = [%s],
)
filegroup(
    name = "install",
    srcs = glob(["tools/**"]),
)
""" % (settings["QUINT_VERSION"], json.encode(marker)))
    for path in ["_inputs", "_tmp", "_home"]:
        rctx.delete(path)

quint_tools = repository_rule(
    implementation = _quint_tools_impl,
    attrs = {
        "ci_tools": attr.label(default = "//:.github/ci-tools.yaml", allow_single_file = True),
        "fetcher": attr.label(default = "//.github/scripts:ci-tools.sh", allow_single_file = True),
        "installer": attr.label(default = "//.github/actions/install-model-tools:install.sh", allow_single_file = True),
    },
    doc = "The pinned Quint CLI and complete Rust evaluator, installed by the native installer without Java.",
)

_POSTGRESQL_SERVER_BUILD = """package(default_visibility = ["//visibility:public"])
filegroup(
    name = "files",
    srcs = ["host-runtime.json"] + glob(["bin/**", "host/**", "runtime/**"]),
)
filegroup(
    name = "pg_config",
    srcs = ["bin/pg_config"],
    data = [":files"],
)
"""

def _postgresql_server_unavailable(rctx, slug, detail):
    # A host with no server keeps every target analysable. The test's pg_config then names a
    # bindir with no initdb, which ownServer reports as an unavailable server: it skips outside
    # CI and fails on GitHub Actions, as on such a host without Bazel.
    rctx.file("bin/pg_config", """#!/bin/sh
if [ "$1" = --bindir ]; then
  echo /postgresql_server-unavailable/{slug}
  exit 0
fi
echo 'postgresql_server: {slug}' >&2
exit 1
""".format(slug = slug), executable = True)
    rctx.file("host-runtime.json", json.encode({"unavailable": slug, "detail": detail}), executable = False)
    rctx.file("BUILD.bazel", _POSTGRESQL_SERVER_BUILD)

def _postgresql_server_impl(rctx):
    if rctx.os.name != "linux":
        _postgresql_server_unavailable(rctx, "not-a-linux-host", rctx.os.name)
        return
    pg_config = rctx.which("pg_config")
    if pg_config == None:
        # Watching each absent candidate refetches the repository once a server is installed.
        for directory in rctx.os.environ.get("PATH", "").split(":"):
            if directory.startswith("/"):
                rctx.watch(rctx.path(directory).get_child("pg_config"))
        _postgresql_server_unavailable(rctx, "no-pg_config-on-PATH", rctx.os.environ.get("PATH", ""))
        return
    runtime = rctx.path(rctx.attr._runtime)
    rctx.watch(runtime)
    rctx.watch(pg_config)
    rctx.watch(pg_config.realpath)
    result = rctx.execute(
        ["python3", "-B", runtime, pg_config],
        timeout = 120,
        environment = {"LC_ALL": "C", "LD_LIBRARY_PATH": ""},
    )
    if result.return_code != 0:
        # A pg_config without its server, as libpq-dev alone installs, is a host with no server.
        bindir = rctx.execute([pg_config, "--bindir"], timeout = 30, environment = {"LC_ALL": "C"})
        if bindir.return_code == 0 and bindir.stdout.strip().startswith("/"):
            for name in ("initdb", "postgres"):
                rctx.watch(rctx.path(bindir.stdout.strip()).get_child(name))
        _postgresql_server_unavailable(rctx, "no-server-beside-pg_config", result.stdout + result.stderr)
        return
    manifest = json.decode(result.stdout)
    for name, directory in manifest["directories"].items():
        root = rctx.path(directory)
        rctx.watch_tree(root)
        rctx.symlink(root, "host/" + name)

    # A distro pg_config launcher can select a newly installed server major.
    for directory in manifest["selection_roots"]:
        rctx.watch_tree(rctx.path(directory))
    for path in list(manifest["libraries"]) + list(manifest["support_files"]):
        source = rctx.path(path)
        rctx.watch(source)
        rctx.watch(source.realpath)
        rctx.symlink(source, "runtime" + path)
    cache = rctx.path("/etc/ld.so.cache")
    if cache.exists:
        rctx.watch(cache)
    rctx.symlink(pg_config, "bin/pg_config")
    rctx.file("host-runtime.json", result.stdout, executable = False)
    rctx.file("BUILD.bazel", _POSTGRESQL_SERVER_BUILD)

postgresql_server = repository_rule(
    implementation = _postgresql_server_impl,
    attrs = {
        "_runtime": attr.label(default = "//bazel/tools:postgresql-server.py", allow_single_file = True),
    },
    environ = ["PATH"],
    configure = True,
    local = True,
    doc = "The native pg_config selection, server files and resolved host-library digests, without starting a service.",
)
