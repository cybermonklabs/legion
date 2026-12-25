"""Key physical PostgreSQL snapshots by the host that can read their collations."""

def _run(rctx, command):
    result = rctx.execute(command, environment = {"LC_ALL": "C", "LD_LIBRARY_PATH": "", "LD_PRELOAD": ""})
    if result.return_code != 0:
        fail("PostgreSQL snapshot: %s failed: %s" % (command, result.stderr.strip()))
    return result.stdout.strip()

def _snapshot_host_impl(rctx):
    getconf = rctx.path("/usr/bin/getconf")
    ldd = rctx.path("/usr/bin/ldd")
    for tool in [getconf, ldd]:
        rctx.watch(tool)
        rctx.watch(tool.realpath)
    rctx.watch("/etc/ld.so.cache")
    libraries = []
    for line in _run(rctx, [ldd, getconf]).splitlines():
        name, _, value = line.strip().partition(" => ")
        if name == "libc.so.6" and value.startswith("/"):
            libraries.append(rctx.path(value.split(" ", 1)[0]))
    if len(libraries) != 1:
        fail("PostgreSQL snapshot: getconf did not resolve one glibc library")
    rctx.watch(libraries[0])
    rctx.watch(libraries[0].realpath)

    libc = _run(rctx, [getconf, "GNU_LIBC_VERSION"])
    prefix, _, version = libc.partition(" ")
    if prefix != "glibc" or not version or any([not component.isdigit() for component in version.split(".")]):
        fail("PostgreSQL snapshot: expected a GNU libc version, got %r" % libc)

    # PostgreSQL's libc provider reports gnu_get_libc_version() for this locale.
    # The pinned locale files are already separate inputs of PostgresSnapshot.
    rctx.file("snapshot-runtime.txt", "%s\nc|en_US.utf8|%s\n" % (libc, version), executable = False)
    rctx.file("BUILD.bazel", 'exports_files(["snapshot-runtime.txt"])\n', executable = False)

postgres_snapshot_host = repository_rule(
    implementation = _snapshot_host_impl,
    configure = True,
    local = True,
)
