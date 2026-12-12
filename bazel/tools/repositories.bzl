"""Repositories of declared test tools: the existing pinned Bun install as a single runfile,
preserving its links, and the Go module closure of go.work in GOPROXY file layout."""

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

def _copy(rctx, source, destination):
    """Copies a file the closure depends on, byte for byte, and watches it, present or not."""
    rctx.watch(source)
    if source.exists:
        rctx.file(destination, rctx.read(source), executable = False, legacy_utf8 = False)

def _go_json_stream(stdout):
    """Decodes the stream of indented JSON objects a go command's -json prints."""
    objects = []
    chunk = []
    for line in stdout.splitlines():
        chunk.append(line)
        # A nested object closes indented, so only a top-level object closes at column 0.
        if line == "}":
            objects.append(json.decode("\n".join(chunk)))
            chunk = []
    if "".join(chunk).strip():
        fail("go_module_proxy: go printed an unterminated JSON object: " + "\n".join(chunk))
    return objects

def _go_download(rctx, go, environment, directory, what, arguments = []):
    """Runs go mod download -json in directory and returns its modules, failing on any error."""
    result = rctx.execute(
        [go, "mod", "download", "-json"] + arguments,
        environment = environment,
        timeout = 1800,
        working_directory = str(directory),
    )
    downloads = _go_json_stream(result.stdout)
    failures = ["%s@%s: %s" % (d.get("Path"), d.get("Version"), d["Error"]) for d in downloads if d.get("Error")]
    if failures:
        fail("go_module_proxy: cannot download these modules of %s:\n%s" % (what, "\n".join(failures)))
    if result.return_code != 0:
        fail("go_module_proxy: go mod download for %s failed: %s" % (what, result.stderr))
    return downloads

def _unescape(escaped):
    """The module path or version that the module cache's escaped form names: !x stands for X."""
    parts = escaped.split("!")
    return parts[0] + "".join([part[:1].upper() + part[1:] for part in parts[1:]])

