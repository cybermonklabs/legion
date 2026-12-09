"""The repository rule of the tools a test runs: ci_tool.

ci_tool: one tool, from its row of .github/ci-tools.yaml for the host's machine (`rows`), held to
  the row's one `digest`, as bun_toolchain (bazel/bun/repositories.bzl) holds Bun to its rows. The
  row is read with that file's tool_row, a `tools:` row and a `pins:` row alike. What the digest is
  of decides the fetch:
  - the asset whole (most rows): one download of the row's address (`url` of a pin, `primary` of
    a tools row) with that sha256, which Bazel's repository cache, and the bucket's remote
    downloader where a run names one, serve before any network source; a tools row whose primary
    does not serve it is read from its second source, the same bytes at `second_url`, or the copy
    in the package `registry:` names (`ghcr-mirror`), with the anonymous pull token ghcr.io
    answers;
  - one member of an archive (`primary_member` of uv, `mirror_member` of jj): the binary is kept
    in the repository cache under its own digest, so a fetch whose cache holds it downloads
    nothing; else the archive is fetched (held to `primary_digest` where the row names one) and the
    member is held to the digest, from the primary, then from the second source.
  Bytes of another digest are refused by the source that served them, never taken from the next.

  The repository holds the asset under dist/ (or under dist/<into>), a file dist/.root, and one
  filegroup for each of `executables`: the executable, with every file of the asset in its
  runfiles. A target holds one of those in its data and finds it through an environment variable
  its macro sets (bazel/tools/defs.bzl); //bazel/tools:with_tools, the run-under command of every
  test, makes the variable an absolute path and puts the executable's directory first on PATH.

  A machine `rows` names no row for (omp on arm64: its publisher builds no Linux arm64 asset) gets
  the same targets, each executable a script that exits 1 with one line naming the tool and the
  machine. So a query or a build on that machine loads and analyses every target that holds the
  tool, which a whole-tree query of the lint job does, and only a test that runs the tool there
  fails; such a test runs in a configuration of the machine that has the row
  (.github/ci/configurations.json). A machine with a row is fetched as above.

  A native checker (`native_checker`) requires its four Linux/Darwin amd64/arm64 release rows
  before any one is fetched, and only a repository with Darwin rows fetches on macOS. Preparation
  records the resolved executable's SHA-256, the archive digest, the source that served it and
  the execution platform in resolution.v1.json, with what identifies the release
  (`checker_identity`): the executable's version command, whose output names the row's version,
  or, for jv, which prints module build information instead, a real schema execution that allows
  one instance and refuses another.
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

# Only repositories with explicit Darwin rows accept Darwin. Linux-only repositories keep
# host_machine's refusal, including bazel/deb and bazel/playwright.
def _tool_machine(rctx):
    if not any([key.startswith("darwin-") for key in rctx.attr.rows]):
        return host_machine(rctx, "ci_tool")
    machine = _MACHINE.get(rctx.os.arch)
    if rctx.os.name == "linux" and machine:
        return machine
    if rctx.os.name in ("mac os x", "darwin") and machine:
        return "darwin-" + machine
    fail("ci_tool: no asset for %s on %s" % (rctx.os.name, rctx.os.arch))

_CHECKER_PLATFORMS = ("amd64", "arm64", "darwin-amd64", "darwin-arm64")

def _validate_checker_rows(rctx, text):
    """Reject incomplete checker declarations before downloading any platform's asset."""
    if sorted(rctx.attr.rows) != sorted(_CHECKER_PLATFORMS):
        fail("ci_tool %s: native_checker requires exactly these row keys: %s" % (rctx.attr.name, ", ".join(_CHECKER_PLATFORMS)))
    names = rctx.attr.rows.values()
    if len({name: True for name in names}) != len(names):
        fail("ci_tool %s: each checker platform requires a distinct row" % rctx.attr.name)
    versions = {}
    records = [line[len("  - name: "):].strip() for line in text.splitlines() if line.startswith("  - name: ")]
    for name in names:
        count = len([record for record in records if record == name])
        if count != 1:
            fail("ci_tool %s: required row %s occurs %s times in .github/ci-tools.yaml, expected once" % (rctx.attr.name, name, count))
        row = tool_row(text, name)
        version = row.get("version", "")
        parts = version.split(".")
        if len(parts) != 3 or any([not part or (len(part) > 1 and part.startswith("0")) or any([digit not in "0123456789" for digit in part.elems()]) for part in parts]):
            fail("ci_tool %s: required row %s has invalid release version %r" % (rctx.attr.name, name, version))
        versions[version] = True
        url = row.get("url") or row.get("primary") or ""
        if not url.startswith("https://") or len(url.split("/")) < 4 or not url.split("/")[2] or version not in url or any([char in url for char in (" ", "\t", "\r", "\n", "#", "?")]):
            fail("ci_tool %s: required row %s needs an HTTPS release URL containing version %s" % (rctx.attr.name, name, version))
        digest = row.get("digest", "")
        if len(digest) != 64 or any([char not in "0123456789abcdef" for char in digest.elems()]):
            fail("ci_tool %s: required row %s needs a 64-character lower-case SHA-256" % (rctx.attr.name, name))
        if row.get("primary_member") or row.get("mirror_member"):
            fail("ci_tool %s: native checker row %s must pin the whole release archive" % (rctx.attr.name, name))
    if len(versions) != 1:
        fail("ci_tool %s: all checker rows must have the same version" % rctx.attr.name)
    if not rctx.attr.executables:
        fail("ci_tool %s: native_checker requires an executable member" % rctx.attr.name)

