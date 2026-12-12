"""The reader of .github/ci-tools.yaml for Bazel's repository rules, and the rules that fetch an
asset of one of its rows.

ci_tools_row: the fields of one row of the manifest, which bun_toolchain
  (bazel/bun/repositories.bzl), ci_tools_archive and ci_tool read.
ci_tools_registry: the package the manifest's `registry:` line names, where every ghcr-mirror copy
  lives.
ci_tools_archive: a row's release tarball, extracted, from its GitHub release or else from its copy
  in that package, each held to the row's one digest, as .github/scripts/ci-tools.sh holds every
  install a CI job makes: an hour of 504s on GitHub's release assets otherwise holds every merge.
ci_tool: one tool a test runs, from its row for the host's machine, held to the row's one digest
  in the same way, with one filegroup for each of its executables (bazel/tools/defs.bzl's TOOLS
  names them). What the digest is of decides the fetch:
  - an archive whole (helm): the row's primary, else its ghcr-mirror copy, extracted from its top
    directory;
  - one member of an archive (jj): the archive mirror_from names, whose mirror_member is held to
    the digest, else the ghcr-mirror copy, which holds the member alone.
  A machine the rule's `rows` names no row for (helm on arm64: get.helm.sh's tarball is the one
  asset its row reads, and no job installs an arm64 helm) gets the same targets, each executable
  a script that exits 1 with one line naming the tool and the machine, so a query or a build there
  still loads every target that holds the tool, and only a test that runs it there fails.
"""

def ci_tools_row(text, name):
    """The fields of the row `name` under tools: in .github/ci-tools.yaml, as strings.

    The rows are flat `key: value` lines under `  - name: <name>`, which a line reader reads;
    Starlark has no YAML reader, and a row of another shape fails its caller's fetch by name.
    """
    fields = None
    for line in text.splitlines():
        if line.startswith("  - name: "):
            if fields != None:
                break
            if line[len("  - name: "):].strip() == name:
                fields = {}
            continue
        if fields == None:
            continue
        if line and not line.startswith(" "):
            break
        stripped = line.strip()
        if not line.startswith("    ") or stripped.startswith("#") or ":" not in stripped:
            continue
        key, _, value = stripped.partition(":")
        fields[key.strip()] = value.strip().strip("\"")
    return fields

def ci_tools_registry(text):
    """The value of the top-level `registry:` line of .github/ci-tools.yaml, or None.

    The manifest names the package every ghcr-mirror copy lives in once for all its rows
    (ghcr.io/cybermonklabs/legion/ci).
    """
    for line in text.splitlines():
        if line.startswith("registry:"):
            return line[len("registry:"):].strip().strip("\"") or None
    return None

# The directory of the repository the downloads go to, deleted once the archive is extracted.
_DOWNLOADS = "_ci_tools_downloads"

def _unpack(rctx, archive, top):
    """Extracts the archive without its top directory, deletes the downloads, writes BUILD.bazel."""
    rctx.extract(archive = archive, strip_prefix = top)
    rctx.delete(_DOWNLOADS)
    rctx.file("BUILD.bazel", rctx.attr.build_file_content)

def _ghcr_pull_token(rctx, url):
    """The anonymous pull token the token request `url` answers, or None where it answers none.

    The package is public to read, but ghcr.io refuses a blob without a bearer; this is the
    request ci_tools_ghcr_token in .github/scripts/ci-tools.sh makes with its defaults.
    """
    answer = "%s/ghcr-token.json" % _DOWNLOADS
    if not rctx.download(url = url, output = answer, allow_fail = True).success:
        return None
    decoded = json.decode(rctx.read(answer), default = None)
    rctx.delete(answer)
    if type(decoded) != "dict" or type(decoded.get("token")) != "string" or not decoded["token"]:
        return None
    return decoded["token"]

