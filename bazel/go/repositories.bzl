"""Frozen module files for native Go commands, acquired only in repository preparation.

The workspace supplies its own manifest inventory through `go work edit -json`.
Actions hold that same inventory through //:go_work, not a second module list.
Go checks downloads against the committed sums, and `go mod verify` checks the
extracted trees before they are exported as gomodcache.tar.gz.

The standard Bazel repository-contents cache stores this non-local repository.
A matching contents-cache hit needs no Go acquisition or upstream access.
The ordinary repository download cache alone does not store Go's downloads.
"""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")

def _run(rctx, environment, arguments, directory = "", quiet = True):
    # repository_ctx.execute otherwise inherits the invoking process's environment.
    return rctx.execute(
        arguments,
        environment = {name: None for name in rctx.os.environ} | environment,
        working_directory = directory,
        timeout = 1200,
        quiet = quiet,
    )

def _checked(rctx, environment, arguments, directory = ""):
    result = _run(rctx, environment, arguments, directory)
    if result.return_code:
        fail("frozen Go preparation: %s exited %d\n%s%s" % (arguments, result.return_code, result.stdout, result.stderr))
    return result.stdout

def _inside(path):
    """Keep go.work uses and local replacements inside the declared workspace."""
    if path.startswith("/"):
        fail("frozen Go preparation: local module path must be workspace-relative: " + path)
    parts = []
    for part in path.split("/"):
        if part == "..":
            if not parts:
                fail("frozen Go preparation: local module path escapes the workspace: " + path)
            parts.pop()
        elif part and part != ".":
            parts.append(part)
    return "/".join(parts) or "."

def _copy(rctx, root, path, originals):
    if path not in originals:
        originals[path] = rctx.read(root.get_child(path))
        rctx.file("_scratch/workspace/" + path, originals[path], executable = False)

def _unchanged(rctx, originals):
    for path, before in originals.items():
        after = rctx.path("_scratch/workspace/" + path)
        if not after.exists or rctx.read(after) != before:
            fail("frozen Go preparation: Go changed %s; update and commit that file before preparing modules" % path)

def _local_replacements(manifest, directory):
    return [
        _inside(directory + "/" + replacement["New"]["Path"])
        for replacement in manifest.get("Replace", []) or []
        if not replacement["New"].get("Version")
    ]

def _prepare_context(rctx, environment, go, directory, work, originals):
    environment = environment | {"GOWORK": work}
    # Acquire explicit main-module requirements standalone, but the full graph in workspace mode.
    download = ["mod", "download"] + ([] if work == "off" else ["all"])
    for command in [download, ["mod", "verify"]]:
        rctx.report_progress("Preparing Go modules: %s (%s)" % (directory, "workspace" if work != "off" else "standalone"))
        result = _run(rctx, environment, [str(go), "-C", directory] + command, quiet = False)
        # Check even after a failed download: no successful preparation may hide a sum edit.
        _unchanged(rctx, originals)
        if result.return_code:
            fail("frozen Go preparation: go %s in %s exited %d\n%s%s" % (" ".join(command), directory, result.return_code, result.stdout, result.stderr))

