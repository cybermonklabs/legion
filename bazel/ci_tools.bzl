"""The reader of .github/ci-tools.yaml for Bazel's repository rules, and the rule that fetches a
release tarball of one of its rows.

ci_tools_row: the fields of one row of the manifest, which bun_toolchain
  (bazel/bun/repositories.bzl) and ci_tools_archive read.
ci_tools_registry: the package the manifest's `registry:` line names, where every ghcr-mirror copy
  lives.
ci_tools_archive: a row's release tarball, extracted, from its GitHub release or else from its copy
  in that package, each held to the row's one digest, as .github/scripts/ci-tools.sh holds every
  install a CI job makes: an hour of 504s on GitHub's release assets otherwise holds every merge.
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

def ghcr_pull_token(rctx, url, downloads = None):
    """The anonymous pull token the token request `url` answers, or None where it answers none.

    The package is public to read, but ghcr.io refuses a blob without a bearer; this is the
    request ci_tools_ghcr_token in .github/scripts/ci-tools.sh makes with its defaults.
    `downloads` is the caller's scratch directory, which it deletes when it is done.
    """
    answer = "%s/ghcr-token.json" % (downloads or _DOWNLOADS)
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
            token = ghcr_pull_token(rctx, token_url)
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