def _ci_tools_archive_impl(rctx):
    name = rctx.attr.row
    text = rctx.read(rctx.attr.ci_tools)
    row = ci_tools_row(text, name)
    if row == None:
        fail("ci_tools_archive: .github/ci-tools.yaml has no row %s" % name)
    digest = row.get("digest")
    if not digest:
        fail("ci_tools_archive: the row %s of .github/ci-tools.yaml has no digest" % name)
    if row.get("primary_source") != "github-release":
        fail("ci_tools_archive: the row %s of .github/ci-tools.yaml reads its primary with %r, and this rule reads a github-release primary alone" % (name, row.get("primary_source")))
    if row.get("second_source") != "ghcr-mirror":
        fail("ci_tools_archive: the row %s of .github/ci-tools.yaml reads its second source with %r, and this rule reads a ghcr-mirror copy alone" % (name, row.get("second_source")))
    if row.get("mirror_member") != "":
        fail("ci_tools_archive: the row %s of .github/ci-tools.yaml has mirror_member %r, and this rule reads a copy of the archive whole, whose mirror_member is empty" % (name, row.get("mirror_member")))
    primary = row.get("primary", "")
    file_name = primary.rpartition("/")[2]
    if not file_name.endswith(".tar.gz") or file_name == ".tar.gz":
        fail("ci_tools_archive: the primary %r of the row %s of .github/ci-tools.yaml names no .tar.gz, and this rule extracts a tarball" % (primary, name))
    registry = ci_tools_registry(text)
    if not registry or "/" not in registry:
        fail("ci_tools_archive: .github/ci-tools.yaml names no registry: package <host>/<path>, where the ghcr-mirror copy of the row %s lives" % name)

    # The shape this rule takes: a tarball whose one top directory is the primary's file name
    # without .tar.gz, as nats-server's release tarballs hold
    # nats-server-v2.15.3-linux-amd64/nats-server. That directory is stripped, so
    # build_file_content names the files inside it. An archive without it fails the fetch in
    # extract, whose refusal names the prefix it was given and the top directories the archive
    # does hold; Starlark cannot catch that refusal.
    top = file_name[:-len(".tar.gz")]
    archive = "%s/%s" % (_DOWNLOADS, file_name)

    # The archive is kept in the repository cache under its own digest, so a fetch whose cache
    # holds it downloads nothing: a download with a sha256 reads the cache before any URL.
    cached = rctx.download(
        url = "file:///nonexistent/%s-%s.tar.gz" % (name, digest),
        output = archive,
        sha256 = digest,
        allow_fail = True,
    )
    if cached.success:
        _unpack(rctx, archive, top)
        return

    # The two sources of the row, in its order, each named by the word every log line and refusal
    # of .github/scripts/ci-tools.sh says: the GitHub release, read with no credential, then the
    # copy in the package `registry:` names, at the address ci_tools_blob_url builds. Each is
    # held to the one digest, and bytes of another digest are refused by the source that served
    # them, never taken from the next.
    host, _, path = registry.partition("/")
    blob = "https://%s/v2/%s/blobs/sha256:%s" % (host, path, digest)
    token_url = "https://%s/token?service=%s&scope=repository:%s:pull" % (host, host, path)
    served = "%s/served-%s" % (_DOWNLOADS, file_name)
    failures = []
    for word, url in [("github-release", primary), ("ghcr-mirror", blob)]:
        auth = {}
        if word == "ghcr-mirror":
            # Bazel applies an auth entry to its exact URL alone, so the redirect ghcr.io answers
            # to the store that holds the blob carries no token, as ci-tools.sh follows it.
            token = _ghcr_pull_token(rctx, token_url)
            if token == None:
                failures.append("%s %s (its pull token request %s answered no token)" % (word, url, token_url))
                continue
            auth = {url: {"type": "pattern", "pattern": "Bearer <password>", "password": token}}
        fetched = rctx.download(url = url, output = served, auth = auth, allow_fail = True)
        if not fetched.success:
            failures.append("%s %s" % (word, url))
            rctx.delete(served)
            continue
        if fetched.sha256 != digest:
            fail("ci_tools_archive: %s served %s whose sha256 is %s, and the row %s of .github/ci-tools.yaml pins %s: refusing these bytes, and trying no other source" % (word, url, fetched.sha256, name, digest))

        # A download of the bytes just held, with their digest, stores them in the repository
        # cache, which the next fetch reads above.
        rctx.download(url = "file://%s" % rctx.path(served), output = archive, sha256 = digest)
        _unpack(rctx, archive, top)
        return
    fail("ci_tools_archive: neither source of the row %s of .github/ci-tools.yaml could be downloaded: %s" % (name, ", ".join(failures)))

