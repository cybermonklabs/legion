"""Repository rules of the declared test tools (defs.bzl) and of the image archive actions.

bun_checkout: the existing pinned Bun install as a single runfile, preserving its links.
go_module_proxy: one recorded Go module proxy or checksum database, as the read-only tree that
  tools/proxyreplay/cmd/proxy-replay serves, each body held to its row's SHA-256.
image_runtime_inputs: identity.json and builder.json, the inputs of the two oci_archive actions
  (bazel/oci/defs.bzl) that the job measures before Bazel and passes with --repo_env.
"""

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

def _go_module_proxy_impl(rctx):
    lock = rctx.path(rctx.attr.lock)
    record = json.decode(rctx.read(lock))
    rows = []
    bodies = {}
    for row in record["responses"]:
        digest = row["sha256"]
        rows.append({key: row[key] for key in ["content_type", "path", "sha256", "status"]})
        body = "bodies/" + digest
        bodies[digest] = body
        if not row["file"]:
            rctx.download(url = record["upstream"] + row["path"], output = body, sha256 = digest)
            continue

        # A checksum-keyed download reads the cache before the URL and could hide changed
        # committed bytes. Watch and read this exact file before any checksum-cache lookup; only
        # the bytes that matched the row are then stored under their checksum.
        committed = lock.dirname.get_child(row["file"])
        rctx.watch(committed)
        fetched = rctx.download(url = "file://%s" % committed, output = "_committed")
        if fetched.sha256 != digest:
            fail("go_module_proxy: %s gives %s the sha256 %s, and its committed body %s has the sha256 %s: refusing these bytes" % (rctx.attr.lock, row["path"], digest, row["file"], fetched.sha256))
        rctx.download(url = "file://%s" % rctx.path("_committed"), output = body, sha256 = digest)
        rctx.delete("_committed")
    rctx.file("record.json", json.encode_indent({"responses": rows, "upstream": record["upstream"]}, indent = "  ") + "\n", executable = False)
    made = rctx.execute(["chmod", "-R", "a-w", "record.json", "bodies"])
    if made.return_code != 0:
        fail("go_module_proxy: cannot make the tree read-only: " + made.stderr)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])

exports_files(["record.json"])

filegroup(
    name = "tree",
    srcs = {srcs},
)
""".format(srcs = json.encode(["record.json"] + sorted(bodies.values()))))

go_module_proxy = repository_rule(
    implementation = _go_module_proxy_impl,
    attrs = {
        "lock": attr.label(mandatory = True, allow_single_file = True, doc = "A record that tools/proxyreplay/cmd/proxy-record wrote: each row's path, status, content_type and sha256, and file, the committed body beside the record, or empty for a version-fixed module file fetched again from the record's upstream."),
    },
    doc = "record.json (the lock's rows without file) and bodies/<sha256>, every byte held to its row before a test reads it.",
)

# The values identity.json holds: the built commit's timestamp and build marker, and the identities
# tools/runtimeids measured of the job's builder before Bazel ran.
_IMAGE_IDENTITY = ["SOURCE_DATE_EPOCH", "DISPATCH_BUILD", "LEGION_ID_DOCKER_SERVER", "LEGION_ID_BUILDX", "LEGION_ID_BUILDKIT"]

# The job-local buildx builder that the archive actions build with, and that the job measures.
_IMAGE_BUILDER = "legion-oci"

def _image_runtime_inputs_impl(rctx):
    # An unset value is written empty rather than refused, so that a query or a --nobuild analysis
    # runs without the job's measurements; build-oci-archive refuses each empty value when the
    # action runs.
    identity = {name: rctx.getenv(name, "") for name in _IMAGE_IDENTITY}

    # Each getenv makes its variable an input of this repository, so a change to PATH, HOME,
    # DOCKER_CONFIG or DOCKER_HOST writes builder.json again.
    rctx.getenv("PATH")
    docker = rctx.which("docker")
    config = rctx.getenv("DOCKER_CONFIG", "")
    home = rctx.getenv("HOME", "")
    if not config and home:
        config = home + "/.docker"
    builder = {
        "builder": _IMAGE_BUILDER,
        "docker": str(docker) if docker else "",
        "docker_config": config,
    }
    host = rctx.getenv("DOCKER_HOST", "")
    if host:
        builder["docker_host"] = host
    rctx.file("identity.json", json.encode(identity) + "\n", executable = False)
    rctx.file("builder.json", json.encode(builder) + "\n", executable = False)
    rctx.file("BUILD.bazel", """exports_files(
    ["builder.json", "identity.json"],
    visibility = ["//visibility:public"],
)
""")

image_runtime_inputs = repository_rule(
    implementation = _image_runtime_inputs_impl,
    doc = "identity.json, the build values and builder identities that each Bazel command passes " +
          "as --repo_env, and builder.json, how build-oci-archive reaches the builder: the docker " +
          "client's absolute path, DOCKER_CONFIG (else $HOME/.docker), DOCKER_HOST where set, and " +
          "the builder's name.",
)
