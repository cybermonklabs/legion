"""Locked Debian packages of the declared test tools, unpacked without installation or maintainer
scripts: each package group of packages.lock.json for the host's machine, with a wrapper for each
executable that puts the group's own libraries first on the loader's path."""

_TRIPLET = {"amd64": "x86_64-linux-gnu", "arm64": "aarch64-linux-gnu"}
_ARCH = {"amd64": "amd64", "x86_64": "amd64", "arm64": "arm64", "aarch64": "arm64"}

_RUNNER = """#!/bin/sh
wrapper=$(readlink -f -- "$0") || exit
here=$(CDPATH= cd -- "$(dirname -- "$wrapper")/.." && pwd) || exit
LD_LIBRARY_PATH="$here/root/usr/lib/{triplet}"
export LD_LIBRARY_PATH
{exports}exec "$here/root/{path}" "$@"
"""

# A file of the repository that a library of the package would otherwise read from the host,
# such as OpenSSL's configuration: empty, under the repository's own root.
_EMPTY_CONFIG = "root/legion-empty-config/%s"

def _host_runtime(rctx, machine):
    """The exact system-library closure of the declared executables, as a keyed file."""
    libraries = {}
    root = str(rctx.path("root"))
    for program in rctx.attr.executables.values():
        result = rctx.execute(
            ["ldd", root + "/" + program],
            environment = {
                "LC_ALL": "C",
                "LD_LIBRARY_PATH": root + "/usr/lib/" + _TRIPLET[machine],
            },
        )
        if result.return_code != 0:
            fail("deb_package: cannot resolve %s's runtime: %s" % (program, result.stderr))
        for line in result.stdout.splitlines():
            if "=> not found" in line:
                fail("deb_package: %s: %s" % (program, line.strip()))
            fields = [f for f in line.strip().replace("\t", " ").split(" ") if f]
            if "=>" in fields:
                library = fields[fields.index("=>") + 1]
            elif fields and fields[0].startswith("/"):
                library = fields[0]
            else:
                continue
            if library.startswith(root + "/"):
                # The packages already declare these bytes.
                continue
            path = rctx.path(library)
            real = path.realpath
            rctx.watch(path)
            rctx.watch(real)
            libraries[str(real)] = True
    # A changed loader mapping must resolve the executables again, but unrelated
    # library changes do not change the resulting test input.
    cache = rctx.path("/etc/ld.so.cache")
    if cache.exists:
        rctx.watch(cache)
    paths = sorted(libraries.keys())
    if not paths:
        fail("deb_package: the executables of %s resolved no system runtime" % rctx.attr.package)
    result = rctx.execute(["sha256sum"] + paths)
    if result.return_code != 0:
        fail("deb_package: cannot hash the resolved runtime of %s: %s" % (rctx.attr.package, result.stderr))
    hashes = {}
    for line in result.stdout.splitlines():
        digest, _, path = line.partition("  ")
        hashes[path] = digest
    rctx.file("host-runtime.json", json.encode({"schema": 1, "libraries": hashes}) + "\n", executable = False)

def _deb_package_impl(rctx):
    machine = _ARCH.get(rctx.os.arch)
    if rctx.os.name != "linux" or machine == None:
        fail("deb_package supports Linux x86_64 and arm64, not %s/%s" % (rctx.os.name, rctx.os.arch))
    entry = json.decode(rctx.read(rctx.attr.lock))["packages"][rctx.attr.package][machine]
    for deb in entry:
        archive = "deb/%s.deb" % deb["name"]
        rctx.download(url = deb["urls"], output = archive, sha256 = deb["sha256"])
        rctx.extract(archive, output = "deb/" + deb["name"])
        data = [f for f in rctx.path("deb/" + deb["name"]).readdir() if f.basename.startswith("data.tar")]
        if len(data) != 1:
            fail("deb_package: %s %s holds no one data.tar member" % (deb["name"], deb["version"]))
        rctx.extract(data[0], output = "root")
    rctx.delete("deb")
    _host_runtime(rctx, machine)

    # Each variable of empty_config_files names an empty file of this repository, which the
    # wrappers export, so the library that reads the variable reads no file of the host.
    exports = ""
    for variable in sorted(rctx.attr.empty_config_files.keys()):
        path = _EMPTY_CONFIG % rctx.attr.empty_config_files[variable]
        rctx.file(path, "", executable = False)
        exports += "%s=\"$here/%s\"\nexport %s\n" % (variable, path, variable)
    build = [
        "package(default_visibility = [\"//visibility:public\"])",
        "filegroup(name = \"files\", srcs = [\"host-runtime.json\"] + glob([\"bin/**\", \"root/**\"], exclude_directories = 1))",
    ]
    for name, path in rctx.attr.executables.items():
        if not rctx.path("root/" + path).exists:
            fail("deb_package: no %s in %s" % (path, rctx.attr.package))
        rctx.file("bin/" + name, _RUNNER.format(triplet = _TRIPLET[machine], path = path, exports = exports), executable = True)
        build.append("filegroup(name = %s, srcs = [%s], data = [\":files\"])" % (json.encode(name), json.encode("bin/" + name)))
    rctx.file("BUILD.bazel", "\n".join(build) + "\n")

deb_package = repository_rule(
    implementation = _deb_package_impl,
    attrs = {
        "empty_config_files": attr.string_dict(doc = "Each environment variable a library of the package reads a configuration file's path from, and the name of an empty file of the repository the wrappers set it to, in place of the host's file."),
        "executables": attr.string_dict(mandatory = True),
        "lock": attr.label(default = "//bazel/deb:packages.lock.json", allow_single_file = True),
        "package": attr.string(mandatory = True),
    },
    doc = "A locked package group of packages.lock.json for the host's machine, with all its files as runfiles.",
)
