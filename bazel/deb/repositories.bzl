"""Pinned Debian packages, unpacked for test tools or retained as original installation archives.

deb_package: the packages of one entry of packages.lock.json for the host's machine, each a .deb
  fetched first from snapshot.ubuntu.com's dated snapshot of Ubuntu 24.04, with official Ubuntu
  archive mirrors as fallbacks (or from the pool of apt.postgresql.org, whose archive host serves
  the same file once the pool drops it). Every source is held to the same sha256. Bazel's
  repository cache, and the bucket's remote downloader where a run names one, serve the pinned
  file before any network source. Each package's data is unpacked into one tree under
  root/, as dpkg would place it under /, and nothing a package's maintainer scripts do is run.

  An entry lists the program's package and, for an entry whose programs link a shared library the
  ubuntu-24.04 runner image does not hold, that library's package (PostgreSQL 18's liburing,
  libnuma and libpq 18; the image's own are the rest, PostgreSQL 16's libraries among them, which
  PostgreSQL 18's programs read too). Each of `executables` is a filegroup <name> of the program
  with every file of the tree in its runfiles: a target holds one in its data and finds it through
  a variable its macro sets (bazel/tools/defs.bzl), and //bazel/tools:with_tools puts the
  program's directory first on PATH. With library_path, the program is bin/<name>, a script that
  runs root/<path> with root's library directory first on LD_LIBRARY_PATH; a program that runs
  another of the tree by its own path (PostgreSQL's pg_ctl runs postgres beside it) passes that
  path on in its environment. Each program then also holds every other bin/<name> in its
  runfiles, so the directory of one holds them all: PGBIN, the directory of psql, holds the
  postgres, initdb, pg_ctl and pg_config that legion-testpg runs from it, and the PATH of a
  target that holds psql gives it pg_dump and pg_restore too. Without it, the program is
  root/<path> itself, the compiled program a caller that refuses a script wrapper
  (scripts/e2e/stage1-skeleton.sh's tmux) runs.

deb_archives: original installation and source archives for an offline image build, under archives/.
  Hosts fetch only a lock for their own architecture; other hosts get the same targets and an
  empty archive directory, so whole-tree analysis never fetches packages they cannot install.
"""

load("//bazel/tools:repositories.bzl", "host_machine")

# The directory each machine's shared libraries are under, in Debian's multiarch layout.
_TRIPLET = {
    "amd64": "x86_64-linux-gnu",
    "arm64": "aarch64-linux-gnu",
}

_RUNNER = """#!/bin/sh
# {name}: root/{path} of this deb_package repository, with the libraries the repository unpacked
# first on the library path. Resolve temporary PGBIN links back to this wrapper's own root.
wrapper=$(readlink -f -- "$0") || exit
here=$(CDPATH= cd -- "$(dirname -- "$wrapper")/.." && pwd) || exit
LD_LIBRARY_PATH="$here/root/usr/lib/{triplet}${{LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}}"
export LD_LIBRARY_PATH
exec "$here/root/{path}" "$@"
"""