ci_tools_archive = repository_rule(
    implementation = _ci_tools_archive_impl,
    attrs = {
        "build_file_content": attr.string(mandatory = True, doc = "The repository's BUILD.bazel, which names the files of the archive's top directory."),
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The tool manifest whose row holds the archive's addresses and digest: //:.github/ci-tools.yaml."),
        "row": attr.string(mandatory = True, doc = "The name of that row."),
    },
    doc = "A row's release tarball, from its GitHub release or its ghcr-mirror copy, held to the row's .github/ci-tools.yaml digest and extracted without its top directory.",
)

# rctx.os.arch spells a machine as the JVM does; ci_tool's `rows` spells it as Debian and Go do.
_MACHINE = {
    "aarch64": "arm64",
    "amd64": "amd64",
    "arm64": "arm64",
    "x86_64": "amd64",
}

# The executable of a machine `rows` names no row for: one line naming the tool and the machine.
_NO_ROW = """#!/bin/sh
echo "ci_tool: no row of .github/ci-tools.yaml gives {executable} for {machine} (its rows: {rows}), so it runs on no {machine} machine" >&2
exit 1
"""

def _ci_tool_build(rctx, files):
    """Writes the repository's BUILD.bazel: a filegroup for each executable, at files[name]."""
    build = [
        "package(default_visibility = [\"//visibility:public\"])",
        "",
        "# Every file of the asset, which each executable below holds in its runfiles.",
        "filegroup(",
        "    name = \"files\",",
        "    srcs = glob([\"dist/**\"], exclude_directories = 1),",
        ")",
    ]
    for name, path in sorted(files.items()):
        build.extend([
            "",
            "filegroup(",
            "    name = %s," % json.encode(name),
            "    srcs = [%s]," % json.encode(path),
            "    data = [\":files\"],",
            ")",
        ])
    rctx.file("BUILD.bazel", "\n".join(build) + "\n")

def _ci_tool_held(rctx, row_name, word, url, auth, served, digest, failures):
    """Downloads url, the row's source `word`, to served, and says whether it served the bytes.

    A source that serves nothing joins failures. Bytes of another digest fail the fetch: they are
    refused by the source that served them, never taken from the next.
    """
    fetched = rctx.download(url = url, output = served, auth = auth, allow_fail = True)
    if not fetched.success:
        failures.append("%s %s" % (word, url))
        rctx.delete(served)
        return False
    if fetched.sha256 != digest:
        fail("ci_tool: %s served %s whose sha256 is %s, and the row %s of .github/ci-tools.yaml pins %s: refusing these bytes, and trying no other source" % (word, url, fetched.sha256, row_name, digest))
    return True

def _ci_tool_ghcr(rctx, row_name, registry, served, digest, failures):
    """Downloads the row's ghcr-mirror copy to served, and says whether it served the bytes.

    The copy is the blob `digest` of the package `registry`, at the address ci_tools_blob_url in
    .github/scripts/ci-tools.sh builds, read with the anonymous pull token ghcr.io answers.
    """
    host, _, path = registry.partition("/")
    blob = "https://%s/v2/%s/blobs/sha256:%s" % (host, path, digest)
    token_url = "https://%s/token?service=%s&scope=repository:%s:pull" % (host, host, path)
    token = _ghcr_pull_token(rctx, token_url)
    if token == None:
        failures.append("ghcr-mirror %s (its pull token request %s answered no token)" % (blob, token_url))
        return False

    # Bazel applies an auth entry to its exact URL alone, so the redirect ghcr.io answers to the
    # store that holds the blob carries no token, as ci-tools.sh follows it.
    auth = {blob: {"type": "pattern", "pattern": "Bearer <password>", "password": token}}
    return _ci_tool_held(rctx, row_name, "ghcr-mirror", blob, auth, served, digest, failures)

