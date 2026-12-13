"""Declare pinned dependency bytes for opt-in native test tools."""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")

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

def _go_workspace_proxy_impl(rctx):
    # This is the same host-compatible SDK label Gazelle consumes. ROOT is a
    # source file in that package; host_compatible_root_file is a filegroup.
    sdk = rctx.path(rctx.attr.go_root).dirname
    go = sdk.get_child("bin/go")
    rctx.watch(go)
    helper = rctx.path(rctx.attr._materializer)
    rctx.watch(helper)
    python = rctx.which("python3")
    if python == None:
        fail("go_workspace_proxy requires python3")
    workspace = rctx.path(rctx.attr.go_work).dirname
    command = [python, helper, "inputs", "--go", go, "--workspace", workspace]
    inputs = rctx.execute(command, timeout = 30)
    if inputs.return_code != 0:
        fail("go_workspace_proxy: cannot read workspace members: " + inputs.stderr)
    for name in json.decode(inputs.stdout):
        # Include absent go.sum files: adding one must invalidate this repository.
        rctx.watch(workspace.get_child(name))
    result = rctx.execute(
        [python, helper, "materialize", "--go", go, "--workspace", workspace, "--output", rctx.path("proxy"), "--goproxy", rctx.attr.goproxy],
        timeout = 1800,
    )
    if result.return_code != 0:
        fail("go_workspace_proxy: cannot materialize verified module files: " + result.stderr)
    prefix = "STALL_DIAGNOSTIC "
    records = [line[len(prefix):] for line in result.stderr[-4096:].splitlines() if line.startswith(prefix) and len(line) <= 2048]
    fields = ["schema", "diagnostic", "kind", "elapsed_ns", "download_verify_extract_ns", "info_files", "mod_files", "zip_files", "protocol_bytes"]
    if len(records) == 1:
        record = json.decode(records[0], default = None)
        if type(record) == "dict" and sorted(record.keys()) == sorted(fields) and record["schema"] == 1 and type(record["diagnostic"]) == "bool" and record["diagnostic"] == True and record["kind"] == "offline-proxy-materialization" and all([type(record[field]) == "int" and record[field] >= 0 and record[field] <= 9007199254740991 for field in fields if field not in ["diagnostic", "kind"]]):
            print(prefix + json.encode({field: record[field] for field in fields}))
        else:
            print(prefix + '{"schema":1,"diagnostic":true,"kind":"offline-proxy-observation","observation":"invalid"}')
    else:
        print(prefix + '{"schema":1,"diagnostic":true,"kind":"offline-proxy-observation","observation":"missing-or-truncated"}')
    # ROOT is only the directory anchor. The actual protocol bytes are all
    # declared runfiles, not a directory proxy represented by a go.mod marker.
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])
exports_files(["proxy/ROOT"])
filegroup(
    name = "proxy",
    srcs = ["proxy/ROOT"],
    data = glob(["proxy/**"], exclude = ["proxy/ROOT"], allow_empty = True),
)
""")

go_workspace_proxy = repository_rule(
    implementation = _go_workspace_proxy_impl,
    attrs = {
        "go_root": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("ROOT"), allow_single_file = True),
        "go_work": attr.label(default = "//:go.work", allow_single_file = True),
        "goproxy": attr.string(default = "https://proxy.golang.org"),
        "_materializer": attr.label(default = "//bazel/tools:go_workspace_proxy.py", allow_single_file = True),
    },
    doc = "The go.work graph as a committed-sum-verified native Go file proxy.",
)

def _omp_release_impl(rctx):
    archive = rctx.getenv("LEGION_OMP_RELEASE_ARCHIVE")
    if not archive:
        fail("omp_release requires LEGION_OMP_RELEASE_ARCHIVE from install-omp with retain-archive: 'true' or archive-only: 'true'")
    rctx.watch(rctx.path(archive))
    for label in [rctx.attr.pin, rctx.attr.dockerfile, rctx.attr._materializer]:
        rctx.watch(rctx.path(label))
    python = rctx.which("python3")
    if python == None:
        fail("omp_release requires python3")
    result = rctx.execute(
        [
            python,
            rctx.path(rctx.attr._materializer),
            "--archive",
            archive,
            "--pin",
            rctx.path(rctx.attr.pin),
            "--dockerfile",
            rctx.path(rctx.attr.dockerfile),
            "--output",
            rctx.path("releases"),
        ],
        timeout = 120,
    )
    if result.return_code != 0:
        fail("omp_release: cannot declare the retained archive: " + result.stderr)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])
exports_files(["releases/ROOT"])
filegroup(
    name = "releases",
    srcs = ["releases/ROOT"],
    data = glob(["releases/**"], exclude = ["releases/ROOT"]),
)
""")

omp_release = repository_rule(
    implementation = _omp_release_impl,
    attrs = {
        "pin": attr.label(default = "//:.omp-pin", allow_single_file = True),
        "dockerfile": attr.label(default = "//packages/daemon:docker/worker.Dockerfile", allow_single_file = True),
        "_materializer": attr.label(default = "//bazel/tools:omp_release.py", allow_single_file = True),
    },
    doc = "Original install-omp archive bytes in the rig's file-release layout, verified against the existing pin.",
)