def _go_module_proxy_impl(rctx):
    go = rctx.path(rctx.attr.go_sdk).dirname.get_child("bin", "go")
    if not go.exists:
        fail("go_module_proxy: no bin/go beside %s" % rctx.attr.go_sdk)
    go_work = rctx.path(rctx.attr.go_work)
    root = go_work.dirname
    skeleton = rctx.path("skeleton")
    environment = {
        # The fetch neither reads nor writes the caller's build cache.
        "GOCACHE": str(rctx.path("gocache")),
        "GOFLAGS": "-modcacherw",
        "GOMODCACHE": str(rctx.path("modcache")),
        # Every zip and go.mod is checked against go.sum or the checksum database, so the bytes do
        # not depend on the proxy that serves them; getenv refetches when the environment names
        # another proxy.
        "GOPROXY": rctx.getenv("GOPROXY") or "https://proxy.golang.org",
        # An inherited GOROOT, another Go's tree, must not redirect the go.work SDK's go.
        "GOROOT": str(go.dirname.dirname),
        "GOTOOLCHAIN": "local",
        "GOWORK": str(skeleton.get_child("go.work")),
    }
    standalone = dict(environment, GOWORK = "off")

    # The module graph needs only go.work, go.work.sum and each module's go.mod and go.sum, so a
    # source change does not fetch the closure again.
    _copy(rctx, go_work, "skeleton/go.work")
    _copy(rctx, root.get_child("go.work.sum"), "skeleton/go.work.sum")
    listing = rctx.execute([go, "work", "edit", "-json"], environment = environment)
    if listing.return_code != 0:
        fail("go_module_proxy: cannot read go.work: " + listing.stderr)
    directories = []
    for use in json.decode(listing.stdout).get("Use") or []:
        directory = use["DiskPath"]
        directory = "" if directory == "." else directory.removeprefix("./")
        if directory.startswith("/") or directory == ".." or directory.startswith("../"):
            fail("go_module_proxy: go.work uses %s, outside its directory" % use["DiskPath"])
        directories.append(directory)
        for name in ["go.mod", "go.sum"]:
            _copy(rctx, root.get_child(directory, name), "skeleton/%s/%s" % (directory, name) if directory else "skeleton/" + name)

    rctx.report_progress("Downloading the Go modules of go.work")
    downloads = _go_download(rctx, go, environment, skeleton, "go.work")

    # A target that loads one module with GOWORK=off reads that module's own build list, whose
    # versions can differ from the workspace's. A replace to another module of go.work finds that
    # module's go.mod in the skeleton.
    for directory in directories:
        downloads += _go_download(rctx, go, standalone, skeleton.get_child(directory), "%s with GOWORK=off" % (directory or "."))

    # go install pkg@version resolves and downloads every module its build needs; -n then prints
    # the build's commands instead of running them, so nothing compiles here. These modules are
    # in no go.sum, so the checksum database checks them.
    for tool in rctx.attr.tools:
        rctx.report_progress("Downloading the Go modules of " + tool)
        result = rctx.execute(
            [go, "install", "-n", tool],
            environment = dict(standalone, GOBIN = str(rctx.path("gobin"))),
            timeout = 1800,
            working_directory = "toolwork",
        )
        if result.return_code != 0:
            fail("go_module_proxy: cannot resolve the build of %s: %s" % (tool, result.stderr))

    # modules.json lists every module whose zip the cache holds. A zip no download above listed
    # is a tool's module, and go mod download of it reads the cache.
    modules = {"%s@%s" % (d["Path"], d["Version"]): d for d in downloads}
    zips = rctx.execute(["find", ".", "-name", "*.zip"], working_directory = "modcache/cache/download")
    if zips.return_code != 0:
        fail("go_module_proxy: cannot list the downloaded modules: " + zips.stderr)
    unlisted = []
    for line in zips.stdout.splitlines():
        path, _, version = line.removeprefix("./").removesuffix(".zip").partition("/@v/")
        module = "%s@%s" % (_unescape(path), _unescape(version))
        if module not in modules:
            unlisted.append(module)
    if unlisted:
        for d in _go_download(rctx, go, standalone, rctx.path("toolwork"), "the tools", sorted(unlisted)):
            modules["%s@%s" % (d["Path"], d["Version"])] = d

    # The download cache is already a GOPROXY file:// root. The extracted trees and the checksum
    # database's tiles are not: a test's go extracts the zips into a cache of its own.
    rctx.rename("modcache/cache/download", "proxy")
    for scratch in ["modcache", "proxy/sumdb", "skeleton", "toolwork", "gobin", "gocache"]:
        rctx.delete(scratch)

    # Two kinds of bytes there differ between two fetches of the same go.sum: the lock files the
    # go command took while it downloaded, and the Origin of each .info, which records whether
    # proxy.golang.org or a direct fetch from the module's repository served it. A go command
    # reads only the Version and Time of an .info from a proxy, so the repository keeps those and
    # no lock, and one go.sum gives the same proxy/ on every machine. list, .mod, .zip and .ziphash
    # are kept as the go command wrote them.
    locks = rctx.execute(["find", "proxy", "-type", "f", "-name", "*.lock", "-delete"])
    if locks.return_code != 0:
        fail("go_module_proxy: cannot delete the download cache's lock files: " + locks.stderr)
    infos = rctx.execute(["find", "proxy", "-type", "f", "-name", "*.info"])
    if infos.return_code != 0:
        fail("go_module_proxy: cannot list the download cache's .info files: " + infos.stderr)
    for info in infos.stdout.splitlines():
        decoded = json.decode(rctx.read(info), default = None)
        if type(decoded) != "dict" or type(decoded.get("Version")) != "string":
            fail("go_module_proxy: %s holds no JSON object with a Version" % info)
        kept = {field: decoded[field] for field in ["Version", "Time"] if field in decoded}
        rctx.file(info, json.encode(kept), executable = False)

    listed = [
        {"Path": d["Path"], "Version": d["Version"], "Sum": d["Sum"], "GoModSum": d["GoModSum"]}
        for _, d in sorted(modules.items())
    ]
    rctx.file("modules.json", json.encode_indent(listed) + "\n", executable = False)
    rctx.file("proxy.root", "proxy/ beside this file is a GOPROXY file:// root.\n", executable = False)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])
exports_files(["modules.json", "proxy.root"])
filegroup(
    name = "proxy",
    srcs = ["proxy.root"] + glob(["proxy/**"]),
)
""")

go_module_proxy = repository_rule(
    implementation = _go_module_proxy_impl,
    attrs = {
        # rules_go's host-compatible SDK, the one go.work's go line selects: its ROOT file.
        "go_sdk": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("ROOT"), allow_single_file = True),
        "go_work": attr.label(default = "//:go.work", allow_single_file = True),
        "tools": attr.string_list(doc = "Main packages, as pkg@version, that a test installs with go install and GOWORK=off."),
    },
    doc = "Every module that go.work's modules, in the workspace and alone, and the tools download, as a GOPROXY file:// root.",
)
