"""The repository rule of the tools a test runs: ci_tool.

ci_tool: one tool, from its row of .github/ci-tools.yaml for the host's machine (`rows`), held to
  the row's one `digest`, as bun_toolchain (bazel/bun/repositories.bzl) holds Bun to its rows. The
  row is read with that file's tool_row. What the digest is of decides the fetch:
  - the asset whole (most rows): Bazel's repository cache is checked by digest before any network
    source. On a miss, the row's address (`url` or `primary`) is tried, then its second source,
    the same bytes at `second_url` or the copy in the package `registry:` names (`ghcr-mirror`),
    with the anonymous pull token ghcr.io answers;
  - one member of an archive (`primary_member` of uv, `mirror_member` of jj): the binary is kept
    in the repository cache under its own digest, so a fetch whose cache holds it downloads
    nothing; else the archive is fetched (held to `primary_digest` where the row names one) and
    the member is held to the digest, from the primary, then from the second source.
  A transport failure may try the next source. Successfully downloaded bytes of another digest
  are refused immediately, before extraction, never taken from the next source. A member is
  checked after extraction; an invalid archive or missing or mismatched member also refuses.

  The repository holds the asset under dist/ (or under dist/<into>), a file dist/.root, and one
  filegroup for each of `executables`: the executable, with every file of the asset in its
  runfiles. A target holds one of those in its data and finds it through an environment variable
  its macro sets (bazel/tools/defs.bzl); //bazel/tools:with_tools, the run-under command of every
  test, makes the variable an absolute path and puts the executable's directory first on PATH.

  A machine `rows` names no row for gets the same targets, each executable a script that exits 1
  with one line naming the tool and the machine. A query or build can load and analyse the
  targets, but a test that runs the tool there fails. A machine with a row is fetched as above.
"""

load("//bazel/bun:repositories.bzl", "tool_row")

# rctx.os.arch spells a machine as the JVM does; `rows` names a machine as Debian and Go do.
_MACHINE = {
    "aarch64": "arm64",
    "amd64": "amd64",
    "arm64": "arm64",
    "x86_64": "amd64",
}

def host_machine(rctx, rule):
    """The host's machine, amd64 or arm64, or a failure naming rule: every asset is for Linux."""
    machine = _MACHINE.get(rctx.os.arch)
    if rctx.os.name != "linux" or not machine:
        fail("%s: this repository has an asset for Linux on amd64 and arm64, and the host is %s on %s" % (rule, rctx.os.name, rctx.os.arch))
    return machine

def _registry(text):
    """The package of the ghcr-mirror copies: the manifest's top-level `registry:`."""
    for line in text.splitlines():
        if line.startswith("registry:"):
            return line[len("registry:"):].strip()
    fail("ci_tool: .github/ci-tools.yaml has no registry: line, the package of every ghcr-mirror copy")

def _ghcr_blob(rctx, registry, digest):
    """The address and the headers of the blob `digest` in the package `registry`."""
    host, _, path = registry.partition("/")
    token_file = "ghcr-token.json"
    fetched = rctx.download(
        url = "https://%s/token?scope=repository:%s:pull&service=%s" % (host, path, host),
        output = token_file,
        allow_fail = True,
    )
    if not fetched.success:
        return None
    token = json.decode(rctx.read(token_file)).get("token", "")
    rctx.delete(token_file)
    return struct(
        url = "https://%s/v2/%s/blobs/sha256:%s" % (host, path, digest),
        headers = {"Authorization": ["Bearer " + token]},
    )

def _download(rctx, url, output, digest = "", executable = False, headers = {}):
    """Download one source; only transport failure returns False, never a digest mismatch."""
    if digest:
        cached = rctx.download(
            url = "file:///nonexistent/ci-tool-%s" % digest,
            output = output,
            sha256 = digest,
            executable = executable,
            allow_fail = True,
        )
        if cached.success:
            return True

    # With sha256 and allow_fail together, Bazel reports both transport and digest failures as
    # success = False. Transfer one source without an expected hash, then compare its computed
    # sha256 before admitting bytes to the repository or trying another source.
    staged = "ci-tool-download"
    fetched = rctx.download(url = url, output = staged, headers = headers, allow_fail = True)
    if not fetched.success:
        rctx.delete(staged)
        return False
    if digest and fetched.sha256 != digest:
        fail("ci_tool: %s served sha256 %s, expected %s" % (url, fetched.sha256, digest))

    # A checksum-bound local download stores the verified bytes in Bazel's repository cache.
    # An unpinned container is still checked against its row's member digest after extraction.
    rctx.download(
        url = "file://%s" % rctx.path(staged),
        output = output,
        sha256 = digest or fetched.sha256,
        executable = executable,
    )
    rctx.delete(staged)
    return True