# The schema execution that identifies a checker printing no release version (jv), the documents
# tools/citoolsproof's wfJVSmoke runs: the schema allows the first instance, which jv answers with
# status 0, and refuses the second, which jv answers with status 1, its status for an instance that
# fails (a usage error is 2).
_SCHEMA_EXECUTION = {
    "schema.json": "{\"required\":[\"name\"]}",
    "allowed.json": "{\"name\":\"jv\"}",
    "refused.json": "{}",
}

def _version_identity(rctx, path, executable, row, environment):
    """The executable's version command, whose output must name the row's release version."""
    checked = rctx.execute([str(executable), "--version"], environment = environment)
    tokens = [token for token in (checked.stdout + " " + checked.stderr).replace(",", " ").replace("\n", " ").replace("\r", " ").replace("\t", " ").split(" ") if token]
    if checked.return_code or (row["version"] not in tokens and "v" + row["version"] not in tokens):
        fail("ci_tool %s: %s did not report version %s:\n%s%s" % (rctx.attr.name, path, row["version"], checked.stdout, checked.stderr))
    if str(rctx.path(".")) in checked.stdout + checked.stderr:
        fail("ci_tool %s: version output contains a repository preparation path" % rctx.attr.name)
    return {
        "identity": "version_command",
        "version_command": [path, "--version"],
        "version_stdout": checked.stdout,
        "version_stderr": checked.stderr,
    }

def _schema_identity(rctx, path, executable, environment):
    """The executable's real schema execution: the allowed instance passes, the refused one fails.

    The record keeps each command and its exit status, not the streams: jv names the schema by its
    absolute file:// address, a path of this preparation.
    """
    probe = "_schema_execution"
    for name, body in _SCHEMA_EXECUTION.items():
        rctx.file(probe + "/" + name, body + "\n", executable = False)
    cases = {}
    for case, expected in (("allowed", 0), ("refused", 1)):
        arguments = ["schema.json", case + ".json"]
        checked = rctx.execute([str(executable)] + arguments, environment = environment, working_directory = probe)
        if checked.return_code != expected:
            fail("ci_tool %s: %s exited %d on the %s instance of its schema execution, not %d:\n%s%s" % (rctx.attr.name, path, checked.return_code, case, expected, checked.stdout, checked.stderr))
        cases[case] = {
            "command": [path] + arguments,
            "instance": _SCHEMA_EXECUTION[case + ".json"],
            "exit_code": checked.return_code,
        }
    rctx.delete(probe)
    return {
        "identity": "schema_execution",
        "schema_execution": {
            "schema": _SCHEMA_EXECUTION["schema.json"],
            "allowed": cases["allowed"],
            "refused": cases["refused"],
        },
    }