def _deb_package_impl(rctx):
    machine = host_machine(rctx, "deb_package")
    lock = json.decode(rctx.read(rctx.attr.lock))
    entry = lock.get("packages", {}).get(rctx.attr.package)
    if not entry:
        fail("deb_package: %s has no entry %s" % (rctx.attr.lock.name, rctx.attr.package))
    debs = entry.get(machine)
    if not debs:
        fail("deb_package: the entry %s of %s names no package for %s" % (rctx.attr.package, rctx.attr.lock.name, machine))
    for deb in debs:
        archive = "deb/%s.deb" % deb["name"]
        rctx.download(url = deb["urls"], output = archive, sha256 = deb["sha256"])
        rctx.extract(archive, output = "deb/" + deb["name"])
        data = [f for f in rctx.path("deb/" + deb["name"]).readdir() if f.basename.startswith("data.tar")]
        if len(data) != 1:
            fail("deb_package: %s %s holds no one data.tar member" % (deb["name"], deb["version"]))
        rctx.extract(data[0], output = "root")
    rctx.delete("deb")

    triplet = _TRIPLET[machine]

    # bin/ holds the runners, which only a library_path repository writes, and Bazel 8 fails a
    # glob pattern that matches nothing.
    patterns = ["bin/**", "root/**"] if rctx.attr.library_path else ["root/**"]
    build = [
        "package(default_visibility = [\"//visibility:public\"])",
        "",
        "# Every file the packages unpacked, and each program's runner of bin/, which each program",
        "# below holds in its runfiles.",
        "filegroup(",
        "    name = \"files\",",
        "    srcs = glob(%s, exclude_directories = 1)," % json.encode(patterns),
        ")",
    ]
    for name, path in rctx.attr.executables.items():
        if not rctx.path("root/" + path).exists:
            fail("deb_package %s: the packages of %s unpack no %s" % (rctx.attr.name, rctx.attr.package, path))
        program = "root/" + path
        if rctx.attr.library_path:
            program = "bin/" + name
            rctx.file(program, _RUNNER.format(name = name, path = path, triplet = triplet), executable = True)
        build.extend([
            "",
            "filegroup(",
            "    name = \"%s\"," % name,
            "    srcs = [\"%s\"]," % program,
            "    data = [\":files\"],",
            ")",
        ])
    rctx.file("BUILD.bazel", "\n".join(build) + "\n")

deb_package = repository_rule(
    implementation = _deb_package_impl,
    attrs = {
        "executables": attr.string_dict(mandatory = True, doc = "Each program's name and its path in the unpacked tree, from /."),
        "library_path": attr.bool(doc = "Run each program through bin/<name>, with the unpacked libraries first on LD_LIBRARY_PATH."),
        "lock": attr.label(default = "//bazel/deb:packages.lock.json", allow_single_file = True, doc = "The lock: each entry's packages per machine, with their addresses and sha256."),
        "package": attr.string(mandatory = True, doc = "The lock's entry."),
    },
    doc = "Ubuntu 24.04 (and PostgreSQL) packages from a pinned snapshot, unpacked, with a runner for each program.",
)

def _deb_archives_impl(rctx):
    machine = host_machine(rctx, "deb_archives")
    lock = json.decode(rctx.read(rctx.attr.lock))
    architecture = lock["architecture"]
    filenames = {}
    pending = []
    packages = lock["packages"] + lock.get("build_packages", []) + lock.get("source_archives", [])
    if lock.get("server_dev_package"):
        packages = packages + [lock["server_dev_package"]]
    for pkg in packages:
        if pkg["architecture"] not in [architecture, "all"]:
            fail("deb_archives: %s has architecture %s, not %s or all" % (pkg["filename"], pkg["architecture"], architecture))
        filename = pkg["filename"]
        if "/" in filename or "\\" in filename or "\n" in filename or not (filename.endswith(".deb") or filename.endswith(".tar.gz")) or filename in filenames:
            fail("deb_archives: invalid or duplicate filename %s" % filename)
        filenames[filename] = True
        if machine == architecture:
            pending.append(rctx.download(
                url = pkg["urls"],
                output = "archives/" + filename,
                sha256 = pkg["sha256"],
                block = False,
            ))
    for token in pending:
        token.wait()
    rctx.file("archives/.root", architecture + "\n" if pending else "no archives for %s\n" % rctx.os.arch)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])

filegroup(
    name = "files",
    srcs = glob(["archives/*.deb", "archives/*.tar.gz"], allow_empty = True),
)

filegroup(
    name = "root",
    srcs = ["archives/.root"],
    data = [":files"],
)
""")

deb_archives = repository_rule(
    implementation = _deb_archives_impl,
    attrs = {
        "lock": attr.label(mandatory = True, allow_single_file = True, doc = "The package closure and explicit target architecture, with each original archive's URLs and SHA-256."),
    },
    doc = "Original Debian archives for a lock's architecture, retained for offline installation with maintainer scripts.",
)
