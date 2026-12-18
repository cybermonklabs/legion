"""The sha256 of named host files a test reads, as a repository a test holds.

host_files: host-runtime.json, which names the sha256 of each path of `files` the host has (links
followed), and null for each it lacks. Each path is watched, and each one the host has with the file
it names, so a host whose copy differs, or that gains or loses one, fetches the repository again and
gives every test that holds host-runtime.json another key. A host that is not Linux names itself and
no digest: no CI job runs a test that holds such a file there.
"""

def _host_files_impl(rctx):
    if rctx.os.name != "linux":
        runtime = {"host": "%s/%s" % (rctx.os.name, rctx.os.arch), "schema": 1}
    else:
        files = {}
        present = []
        for name in rctx.attr.files:
            path = rctx.path(name)
            rctx.watch(path)
            if path.exists:
                rctx.watch(path.realpath)
                present.append(name)
            else:
                files[name] = None
        if present:
            result = rctx.execute(["sha256sum", "--"] + present)
            if result.return_code != 0:
                fail("host_files: cannot hash the host's files: %s" % result.stderr)
            for line in result.stdout.splitlines():
                digest, _, path = line.partition("  ")
                files[path] = digest
        runtime = {"files": files, "schema": 1}
    rctx.file("host-runtime.json", json.encode(runtime) + "\n", executable = False)
    rctx.file("BUILD.bazel", 'exports_files(["host-runtime.json"], visibility = ["//visibility:public"])\n')

host_files = repository_rule(
    implementation = _host_files_impl,
    attrs = {
        "files": attr.string_list(
            mandatory = True,
            doc = "The absolute paths of the host files whose bytes host-runtime.json holds.",
        ),
    },
    doc = "The digests of named host files, as host-runtime.json.",
)
