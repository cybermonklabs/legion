"""Unpack the pinned Debian-format packages without running maintainer scripts."""

_TRIPLET = {"amd64": "x86_64-linux-gnu", "arm64": "aarch64-linux-gnu"}
_ARCH = {"amd64": "amd64", "x86_64": "amd64", "arm64": "arm64", "aarch64": "arm64"}

_RUNNER = """#!/usr/bin/env bash
wrapper=$(readlink -f -- "$0") || exit
here=$(CDPATH= cd -- "$(dirname -- "$wrapper")/.." && pwd) || exit
LD_LIBRARY_PATH="{library_path}"
export LD_LIBRARY_PATH
exec -a "$(basename -- "$0")" "$here/root/{path}" "$@"
"""

def _library_path(root, machine, library_roots):
    """The LD_LIBRARY_PATH of the package's own libraries: each library root's triplet directory."""
    return ":".join(["%s/%s/%s" % (root, library_root, _TRIPLET[machine]) for library_root in library_roots])

def _host_runtime(rctx, machine, runtime_files, output):
    """The exact system-library closure of the declared programs and libraries, as a keyed file."""
    libraries = {}
    root = str(rctx.path("root"))
    for runtime_file in runtime_files:
        result = rctx.execute(
            ["ldd", root + "/" + runtime_file],
            environment = {
                "LC_ALL": "C",
                "LD_LIBRARY_PATH": _library_path(root, machine, rctx.attr.library_roots),
            },
        )
        if result.return_code != 0:
            fail("deb_package: cannot resolve %s's runtime: %s" % (runtime_file, result.stderr))
        for line in result.stdout.splitlines():
            if "=> not found" in line:
                fail("deb_package: %s: %s" % (runtime_file, line.strip()))
            fields = [f for f in line.strip().replace("\t", " ").split(" ") if f]
            if "=>" in fields:
                library = fields[fields.index("=>") + 1]
            elif fields and fields[0].startswith("/"):
                library = fields[0]
            else:
                continue
            if library.startswith(root + "/"):
                continue
            path = rctx.path(library)
            real = path.realpath
            rctx.watch(path)
            rctx.watch(real)
            libraries[str(real)] = True
    cache = rctx.path("/etc/ld.so.cache")
    if cache.exists:
        rctx.watch(cache)
    paths = sorted(libraries.keys())
    if not paths:
        fail("deb_package: %s resolved no system runtime" % rctx.attr.lock)
    result = rctx.execute(["sha256sum"] + paths)
    if result.return_code != 0:
        fail("deb_package: cannot hash the resolved runtime of %s: %s" % (rctx.attr.lock, result.stderr))
    hashes = {}
    for line in result.stdout.splitlines():
        digest, _, path = line.partition("  ")
        hashes[path] = digest
    rctx.file(output, json.encode({"schema": 1, "libraries": hashes}) + "\n", executable = False)

def _deb_package_impl(rctx):
    machine = _ARCH.get(rctx.os.arch)
    if rctx.os.name != "linux" or machine == None:
        fail("deb_package supports Linux x86_64 and arm64, not %s/%s" % (rctx.os.name, rctx.os.arch))
    lock = json.decode(rctx.read(rctx.attr.lock))
    if machine not in lock:
        # No build for this CPU: each executable is a target that no platform is compatible with,
        # so a test that needs it is skipped as incompatible on this host, never run or passed.
        rctx.file("BUILD.bazel", "\n".join(["package(default_visibility = [\"//visibility:public\"])"] + [
            "filegroup(name = %s, target_compatible_with = [\"@platforms//:incompatible\"])" % json.encode(name)
            for name in rctx.attr.executables
        ]) + "\n")
        return
    entry = lock[machine]
    for deb in entry:
        archive = "deb/%s.deb" % deb["name"]
        rctx.download(url = deb["urls"], output = archive, sha256 = deb["sha256"])
        rctx.extract(archive, output = "deb/" + deb["name"])
        data = [f for f in rctx.path("deb/" + deb["name"]).readdir() if f.basename.startswith("data.tar")]
        if len(data) != 1:
            fail("deb_package: %s %s holds no one data.tar member" % (deb["name"], deb["version"]))
        rctx.extract(data[0], output = "root")
    rctx.delete("deb")
    _host_runtime(rctx, machine, rctx.attr.executables.values(), "host-runtime.json")
    build = [
        "package(default_visibility = [\"//visibility:public\"])",
        "filegroup(name = \"files\", srcs = [\"host-runtime.json\"] + glob([\"bin/**\", \"root/**\"], exclude_directories = 1))",
    ]
    for path in rctx.attr.static_executables:
        if not rctx.path("root/" + path).exists:
            fail("deb_package: no %s in %s" % (path, rctx.attr.lock))
        build.append("exports_files([%s])" % json.encode("root/" + path))
    for name, path in rctx.attr.executables.items():
        if not rctx.path("root/" + path).exists:
            fail("deb_package: no %s in %s" % (path, rctx.attr.lock))
        rctx.file("bin/" + name, _RUNNER.format(library_path = _library_path("$here/root", machine, rctx.attr.library_roots), path = path), executable = True)
        build.append("filegroup(name = %s, srcs = [%s], data = [\":files\"])" % (json.encode(name), json.encode("bin/" + name)))
    if "libpq5" in [deb["name"] for deb in entry]:
        libdir = "usr/lib/%s" % _TRIPLET[machine]
        library = rctx.path("root/" + libdir + "/libpq.so.5")
        if not library.exists:
            fail("deb_package: no %s in %s" % (library.basename, rctx.attr.lock))
        libpq = libdir + "/" + library.realpath.basename
        _host_runtime(rctx, machine, [libpq], "libpq-runtime.json")
        build.append("filegroup(name = \"libpq\", srcs = [%s], data = [\"libpq-runtime.json\"])" % json.encode("root/" + libpq))
    rctx.file("BUILD.bazel", "\n".join(build) + "\n")

deb_package = repository_rule(
    implementation = _deb_package_impl,
    attrs = {
        "executables": attr.string_dict(mandatory = True),
        "library_roots": attr.string_list(
            default = ["usr/lib"],
            doc = "Directories of the package tree whose <triplet> directory holds its libraries, in search order.",
        ),
        "lock": attr.label(mandatory = True, allow_single_file = True),
        "static_executables": attr.string_list(),
    },
    doc = "A Debian package with its own lockfile and a wrapper for each executable.",
)