def _ci_tool_whole(rctx, row_name, row, registry, strip_prefix):
    """The row's primary, an archive held whole to the digest, extracted at dist/ from strip_prefix."""
    digest = row["digest"]
    primary = row["primary"]
    file_name = primary.rpartition("/")[2]
    archive = "%s/%s" % (_DOWNLOADS, file_name)

    # The archive is kept in the repository cache under its own digest, so a fetch whose cache
    # holds it downloads nothing: a download with a sha256 reads the cache before any URL.
    cached = rctx.download(
        url = "file:///nonexistent/%s-%s" % (digest, file_name),
        output = archive,
        sha256 = digest,
        allow_fail = True,
    )
    if not cached.success:
        # The two sources of the row, in its order, each named by the word every log line and
        # refusal of .github/scripts/ci-tools.sh says: the primary, read with no credential, then
        # the ghcr-mirror copy.
        served = "%s/served-%s" % (_DOWNLOADS, file_name)
        failures = []
        held = _ci_tool_held(rctx, row_name, row.get("primary_source", "primary"), primary, {}, served, digest, failures)
        if not held:
            held = _ci_tool_ghcr(rctx, row_name, registry, served, digest, failures)
        if not held:
            fail("ci_tool: neither source of the row %s of .github/ci-tools.yaml could be downloaded: %s" % (row_name, ", ".join(failures)))

        # A download of the bytes just held, with their digest, stores them in the repository
        # cache, which the next fetch reads above.
        rctx.download(url = "file://%s" % rctx.path(served), output = archive, sha256 = digest)

    # An archive without strip_prefix fails the fetch in extract, whose refusal names the prefix
    # it was given and the top directories the archive does hold.
    rctx.extract(archive = archive, output = "dist", strip_prefix = strip_prefix)
    rctx.delete(_DOWNLOADS)

def _ci_tool_member(rctx, row_name, row, registry, output):
    """The row's mirror_member of the archive mirror_from names, held to the digest, at output."""
    digest = row["digest"]

    # The binary is kept in the repository cache under its own digest, so a fetch whose cache
    # holds it downloads nothing.
    cached = rctx.download(
        url = "file:///nonexistent/%s-%s" % (row_name, digest),
        output = output,
        sha256 = digest,
        executable = True,
        allow_fail = True,
    )
    if cached.success:
        return

    # The two sources of the row, in its order: the archive mirror_from names, the asset the
    # row's own installer reads, whose member is held to the digest; then the ghcr-mirror copy,
    # which holds the member alone. A download of the member with the digest stores it in the
    # repository cache, which the next fetch reads above.
    word = row.get("primary_source", "primary")
    url = row["mirror_from"]
    unpacked = _DOWNLOADS + "/archive"
    failures = []
    if rctx.download_and_extract(url = url, output = unpacked, allow_fail = True).success:
        member = rctx.path("%s/%s" % (unpacked, row["mirror_member"].removeprefix("./")))
        held = rctx.download(url = "file://%s" % member, output = output, sha256 = digest, executable = True, allow_fail = True)
        if not held.success:
            fail("ci_tool: %s %s holds no %s whose sha256 is %s, the digest of the row %s of .github/ci-tools.yaml: refusing it, and trying no other source" % (word, url, row["mirror_member"], digest, row_name))
        rctx.delete(_DOWNLOADS)
        return
    failures.append("%s %s" % (word, url))
    rctx.delete(unpacked)
    served = "%s/served-%s" % (_DOWNLOADS, row_name)
    if not _ci_tool_ghcr(rctx, row_name, registry, served, digest, failures):
        fail("ci_tool: neither source of the row %s of .github/ci-tools.yaml could be downloaded: %s" % (row_name, ", ".join(failures)))
    rctx.download(url = "file://%s" % rctx.path(served), output = output, sha256 = digest, executable = True)
    rctx.delete(_DOWNLOADS)