def _go_modules_impl(rctx):
    root = rctx.path(rctx.attr.go_work).dirname
    sdk = rctx.path(rctx.attr.sdk_root).dirname
    rctx.watch_tree(sdk)
    go = sdk.get_child("bin/go")

    runtime_manifest = rctx.path(rctx.attr.runtime_manifest)
    runtime = json.decode(rctx.read(rctx.attr.runtime_manifest))
    runtime_root = runtime_manifest.dirname
    # The cache key includes configured executable/library bytes and platform identity.
    for relative in runtime["files"]:
        path = runtime_root.get_child(relative)
        rctx.watch(path)
        rctx.watch(path.realpath)
    runtime_bin = runtime_root.get_child(runtime["programs"]["sh"]).dirname
    runtime_lib = runtime_root.get_child(runtime["library_root"]).dirname
    environment = {
        "PATH": str(runtime_bin),
        "LD_LIBRARY_PATH": str(runtime_lib),
        "LANG": "C",
        "LC_ALL": "C",
        "TZ": "UTC",
        "HOME": str(rctx.path("_scratch/home")),
        "TMPDIR": str(rctx.path("_scratch/tmp")),
        "GOTMPDIR": str(rctx.path("_scratch/tmp")),
        "GOPATH": str(rctx.path("_scratch/gopath")),
        "GOCACHE": str(rctx.path("_scratch/gocache")),
        "GOMODCACHE": str(rctx.path("gomodcache")),
        "GOROOT": str(sdk),
        "GOENV": "off",
        "GOFLAGS": "",
        "GOTOOLCHAIN": "local",
        "GOTELEMETRY": "off",
        "GOMAXPROCS": "2",
        "GOWORK": "off",
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_CONFIG_GLOBAL": "/dev/null",
        "GIT_TERMINAL_PROMPT": "0",
        "COPYFILE_DISABLE": "1",
    }
    rctx.file("_scratch/home/.keep", "", executable = False)
    rctx.file("_scratch/tmp/.keep", "", executable = False)
    # With an empty environment and GOENV=off these are the SDK's standard defaults,
    # including its checksum database. Caller proxy, private-module and flag values are absent.
    environment.update(json.decode(_checked(rctx, environment, [str(go), "env", "-json", "GOPROXY", "GOSUMDB"])))
    identity = json.decode(_checked(rctx, environment, [str(go), "env", "-json", "GOVERSION", "GOHOSTOS", "GOHOSTARCH"]))
    identity["sdk"] = str(rctx.attr.sdk_root)

    originals = {}
    for path in ["go.work", "go.work.sum"]:
        _copy(rctx, root, path, originals)
    workspace = str(rctx.path("_scratch/workspace"))
    work = workspace + "/go.work"
    manifest = json.decode(_checked(rctx, environment, [str(go), "work", "edit", "-json", work]))
    modules = [_inside(use["DiskPath"]) for use in manifest["Use"]]
    pending = modules + _local_replacements(manifest, ".")
    copied = {}
    # Local replacements can themselves replace another local module. The bounded walk
    # refuses an incomplete input closure instead of silently omitting a manifest.
    for _ in range(1000):
        if not pending:
            break
        directory = pending.pop()
        if directory in copied:
            continue
        copied[directory] = True
        for name in ["go.mod", "go.sum"]:
            _copy(rctx, root, directory + "/" + name, originals)
        module = json.decode(_checked(rctx, environment, [str(go), "mod", "edit", "-json", workspace + "/" + directory + "/go.mod"]))
        pending.extend(_local_replacements(module, directory))
    if pending:
        fail("frozen Go preparation: local replacement closure exceeds 1000 modules")

    _prepare_context(rctx, environment, go, workspace, work, originals)
    # Tidy ignores go.work; boundary prove also deliberately loads Envoy standalone.
    # These are execution contexts, not a second manifest inventory: both manifests
    # and their local replacements were copied from go.work's inventory above.
    # Full module graphs include pgx, nats.go, oauthwire and explaintest's dependencies
    # before the boundary proof plants its generated fixture packages.
    for directory in ["tools", "packages/envoy"]:
        _prepare_context(rctx, environment, go, workspace + "/" + directory, "off", originals)

    # Only module contents and the metadata needed by offline Go loading survive.
    # Zip encodings, proxy/VCS provenance, sumdb checkpoints, locks and version lists
    # are not deterministic inputs. The verified extracted tree and .ziphash suffice
    # without a zip (cmd/go/internal/modfetch.DownloadDir).
    rctx.delete("gomodcache/cache/vcs")
    rctx.delete("gomodcache/cache/download/sumdb")
    rctx.delete("gomodcache/cache/lock")
    paths = _checked(rctx, environment, [str(runtime_root.get_child(runtime["programs"]["find"])), "gomodcache/cache/download", "-type", "f"]).splitlines()
    for path in paths:
        if path.endswith(".info"):
            # Package loading only needs the canonical version, not the commit date or
            # an Origin that differs between proxy and direct acquisition. Go's cached
            # RevInfo accepts this deterministic zero time (modfetch.readDiskStat).
            info = json.decode(rctx.read(path))
            rctx.file(path, json.encode({"Version": info["Version"], "Time": "0001-01-01T00:00:00Z"}), executable = False)
        elif not path.endswith(".mod") and not path.endswith(".ziphash"):
            rctx.delete(path)

    # Both GNU tar and macOS bsdtar write GNU-format archives. Sorted explicit members,
    # fixed ownership/modes/times and gzip -n exclude all acquisition/scratch timestamps.
    archive_options = "--format=gnutar --uid=0 --gid=0 --uname= --gname= --no-acls --no-fflags --no-xattrs --no-mac-metadata" if rctx.os.name in ["mac os x", "darwin"] else "--format=gnu --owner=0 --group=0 --numeric-owner"
    _checked(rctx, environment, [str(runtime_root.get_child(runtime["programs"]["sh"])), "-eu", "-c", """
        chmod -R u+w gomodcache
        find gomodcache -type f -exec chmod 644 {} +
        find gomodcache -type d -exec chmod 755 {} +
        find gomodcache -exec touch -t 200001010000.00 {} +
        find gomodcache -print > _scratch/members.unsorted
        LC_ALL=C sort _scratch/members.unsorted > _scratch/members
        tar --no-recursion %s -cf gomodcache.tar -T _scratch/members
        gzip -n gomodcache.tar
    """ % archive_options])
    rctx.delete("gomodcache")
    rctx.delete("_scratch")
    rctx.file("sdk.json", json.encode(identity) + "\n", executable = False)
    rctx.file("BUILD.bazel", """exports_files(["gomodcache.tar.gz", "sdk.json"], visibility = ["//visibility:public"])
filegroup(
    name = "modules",
    srcs = ["gomodcache.tar.gz", "sdk.json"],
    visibility = ["//visibility:public"],
)
""", executable = False)
    return rctx.repo_metadata(reproducible = True)

go_modules = repository_rule(
    implementation = _go_modules_impl,
    attrs = {
        "go_work": attr.label(mandatory = True, allow_single_file = True),
        "runtime_manifest": attr.label(default = Label("@native_posix_runtime//:runtime_files.json"), allow_single_file = True),
        # rules_go exports a filegroup label. Resolve its ROOT source, not a target
        # output: repository rules cannot depend on an analysis-phase filegroup.
        "sdk_root": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("ROOT"), allow_single_file = True),
    },
    doc = "Frozen, verified workspace and standalone module files in Bazel's standard repository-contents cache.",
)
