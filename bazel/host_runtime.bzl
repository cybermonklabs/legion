"""The system libraries that programs load from the host, as a file that an action can name.

record_host_runtime: writes the sha256 of each host library that ldd resolves for some programs;
  deb_package records its executables' libraries with it.
host_runtime: a repository of one host-runtime.json for programs that ci_tools_archive
  repositories hold, so an action that names it runs again when one of those libraries changes.
"""

_ARCH = {"amd64": "amd64", "x86_64": "amd64", "arm64": "arm64", "aarch64": "arm64"}

def record_host_runtime(rctx, what, programs, output, own = None, environment = {}):
    """Writes output: the sha256 of each system library that ldd resolves for programs.

    The repository watches each library, its real path and the loader's cache, so a change to
    any of them fetches it again.

    Args:
      rctx: the repository context.
      what: the name that each failure message starts with.
      programs: the absolute paths of the programs.
      output: the file to write, relative to the repository.
      own: the repository's own root; a library under it belongs to the repository and is left
        out.
      environment: variables beside LC_ALL=C for ldd.
    """
    libraries = {}
    for program in programs:
        result = rctx.execute(["ldd", program], environment = {"LC_ALL": "C"} | environment)
        if result.return_code != 0:
            fail("%s: cannot resolve %s's runtime: %s" % (what, program, result.stderr))
        for line in result.stdout.splitlines():
            if "=> not found" in line:
                fail("%s: %s: %s" % (what, program, line.strip()))
            fields = [f for f in line.strip().replace("\t", " ").split(" ") if f]
            if "=>" in fields:
                library = fields[fields.index("=>") + 1]
            elif fields and fields[0].startswith("/"):
                library = fields[0]
            else:
                continue
            if own and library.startswith(own + "/"):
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
        fail("%s resolved no system runtime" % what)
    result = rctx.execute(["sha256sum"] + paths)
    if result.return_code != 0:
        fail("%s: cannot hash the resolved runtime: %s" % (what, result.stderr))
    hashes = {}
    for line in result.stdout.splitlines():
        digest, _, path = line.partition("  ")
        hashes[path] = digest
    rctx.file(output, json.encode({"schema": 1, "libraries": hashes}) + "\n", executable = False)

def _host_runtime_impl(rctx):
    machine = _ARCH.get(rctx.os.arch)
    if rctx.os.name != "linux" or machine == None:
        fail("host_runtime supports Linux x86_64 and arm64, not %s/%s" % (rctx.os.name, rctx.os.arch))
    programs = []
    for row, path in getattr(rctx.attr, machine).items():
        fields = rctx.read(row).strip().split(" ")
        if len(fields) != 3:
            fail("host_runtime: %s holds no ci_tools_archive row" % row)
        program = rctx.path(row).dirname.get_child(path.replace("{version}", fields[1]))
        if not program.exists:
            fail("host_runtime: %s's repository holds no %s" % (row, path))
        programs.append(str(program))
    record_host_runtime(rctx, "host_runtime", programs, "host-runtime.json", environment = {"LD_LIBRARY_PATH": "", "LD_PRELOAD": ""})
    rctx.file("BUILD.bazel", 'exports_files(["host-runtime.json"], visibility = ["//visibility:public"])\n')

host_runtime = repository_rule(
    implementation = _host_runtime_impl,
    attrs = {
        "amd64": attr.label_keyed_string_dict(allow_files = True, mandatory = True),
        "arm64": attr.label_keyed_string_dict(allow_files = True, mandatory = True),
    },
    doc = "host-runtime.json for programs of ci_tools_archive repositories: each key is a " +
          "repository's ci_tools_row.txt, and its value the program's path in that repository, " +
          "with {version} for the row's version. The host's CPU picks amd64 or arm64.",
)