def _fetch_whole(rctx, row_name, row, registry, url, output, archive_type, strip_prefix):
    """The asset whose digest is the row's, extracted at output (or written there, for a file)."""
    digest = row["digest"]
    urls = [url] + ([row["second_url"]] if row.get("second_url") and not row.get("second_member") else [])
    attempts = [struct(url = address, headers = {}) for address in urls]
    if row.get("second_source") == "ghcr-mirror":
        attempts.append(None)
    failures = []
    # Keep the primary address's filename so Bazel can infer the archive type for a mirror blob
    # whose address has no extension. An explicit archive_type still takes precedence.
    asset = "ci-tool-asset/" + url.rpartition("/")[2]
    for attempt in attempts:
        if attempt == None:
            attempt = _ghcr_blob(rctx, registry, digest)
            if attempt == None:
                failures.append("the ghcr.io token for " + registry)
                continue
        if _download(rctx, attempt.url, output if archive_type == "file" else asset, digest = digest, executable = archive_type == "file", headers = attempt.headers):
            if archive_type != "file":
                rctx.download_and_extract(url = "file://%s" % rctx.path(asset), output = output, sha256 = digest, type = archive_type, strip_prefix = strip_prefix)
                rctx.delete("ci-tool-asset")
            return
        failures.append(attempt.url)
    fail("ci_tool: no source of the row %s of .github/ci-tools.yaml served the bytes whose sha256 is %s: %s" % (row_name, digest, ", ".join(failures)))

def _fetch_member(rctx, row_name, row, registry, url, member, output):
    """The member whose digest is the row's, at output."""
    digest = row["digest"]
    cached = rctx.download(url = "file:///nonexistent/%s-%s" % (row_name, digest), output = output, sha256 = digest, executable = True, allow_fail = True)
    if cached.success:
        return
    sources = [struct(url = url, sha256 = row.get("primary_digest", ""), member = member, type = "")]
    if row.get("second_url"):
        second = row["second_url"]
        sources.append(struct(url = second, sha256 = "", member = row.get("second_member", ""), type = "zip" if second.endswith(".whl") else ""))
    failures = []
    for source in sources:
        archive = "ci-tool-asset/" + source.url.rpartition("/")[2]
        if not _download(rctx, source.url, archive, digest = source.sha256):
            failures.append(source.url)
            continue
        rctx.download_and_extract(url = "file://%s" % rctx.path(archive), output = "archive", sha256 = source.sha256, type = source.type)
        rctx.delete("ci-tool-asset")
        held = rctx.download(url = "file://%s" % rctx.path("archive/" + source.member), output = output, sha256 = digest, executable = True, allow_fail = True)
        rctx.delete("archive")
        if not held.success:
            fail("ci_tool: %s holds no %s whose sha256 is %s, the digest of the row %s of .github/ci-tools.yaml" % (source.url, source.member, digest, row_name))
        return
    if row.get("second_source") == "ghcr-mirror":
        blob = _ghcr_blob(rctx, registry, digest)
        if blob != None:
            if _download(rctx, blob.url, output, digest = digest, executable = True, headers = blob.headers):
                return
            failures.append(blob.url)
        else:
            failures.append("the ghcr.io token for " + registry)
    fail("ci_tool: no source of the row %s of .github/ci-tools.yaml served the member %s whose sha256 is %s: %s" % (row_name, member, digest, ", ".join(failures)))

# The executable of a machine no row is named for: one line naming the tool and the machine.
_NO_ROW = """#!/bin/sh
echo "ci_tool {repository}: no row of .github/ci-tools.yaml gives {executable} for {machine} (its rows: {rows}), so it runs on no {machine} machine" >&2
exit 1
"""

def _write_build(rctx, files):
    """The BUILD file of the repository: one filegroup for each of `executables`, at files[name]."""
    build = [
        "package(default_visibility = [\"//visibility:public\"])",
        "",
        "# Every file of the asset, which each executable below holds in its runfiles.",
        "filegroup(",
        "    name = \"files\",",
        "    srcs = glob([\"dist/**\"], exclude_directories = 1),",
        ")",
        "",
        "# The directory of the asset: dist/.root, whose dirname a variable of bazel/tools/defs.bzl",
        "# names.",
        "filegroup(",
        "    name = \"root\",",
        "    srcs = [\"dist/.root\"],",
        "    data = [\":files\"],",
        ")",
    ]
    for name in rctx.attr.executables.keys():
        build.extend([
            "",
            "filegroup(",
            "    name = \"%s\"," % name,
            "    srcs = [\"%s\"]," % files[name],
            "    data = [\":files\"],",
            ")",
        ])
    rctx.file("BUILD.bazel", "\n".join(build) + "\n")