def _checker_resolution(rctx, row_name, row, url, source, machine, files, members):
    """Record native acquisition, executable bytes and what identifies the release."""
    sha256sum = rctx.which("sha256sum")
    shasum = rctx.which("shasum") if not sha256sum else None
    if not sha256sum and not shasum:
        fail("ci_tool: executable integrity requires sha256sum or shasum")
    rctx.file("_version_home/.keep", "", executable = False)
    home = str(rctx.path("_version_home"))
    environment = {name: None for name in rctx.os.environ} | {
        "PATH": "",
        "LANG": "C",
        "LC_ALL": "C",
        "HOME": home,
        "XDG_DATA_HOME": home + "/data",
        "XDG_CONFIG_HOME": home + "/config",
        "XDG_CACHE_HOME": home + "/cache",
    }
    executables = {}
    for name, path in files.items():
        executable = rctx.path(path)
        if rctx.attr.checker_identity == "schema_execution":
            identity = _schema_identity(rctx, path, executable, environment)
        else:
            identity = _version_identity(rctx, path, executable, row, environment)
        hashed = rctx.execute(([str(sha256sum)] if sha256sum else [str(shasum), "-a", "256"]) + [str(executable)], environment = environment)
        digest = hashed.stdout.strip().split(" ")[0]
        if hashed.return_code or len(digest) != 64 or any([char not in "0123456789abcdef" for char in digest.elems()]):
            fail("ci_tool %s: cannot hash executable %s: %s" % (rctx.attr.name, path, hashed.stderr))
        executables[name] = {
            "label": "@@%s//:%s" % (rctx.name, name),
            "archive_member": members[name],
            "path": path,
            "sha256": digest,
        } | identity
    rctx.delete("_version_home")
    os = "linux" if machine in ("amd64", "arm64") else "darwin"
    cpu = _MACHINE[rctx.os.arch]
    rctx.file("resolution.v1.json", json.encode_indent({
        "schema": "legion.tool-resolution.v1",
        "schema_version": 1,
        "repository": rctx.name,
        "manifest": str(rctx.attr.ci_tools),
        "row": row_name,
        "declared_platform_rows": dict(rctx.attr.rows),
        "host": {"os": os, "cpu": cpu, "platform": os + "-" + cpu},
        "version": row["version"],
        "declared_url": url,
        "source_url": source.url,
        "source_kind": source.kind,
        "archive_sha256": row["digest"],
        "executables": executables,
    }, indent = "  ") + "\n", executable = False)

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

def _fetch_whole(rctx, row_name, row, registry, url, output, archive_type, strip_prefix):
    """The asset whose digest is the row's, extracted at output (or written there, for a file)."""
    digest = row["digest"]
    urls = [url] + ([row["second_url"]] if row.get("second_url") and not row.get("second_member") else [])

    # A checker records the address that served the bytes, not the first address of an opaque
    # multi-URL fallback. Every other ci_tool keeps its one fetch of every address.
    attempts = [
        struct(urls = [candidate], headers = {}, kind = "declared" if index == 0 else "second_url")
        for index, candidate in enumerate(urls)
    ] if rctx.attr.native_checker else [struct(urls = urls, headers = {}, kind = "declared")]
    if row.get("second_source") == "ghcr-mirror":
        attempts.append(struct(urls = None, headers = None, kind = "ghcr-mirror"))
    failures = []
    for attempt in attempts:
        headers = attempt.headers
        attempt_urls = attempt.urls
        if attempt_urls == None:
            blob = _ghcr_blob(rctx, registry, digest)
            if blob == None:
                failures.append("the ghcr.io token for " + registry)
                continue
            attempt_urls = [blob.url]
            headers = blob.headers
        if archive_type == "file":
            fetched = rctx.download(url = attempt_urls, output = output, sha256 = digest, executable = True, headers = headers, allow_fail = True)
        else:
            fetched = rctx.download_and_extract(url = attempt_urls, output = output, sha256 = digest, type = archive_type, strip_prefix = strip_prefix, headers = headers, allow_fail = True)
        if fetched.success:
            return struct(url = attempt_urls[0], kind = attempt.kind)
        failures.extend(attempt_urls)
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
        fetched = rctx.download_and_extract(url = source.url, output = "archive", sha256 = source.sha256, type = source.type, allow_fail = True)
        if not fetched.success:
            failures.append(source.url)
            rctx.delete("archive")
            continue
        held = rctx.download(url = "file://%s" % rctx.path("archive/" + source.member), output = output, sha256 = digest, executable = True, allow_fail = True)
        rctx.delete("archive")
        if not held.success:
            fail("ci_tool: %s holds no %s whose sha256 is %s, the digest of the row %s of .github/ci-tools.yaml" % (source.url, source.member, digest, row_name))
        return
    if row.get("second_source") == "ghcr-mirror":
        blob = _ghcr_blob(rctx, registry, digest)
        if blob != None:
            fetched = rctx.download(url = blob.url, output = output, sha256 = digest, executable = True, headers = blob.headers, allow_fail = True)
            if fetched.success:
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
    if rctx.attr.native_checker:
        build.extend(["", "exports_files([\"resolution.v1.json\"])"])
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