def _ci_tool_impl(rctx):
    machine = _MACHINE.get(rctx.os.arch)
    if rctx.os.name != "linux" or not machine:
        fail("ci_tool: every row is an asset for Linux on amd64 or arm64, and the host is %s on %s" % (rctx.os.name, rctx.os.arch))
    row_name = rctx.attr.rows.get(machine)
    if not row_name:
        rows = ", ".join(["%s %s" % (row_machine, row) for row_machine, row in sorted(rctx.attr.rows.items())])
        files = {}
        for name in rctx.attr.executables.keys():
            files[name] = "dist/" + name
            rctx.file(files[name], _NO_ROW.format(executable = name, machine = machine, rows = rows), executable = True)
        _ci_tool_build(rctx, files)
        return

    text = rctx.read(rctx.attr.ci_tools)
    row = ci_tools_row(text, row_name)
    if row == None:
        fail("ci_tool: .github/ci-tools.yaml has no row %s" % row_name)
    if not row.get("digest"):
        fail("ci_tool: the row %s of .github/ci-tools.yaml has no digest" % row_name)
    if row.get("second_source") != "ghcr-mirror":
        fail("ci_tool: the row %s of .github/ci-tools.yaml reads its second source with %r, and this rule reads a ghcr-mirror copy alone" % (row_name, row.get("second_source")))
    registry = ci_tools_registry(text)
    if not registry or "/" not in registry:
        fail("ci_tool: .github/ci-tools.yaml names no registry: package <host>/<path>, where the ghcr-mirror copy of the row %s lives" % row_name)

    if row.get("primary") and not row.get("primary_member") and not row.get("mirror_member"):
        _ci_tool_whole(rctx, row_name, row, registry, rctx.attr.strip_prefix.replace("{machine}", machine))
    elif not row.get("primary") and row.get("mirror_from") and row.get("mirror_member"):
        if len(rctx.attr.executables) != 1:
            fail("ci_tool: the row %s of .github/ci-tools.yaml pins one member, %s, so the repository has one executable" % (row_name, row["mirror_member"]))
        _ci_tool_member(rctx, row_name, row, registry, "dist/" + rctx.attr.executables.values()[0])
    else:
        fail("ci_tool: the row %s of .github/ci-tools.yaml is neither shape this rule reads: a primary held whole (primary set, primary_member and mirror_member empty), or one member of the archive mirror_from names (primary empty, mirror_from and mirror_member set)" % row_name)

    files = {}
    for name, path in rctx.attr.executables.items():
        files[name] = "dist/" + path
        if not rctx.path(files[name]).exists:
            fail("ci_tool: the asset of the row %s of .github/ci-tools.yaml holds no %s" % (row_name, path))
    _ci_tool_build(rctx, files)

ci_tool = repository_rule(
    implementation = _ci_tool_impl,
    attrs = {
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The tool manifest whose rows hold the tool's addresses and digests: //:.github/ci-tools.yaml."),
        "executables": attr.string_dict(mandatory = True, doc = "Each executable's target name and its path under dist/: in an archive held whole, below strip_prefix; for a member, the name the member is written under."),
        "rows": attr.string_dict(mandatory = True, doc = "The row of .github/ci-tools.yaml for each machine, amd64 and arm64; on a machine it names no row for, each executable refuses to run."),
        "strip_prefix": attr.string(doc = "The top directory of an archive held whole, whose files go under dist/; {machine} stands for the host's machine as rows names it."),
    },
    doc = "One tool from its row of .github/ci-tools.yaml for the host's machine, held to the row's digest, with a filegroup for each executable.",
)