def _no_row(rctx, machine):
    """The repository of a machine no row is named for: each executable a script that refuses."""
    files = {}
    for name in rctx.attr.executables.keys():
        files[name] = "dist/" + name
        rctx.file(files[name], _NO_ROW.format(
            repository = rctx.attr.name,
            executable = name,
            machine = machine,
            rows = ", ".join(["%s %s" % (row_machine, row) for row_machine, row in rctx.attr.rows.items()]),
        ), executable = True)
    rctx.file("dist/.root", "no row for %s\n" % machine)
    _write_build(rctx, files)

def _at(path, version, asset, machine):
    return path.replace("{version}", version).replace("{asset}", asset).replace("{machine}", machine)

def _ci_tool_impl(rctx):
    machine = host_machine(rctx, "ci_tool")
    row_name = rctx.attr.rows.get(machine)
    if not row_name:
        _no_row(rctx, machine)
        return
    text = rctx.read(rctx.attr.ci_tools)
    row = tool_row(text, row_name)
    if not row or not row.get("version") or not row.get("digest"):
        fail("ci_tool: .github/ci-tools.yaml has no row %s with a version and a digest" % row_name)
    version = row["version"]
    if rctx.attr.version_file:
        pinned = rctx.read(rctx.attr.version_file).strip()
        if pinned != rctx.attr.version_prefix + version:
            fail("ci_tool: the row %s of .github/ci-tools.yaml is version %s, and %s pins %s" % (row_name, version, rctx.attr.version_file.name, pinned))

    url = row.get("url") or row.get("primary") or row.get("mirror_from")
    if not url:
        fail("ci_tool: the row %s of .github/ci-tools.yaml names no address: no url, primary or mirror_from" % row_name)

    # The asset's name: its address's last part, less its archive's extension, which is the top
    # directory of most release archives.
    asset = url.rpartition("/")[2]
    for extension in (".tar.gz", ".tar.xz", ".tar.zst", ".tgz", ".zip"):
        if asset.endswith(extension):
            asset = asset[:-len(extension)]
            break

    dist = "dist/" + _at(rctx.attr.into, version, asset, machine) if rctx.attr.into else "dist"
    member = row.get("primary_member") or row.get("mirror_member")
    registry = _registry(text)
    if member:
        if len(rctx.attr.executables) != 1:
            fail("ci_tool %s: the row %s pins one member, %s, so the repository has one executable" % (rctx.attr.name, row_name, member))
        _fetch_member(rctx, row_name, row, registry, url, member, dist + "/" + _at(rctx.attr.executables.values()[0], version, asset, machine))
    elif rctx.attr.archive_type == "file":
        if len(rctx.attr.executables) != 1:
            fail("ci_tool %s: the row %s pins one file, so the repository has one executable" % (rctx.attr.name, row_name))
        _fetch_whole(rctx, row_name, row, registry, url, dist + "/" + _at(rctx.attr.executables.values()[0], version, asset, machine), "file", "")
    else:
        _fetch_whole(rctx, row_name, row, registry, url, dist, rctx.attr.archive_type, _at(rctx.attr.strip_prefix, version, asset, machine))
    rctx.file("dist/.root", "%s %s %s\n" % (row_name, version, row["digest"]))

    files = {}
    for name, path in rctx.attr.executables.items():
        files[name] = dist + "/" + _at(path, version, asset, machine)
        if not rctx.path(files[name]).exists:
            fail("ci_tool %s: the row %s's asset holds no %s" % (rctx.attr.name, row_name, files[name]))
    _write_build(rctx, files)

ci_tool = repository_rule(
    implementation = _ci_tool_impl,
    attrs = {
        "archive_type": attr.string(doc = "The archive's type where its address does not say it (`tar.gz`, `zip`), or `file` for an asset that is the executable itself."),
        "ci_tools": attr.label(default = "//:.github/ci-tools.yaml", allow_single_file = True, doc = "The tool manifest."),
        "executables": attr.string_dict(mandatory = True, doc = "Each target's name and the path of its executable in the asset; `{version}` stands for the row's version."),
        "into": attr.string(doc = "The directory under dist/ the asset is placed in, where a variable names the directory above it; `{version}` stands for the row's version."),
        "rows": attr.string_dict(mandatory = True, doc = "The row of .github/ci-tools.yaml for each machine, amd64 and arm64."),
        "strip_prefix": attr.string(doc = "The archive's top directory, which the asset is taken from; `{version}` stands for the row's version, `{asset}` for the last part of its address less the archive's extension, and `{machine}` for the host's machine as `rows` names it."),
        "version_file": attr.label(allow_single_file = True, doc = "A file that pins the tool too, which must hold version_prefix and the row's version."),
        "version_prefix": attr.string(doc = "What version_file holds before the version."),
    },
    doc = "One tool from its row of .github/ci-tools.yaml, held to the row's digest.",
)