def _ci_tool_impl(rctx):
    text = rctx.read(rctx.attr.ci_tools)
    if rctx.attr.native_checker:
        _validate_checker_rows(rctx, text)
    elif rctx.attr.checker_identity != "version_command":
        fail("ci_tool %s: checker_identity names how a native checker is identified, so it requires native_checker" % rctx.attr.name)
    machine = _tool_machine(rctx)
    row_name = rctx.attr.rows.get(machine)
    if not row_name:
        _no_row(rctx, machine)
        return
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

    def at(path):
        return path.replace("{version}", version).replace("{asset}", asset).replace("{machine}", machine)

    dist = "dist/" + at(rctx.attr.into) if rctx.attr.into else "dist"
    member = row.get("primary_member") or row.get("mirror_member")
    registry = _registry(text)
    source = None
    if member:
        if len(rctx.attr.executables) != 1:
            fail("ci_tool %s: the row %s pins one member, %s, so the repository has one executable" % (rctx.attr.name, row_name, member))
        _fetch_member(rctx, row_name, row, registry, url, member, dist + "/" + at(rctx.attr.executables.values()[0]))
    elif rctx.attr.archive_type == "file":
        if len(rctx.attr.executables) != 1:
            fail("ci_tool %s: the row %s pins one file, so the repository has one executable" % (rctx.attr.name, row_name))
        source = _fetch_whole(rctx, row_name, row, registry, url, dist + "/" + at(rctx.attr.executables.values()[0]), "file", "")
    else:
        source = _fetch_whole(rctx, row_name, row, registry, url, dist, rctx.attr.archive_type, at(rctx.attr.strip_prefix))
    rctx.file("dist/.root", "%s %s %s\n" % (row_name, version, row["digest"]))

    files = {}
    members = {}
    for name, path in rctx.attr.executables.items():
        files[name] = dist + "/" + at(path)
        members[name] = (at(rctx.attr.strip_prefix).rstrip("/") + "/" if rctx.attr.strip_prefix else "") + at(path)
        if not rctx.path(files[name]).exists:
            fail("ci_tool %s: the row %s's asset holds no %s" % (rctx.attr.name, row_name, files[name]))
    if rctx.attr.native_checker:
        _checker_resolution(rctx, row_name, row, url, source, machine, files, members)
    _write_build(rctx, files)

ci_tool = repository_rule(
    implementation = _ci_tool_impl,
    attrs = {
        "archive_type": attr.string(doc = "The archive's type where its address does not say it (`tar.gz`, `zip`), or `file` for an asset that is the executable itself."),
        "checker_identity": attr.string(default = "version_command", values = ["version_command", "schema_execution"], doc = "What identifies a native checker's release besides its archive digest: `version_command`, whose output names the row's version, or `schema_execution`, for jv, which prints module build information and no release version."),
        "ci_tools": attr.label(default = "//:.github/ci-tools.yaml", allow_single_file = True, doc = "The tool manifest."),
        "executables": attr.string_dict(mandatory = True, doc = "Each target's name and the path of its executable in the asset; `{version}` stands for the row's version."),
        "into": attr.string(doc = "The directory under dist/ the asset is placed in, where a variable names the directory above it; `{version}` stands for the row's version."),
        "native_checker": attr.bool(doc = "Require complete Linux/Darwin amd64/arm64 release rows, and record each resolved executable's bytes and identity in resolution.v1.json."),
        "rows": attr.string_dict(mandatory = True, doc = "The row of .github/ci-tools.yaml for each machine: amd64 and arm64 on Linux, and darwin-amd64 and darwin-arm64 on macOS."),
        "strip_prefix": attr.string(doc = "The archive's top directory, which the asset is taken from; `{version}` stands for the row's version, `{asset}` for the last part of its address less the archive's extension, and `{machine}` for the host's machine as `rows` names it."),
        "version_file": attr.label(allow_single_file = True, doc = "A file that pins the tool too, which must hold version_prefix and the row's version."),
        "version_prefix": attr.string(doc = "What version_file holds before the version."),
    },
    doc = "One tool from its row of .github/ci-tools.yaml, held to the row's digest.",
)
