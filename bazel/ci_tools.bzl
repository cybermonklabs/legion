"""The repository rules that fetch the tools tests run as declared inputs, and the worker image
ships, each held to a digest a file of this repository pins.

ci_tools_row: the fields of one row of .github/ci-tools.yaml, which bun_toolchain
  (bazel/bun/repositories.bzl) and ci_tools_archive read.
ci_tools_registry: the package the manifest's `registry:` line names, where every ghcr-mirror copy
  lives.
ci_tools_archive: a row's asset, from each source the row names, in the row's order, each held to
  the row's one digest, as .github/scripts/ci-tools.sh holds every install a CI job makes: an hour
  of 504s on GitHub's release assets otherwise holds every merge. An archive is extracted (tar.gz,
  tgz, tar.xz, tar.zst or zip); a single-file asset, or the member of an archive a row's digest is
  of (jj), is written as one executable. An archive a member is taken out of is first held to the
  row's `primary_digest`, so no unverified archive is extracted. With `member`, it writes another
  file of the archive the row's primary serves (uvx, beside the uv the row's digest is of), held
  through that archive's `primary_digest` alone. A row that names a `version_file` takes its
  version from that file, as every reader of the manifest does.
pinned_release_archive: an asset whose one source is its release, at the address and with the
  digest the `no_second_source` entry of .github/ci-tools.yaml that names its pin file holds
  (Oh My Pi: .omp-pin).
npm_pinned_tarball: an npm package at the version a pin file names (Claude Code's .claude-code-pin,
  Codex's .codex-pin), held to its registry integrity.
source_manifest_archive: a source archive a JSON manifest names by URL and SHA-256, kept whole and
  unextracted, for a build action that checks and builds it (the leak guard's push recorder:
  .github/actions/install-strace/source.json, which install.sh reads too, so it stays the one pin).

Each repository writes ci_tools_row.txt at its root, one line naming what it holds: a tool entry
(bazel/tools/defs.bzl) names that file where it needs the repository's own directory (QUINT_HOME).
bazel/ci-tools-archive.test.sh runs these rules in a Bazel of their own against a loopback server.
"""

def _manifest_items(text, key):
    """The items of the top-level list `key:` of .github/ci-tools.yaml, each its fields as strings.

    An item starts at a `  - ` line under `key:` and holds flat `key: value` lines indented four
    spaces; its first field may sit on the dash line or below it, as the manifest's first row,
    which opens with a comment, has it. A line indented further is a folded value's text (an
    entry's `why`), which no reader here takes. Starlark has no YAML reader, and an item of another
    shape fails its caller's fetch by name.
    """
    items = []
    inside = False
    for line in text.splitlines():
        if line.startswith(key + ":"):
            inside = True
            continue
        if not inside:
            continue
        if line and not line.startswith(" ") and not line.startswith("#"):
            break
        if line.startswith("  - "):
            items.append({})
            line = "    " + line[len("  - "):]
        if not items:
            continue
        stripped = line.strip()
        if not line.startswith("    ") or line.startswith("     ") or stripped.startswith("#") or ":" not in stripped:
            continue
        field, _, value = stripped.partition(":")
        items[-1][field.strip()] = value.strip().strip("\"")
    return items

def ci_tools_row(text, name):
    """The fields of the row `name` under tools: in .github/ci-tools.yaml, as strings, or None."""
    for fields in _manifest_items(text, "tools"):
        if fields.get("name") == name:
            return fields
    return None

def ci_tools_registry(text):
    """The value of the top-level `registry:` line of .github/ci-tools.yaml, or None.

    The manifest names the package every ghcr-mirror copy lives in once for all its rows
    (ghcr.io/cybermonklabs/legion/ci).
    """
    for line in text.splitlines():
        if line.startswith("registry:"):
            return line[len("registry:"):].strip().strip("\"") or None
    return None

# The directory of the repository the downloads go to, deleted once the asset is laid out.
_DOWNLOADS = "_ci_tools_downloads"

# The archive kinds repository_ctx.extract reads by their file name, which is how an asset is told
# from a single file: every other asset is the tool itself.
_ARCHIVES = (".tar.gz", ".tgz", ".tar.xz", ".txz", ".tar.zst", ".tzst", ".zip", ".whl")

# The sources a row reads at an address it writes out: its primary (`primary`, with
# `primary_member`), or a second source (`second_url`, with `second_member`).
_URL_SOURCES = ("github-release", "pypi", "pulumi-releases", "helm-releases", "nodejs-dist")

def _base_name(url):
    return url.rpartition("/")[2]

def _is_archive(file_name):
    for suffix in _ARCHIVES:
        if file_name.endswith(suffix) and file_name != suffix:
            return True
    return False

def _expand(template, version):
    """template with each {version} replaced: no other brace is read, so BUILD text keeps its dicts."""
    return template.replace("{version}", version)

def _member_path(member):
    return member[2:] if member.startswith("./") else member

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

def _row_sides(row, name, registry):
    """The row's sources in its order, each a struct of the word every log line and refusal of
    .github/scripts/ci-tools.sh names it by, the address, the member of what it serves that the
    digest is of ("" for the bytes whole), the digest of what it serves where the row pins one
    beside its digest, the file name what it serves is kept under, and its ghcr token request."""
    digest = row["digest"]
    sides = []
    primary = row.get("primary", "")
    second = row.get("second_source", "")
    mirror_from = row.get("mirror_from", "")
    mirror_member = row.get("mirror_member", "")
    if primary:
        if row.get("primary_source") not in _URL_SOURCES:
            fail("ci_tools_archive: the row %s of .github/ci-tools.yaml reads its primary with %r, and this rule reads %s" % (name, row.get("primary_source"), ", ".join(_URL_SOURCES)))
        member = row.get("primary_member", "")
        if member and not row.get("primary_digest"):
            # The archive is extracted before the member is held to the row's digest, so the
            # archive itself must be held to a digest first.
            fail("ci_tools_archive: the row %s of .github/ci-tools.yaml takes %s out of %s and pins no primary_digest for that archive, which would be extracted unverified" % (name, member, primary))
        sides.append(struct(word = row["primary_source"], url = primary, member = member, served_digest = row.get("primary_digest", ""), file = _base_name(primary), token = ""))
    if second == "ghcr-mirror":
        if not registry or "/" not in registry:
            fail("ci_tools_archive: .github/ci-tools.yaml names no registry: package <host>/<path>, where the ghcr-mirror copy of the row %s lives" % name)
        host, _, path = registry.partition("/")

        # The copy holds the bytes the digest is of: the member, where the row names one, and the
        # asset whole otherwise, so it keeps that one's file name.
        sides.append(struct(
            word = second,
            url = "https://%s/v2/%s/blobs/sha256:%s" % (host, path, digest),
            member = "",
            served_digest = "",
            file = _base_name(_member_path(mirror_member)) if mirror_member else _base_name(mirror_from),
            token = "https://%s/token?service=%s&scope=repository:%s:pull" % (host, host, path),
        ))
    elif second in _URL_SOURCES:
        second_url = row.get("second_url", "")
        sides.append(struct(word = second, url = second_url, member = row.get("second_member", ""), served_digest = "", file = _base_name(second_url), token = ""))
    else:
        fail("ci_tools_archive: the row %s of .github/ci-tools.yaml reads its second source with %r, and this rule reads ghcr-mirror or %s" % (name, second, ", ".join(_URL_SOURCES)))
    return sides

def _fetch_row(rctx, row, name, held, executable, registry):
    """Writes the bytes the row's digest is of at `held`, from the first of the row's sources that
    serves them. Bytes of another digest are refused by the source that served them, never taken
    from the next, and a download with the digest stores them in the repository cache."""
    digest = row["digest"]
    failures = []
    for side in _row_sides(row, name, registry):
        served = "%s/served-%s" % (_DOWNLOADS, side.file or "asset")
        auth = {}
        if side.token:
            # Bazel applies an auth entry to its exact URL alone, so the redirect ghcr.io answers
            # to the store that holds the blob carries no token, as ci-tools.sh follows it.
            token = _ghcr_pull_token(rctx, side.token)
            if token == None:
                failures.append("%s %s (its pull token request %s answered no token)" % (side.word, side.url, side.token))
                continue
            auth = {side.url: {"type": "pattern", "pattern": "Bearer <password>", "password": token}}
        # Where the row knows the served bytes' sha256 (the asset is the pinned file, or its
        # primary_digest names the archive), the download is held to it: Bazel fetches a plain
        # http address only with a checksum, and keeps the bytes in the repository cache. A
        # checked download fails alike for a source that is down and one that serves other bytes,
        # so a failed one is read once more unchecked to tell them apart: other bytes are refused
        # here and never taken from the next source.
        want = side.served_digest or ("" if side.member else digest)
        fetched = rctx.download(url = side.url, output = served, auth = auth, sha256 = want, allow_fail = True)
        if not fetched.success and want:
            other = rctx.download(url = side.url, output = served, auth = auth, allow_fail = True)
            if other.success:
                fail("ci_tools_archive: %s served %s whose sha256 is %s, and the row %s of .github/ci-tools.yaml pins %s for it: refusing these bytes, and trying no other source" % (side.word, side.url, other.sha256, name, want))
        if not fetched.success:
            failures.append("%s %s" % (side.word, side.url))
            rctx.delete(served)
            continue
        source = served
        if side.member:
            unpacked = "%s/unpacked" % _DOWNLOADS
            rctx.extract(archive = served, output = unpacked)
            source = "%s/%s" % (unpacked, _member_path(side.member))
            if not rctx.path(source).exists:
                fail("ci_tools_archive: %s served %s, which holds no member %s, the file the row %s of .github/ci-tools.yaml pins" % (side.word, side.url, side.member, name))
        held_bytes = rctx.download(url = "file://%s" % rctx.path(source), output = held, sha256 = digest, executable = executable, allow_fail = True)
        if not held_bytes.success:
            what = "%s's member %s" % (side.url, side.member) if side.member else side.url
            fail("ci_tools_archive: %s served %s, whose sha256 is not %s, the digest the row %s of .github/ci-tools.yaml pins: refusing these bytes, and trying no other source" % (side.word, what, digest, name))
        return
    fail("ci_tools_archive: no source of the row %s of .github/ci-tools.yaml could be downloaded: %s" % (name, ", ".join(failures)))

# Every repository exports the line that names what it holds: <name> <version> <digest>, where a
# member's is the digest of the archive it was taken out of, followed by that member's path.
_ROW_EXPORT = """
exports_files(["ci_tools_row.txt"], visibility = ["//visibility:public"])
"""

def _finish(rctx, what, version):
    rctx.delete(_DOWNLOADS)
    rctx.file("ci_tools_row.txt", what + "\n")
    rctx.file("BUILD.bazel", _expand(rctx.attr.build_file_content, version) + _ROW_EXPORT)

def _versioned_row(rctx, row, name):
    """The row with its version: its own `version`, or, where it names a `version_file`, that
    file's content, read beside the manifest and watched, with each {version} of its fields
    filled, as .github/scripts/ci-tools.sh fills it for every other reader."""
    version_file = row.get("version_file")
    if not version_file:
        return row
    version = rctx.read(rctx.attr.ci_tools.same_package_label(version_file)).strip()
    if not version:
        fail("ci_tools_archive: the row %s of .github/ci-tools.yaml takes its version from %s, which pins none" % (name, version_file))
    filled = {field: value.replace("{version}", version) for field, value in row.items()}
    filled["version"] = version
    return filled

def _fetch_member(rctx, row, name, version):
    """Writes rctx.attr.member of the archive the row's primary serves at the executable path:
    that archive held to the row's `primary_digest`, downloaded with it, so the repository cache
    keeps the archive under its own digest and a fetch whose cache holds it reads no source. The
    row's `digest` is of another file, so neither a cache entry under it nor a source held only
    to it can serve this one: the primary alone is read."""
    member = rctx.attr.member
    primary_digest = row.get("primary_digest")
    primary = row.get("primary")
    if not primary_digest or not primary:
        fail("ci_tools_archive: the row %s of .github/ci-tools.yaml pins no primary and primary_digest, so the archive %s would be taken out of could not be held to a digest" % (name, member))
    if not rctx.attr.executable or rctx.attr.strip_prefix or rctx.attr.output:
        fail("ci_tools_archive: %s of the row %s of .github/ci-tools.yaml is one file, so give executable, the path it is written at, and no strip_prefix or output" % (member, name))
    archive = "%s/%s" % (_DOWNLOADS, _base_name(primary))
    if not rctx.download(url = primary, output = archive, sha256 = primary_digest, allow_fail = True).success:
        fail("ci_tools_archive: %s %s did not download with the sha256 %s, the primary_digest of the row %s of .github/ci-tools.yaml; its other source serves only the file the row's digest is of, so no other source can serve %s" % (row.get("primary_source"), primary, primary_digest, name, member))
    unpacked = "%s/unpacked" % _DOWNLOADS
    rctx.extract(archive = archive, output = unpacked)
    source = rctx.path("%s/%s" % (unpacked, _member_path(member)))
    if not source.exists:
        fail("ci_tools_archive: %s, the archive the row %s of .github/ci-tools.yaml pins in primary_digest, holds no member %s" % (primary, name, member))
    rctx.download(url = "file://%s" % source, output = _expand(rctx.attr.executable, version), executable = True)

def _ci_tools_archive_impl(rctx):
    name = rctx.attr.row
    text = rctx.read(rctx.attr.ci_tools)
    row = ci_tools_row(text, name)
    if row == None:
        fail("ci_tools_archive: .github/ci-tools.yaml has no row %s" % name)
    row = _versioned_row(rctx, row, name)
    digest = row.get("digest")
    if not digest:
        fail("ci_tools_archive: the row %s of .github/ci-tools.yaml has no digest" % name)
    version = row.get("version", "")
    if rctx.attr.pin_file:
        # A row whose release another file of this repository names (Lean's lean-toolchain): the
        # fetch refuses a row and a file that name two releases.
        pinned = rctx.read(rctx.attr.pin_file).strip()
        if pinned != rctx.attr.pin_prefix + version:
            fail("ci_tools_archive: %s names %r, and the row %s of .github/ci-tools.yaml is %s%s: move the row, its -aarch64 row and the file together" % (rctx.attr.pin_file, pinned, name, rctx.attr.pin_prefix, version))
    if rctx.attr.member:
        _fetch_member(rctx, row, name, version)
        _finish(rctx, "%s %s %s %s" % (name, version, row["primary_digest"], rctx.attr.member), version)
        return

    # What the digest is of: a member, where a side of the row names one, which is then the tool
    # itself; else the asset whole, an archive or the tool by its file name.
    by_member = row.get("primary_member") or row.get("mirror_member") or row.get("second_member")
    asset = _base_name(row.get("primary") or row.get("mirror_from") or row.get("second_url") or "")
    archive = not by_member and _is_archive(asset)
    if archive:
        if rctx.attr.executable:
            fail("ci_tools_archive: the row %s of .github/ci-tools.yaml pins the archive %s, which is extracted: give strip_prefix and output, not executable" % (name, asset))
        held = "%s/%s" % (_DOWNLOADS, asset)
    else:
        if not rctx.attr.executable or rctx.attr.strip_prefix or rctx.attr.output:
            fail("ci_tools_archive: the row %s of .github/ci-tools.yaml pins one file, %s, so give executable, the path it is written at, and no strip_prefix or output" % (name, by_member or asset))
        held = _expand(rctx.attr.executable, version)

    # The held bytes are kept in the repository cache under their digest, so a fetch whose cache
    # holds them downloads nothing: a download with a sha256 reads the cache before any URL.
    cached = rctx.download(url = "file:///nonexistent/%s-%s" % (name, digest), output = held, sha256 = digest, executable = not archive, allow_fail = True)
    if not cached.success:
        _fetch_row(rctx, row, name, held, not archive, ci_tools_registry(text))
    if archive:
        # An archive whose top directory is not strip_prefix fails here, and the refusal names the
        # prefix it was given and the top directories the archive does hold.
        rctx.extract(archive = held, output = _expand(rctx.attr.output, version), strip_prefix = _expand(rctx.attr.strip_prefix, version))
    _finish(rctx, "%s %s %s" % (name, version, digest), version)

ci_tools_archive = repository_rule(
    implementation = _ci_tools_archive_impl,
    attrs = {
        "build_file_content": attr.string(mandatory = True, doc = "The repository's BUILD.bazel, which names the files laid out; each {version} is the row's version."),
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The tool manifest whose row holds the asset's addresses and digest: //:.github/ci-tools.yaml. A row's version_file is read beside it, from the repository's root."),
        "executable": attr.string(doc = "For a row whose digest is of one file (a single-file asset, or an archive's member), or with member: the path of the repository it is written at, executable; each {version} is the row's version."),
        "member": attr.string(doc = "Another file of the archive the row's primary serves than the one its digest is of (uvx, beside uv): the archive is held to the row's primary_digest and read from the primary alone, and this file of it is written at executable. A row with no primary_digest is refused."),
        "output": attr.string(doc = "For an archive: the directory of the repository it is extracted into, the root by default; each {version} is the row's version."),
        "pin_file": attr.label(allow_single_file = True, doc = "A file of this repository that also names the row's release, which must hold pin_prefix and the row's version and nothing else."),
        "pin_prefix": attr.string(doc = "What pin_file holds before the version."),
        "row": attr.string(mandatory = True, doc = "The name of that row."),
        "strip_prefix": attr.string(doc = "For an archive: the directory of it whose contents are extracted, none by default; each {version} is the row's version."),
    },
    doc = "A row's asset, from each source .github/ci-tools.yaml names for it, held to the row's digest and laid out: an archive extracted, one file written executable.",
)

def _pinned_release_archive_impl(rctx):
    pin = rctx.read(rctx.attr.pin).strip()

    # The pin's shape as .github/actions/install-omp reads it: github:<owner>/<repo>@<version>,
    # each part of [A-Za-z0-9._-] with no `..`, so no part can be a path of its own.
    scheme, _, rest = pin.partition(":")
    owner, _, rest = rest.partition("/")
    repo, _, version = rest.partition("@")
    allowed = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"
    parts = [owner, repo, version]
    if scheme != "github" or ".." in pin or [p for p in parts if not p or [c for c in p.elems() if c not in allowed]]:
        fail("pinned_release_archive: %s holds %r, which is no github:<owner>/<repo>@<version> pin of [A-Za-z0-9._-] parts without '..'" % (rctx.attr.pin, pin))

    # The entry that names this pin file, from the repository's root, in its `pin`: the one place
    # the archive's address and digest are written, which .github/actions/install-omp reads too.
    pin_path = "/".join([part for part in (rctx.attr.pin.package, rctx.attr.pin.name) if part])
    entries = [entry for entry in _manifest_items(rctx.read(rctx.attr.ci_tools), "no_second_source") if entry.get("pin") == pin_path]
    if len(entries) != 1:
        fail("pinned_release_archive: .github/ci-tools.yaml holds %d no_second_source entries whose pin is %s, and this archive is the one such entry's" % (len(entries), pin_path))
    entry = entries[0]
    digest = entry.get("digest", "")
    if len(digest) != 64 or [c for c in digest.elems() if c not in "0123456789abcdef"]:
        fail("pinned_release_archive: the no_second_source entry of .github/ci-tools.yaml whose pin is %s holds %r as its digest, which is no sha256 of 64 lower-case hex" % (pin_path, digest))
    tag = "v" + version
    url = entry.get("url", "").replace("${owner}", owner).replace("${repo}", repo).replace("${tag}", tag)

    # One source: the release asset, from the address GitHub serves it at, held to the entry's
    # digest; the repository cache holds it after the first fetch.
    fetched = rctx.download(url = url, output = "%s/%s" % (_DOWNLOADS, _base_name(url)), sha256 = digest, allow_fail = True)
    if not fetched.success:
        fail("pinned_release_archive: %s, the archive %s names, did not download with the sha256 %s that the no_second_source entry of .github/ci-tools.yaml whose pin is %s holds" % (url, pin_path, digest, pin_path))
    rctx.extract(archive = "%s/%s" % (_DOWNLOADS, _base_name(url)), strip_prefix = _expand(rctx.attr.strip_prefix, version))
    _finish(rctx, "%s %s %s" % (pin, version, digest), version)

pinned_release_archive = repository_rule(
    implementation = _pinned_release_archive_impl,
    attrs = {
        "build_file_content": attr.string(mandatory = True, doc = "The repository's BUILD.bazel; each {version} is the pin's version."),
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The tool manifest whose no_second_source entry names the pin and holds the archive's address and sha256: //:.github/ci-tools.yaml."),
        "pin": attr.label(allow_single_file = True, mandatory = True, doc = "The pin file: github:<owner>/<repo>@<version> on one line, which fills the entry's ${owner}, ${repo} and ${tag} (v and the version)."),
        "strip_prefix": attr.string(doc = "The directory of the archive whose contents are extracted; each {version} is the pin's version."),
    },
    doc = "A release archive at the address, and held to the sha256, of the no_second_source entry of .github/ci-tools.yaml that names its pin file.",
)

def _npm_pinned_tarball_impl(rctx):
    words = rctx.read(rctx.attr.pin).strip().split(" ")
    pinned = words[0] if words else ""
    if not pinned:
        fail("npm_pinned_tarball: %s pins no version" % rctx.attr.pin)
    version = _expand(rctx.attr.version, pinned)
    if rctx.attr.pin_integrity:
        integrity = words[1] if len(words) > 1 else ""
        where = str(rctx.attr.pin)
    else:
        integrity = rctx.attr.integrity.get(pinned, "")
        where = "the integrity attribute of the repository %s in MODULE.bazel" % rctx.attr.name
    if not integrity.startswith("sha512-"):
        fail("npm_pinned_tarball: %s holds no sha512 integrity for %s@%s, which %s pins: add the dist.integrity the npm registry gives for it" % (where, rctx.attr.package, version, rctx.attr.pin))

    # The registry's address for a scoped package's tarball names the package without its scope.
    url = "https://registry.npmjs.org/%s/-/%s-%s.tgz" % (rctx.attr.package, _base_name(rctx.attr.package), version)
    archive = "%s/package.tgz" % _DOWNLOADS
    if not rctx.download(url = url, output = archive, integrity = integrity, allow_fail = True).success:
        fail("npm_pinned_tarball: %s did not download with the integrity %s that %s holds" % (url, integrity, where))
    rctx.extract(archive = archive, strip_prefix = "package")
    _finish(rctx, "%s@%s %s %s" % (rctx.attr.package, version, pinned, integrity), pinned)

npm_pinned_tarball = repository_rule(
    implementation = _npm_pinned_tarball_impl,
    attrs = {
        "build_file_content": attr.string(mandatory = True, doc = "The repository's BUILD.bazel, which names files of the package's `package/` directory."),
        "integrity": attr.string_dict(doc = "The npm dist.integrity (sha512-<base64>) of the tarball, by the version the pin names: a pin moved to a version with no entry fails the fetch."),
        "package": attr.string(mandatory = True, doc = "The npm package, scope included."),
        "pin": attr.label(allow_single_file = True, mandatory = True, doc = "The pin file, whose first word is the version."),
        "pin_integrity": attr.bool(doc = "The pin file's second word is the tarball's integrity, which integrity then does not repeat."),
        "version": attr.string(default = "{version}", doc = "The package version, {version} being the pin's: Codex publishes each platform as <version>-<platform>."),
    },
    doc = "An npm package's tarball at the version a pin file names, held to its sha512 integrity.",
)

def _source_manifest_archive_impl(rctx):
    manifest = json.decode(rctx.read(rctx.attr.manifest))
    for field in ("version", "archive_url", "archive_sha256"):
        if not manifest.get(field):
            fail("source_manifest_archive: %s holds no %s" % (rctx.attr.manifest, field))
    url, digest, version = manifest["archive_url"], manifest["archive_sha256"], manifest["version"]
    if not url.startswith("https://"):
        fail("source_manifest_archive: %s names %s, which is no https:// address" % (rctx.attr.manifest, url))
    archive = _base_name(url)

    # One source, held to the manifest's digest; the repository cache holds it after the first
    # fetch, so a fetch whose cache holds it downloads nothing. The size the manifest also names is
    # the build's own check (install.sh --archive), as the digest is.
    if not rctx.download(url = url, output = archive, sha256 = digest, allow_fail = True).success:
        fail("source_manifest_archive: %s, which %s names, did not download with the sha256 %s it pins" % (url, rctx.attr.manifest, digest))
    rctx.file("ci_tools_row.txt", "%s %s %s\n" % (rctx.attr.row, version, digest))
    rctx.file("BUILD.bazel", """filegroup(
    name = "archive",
    srcs = [%s],
    visibility = ["//visibility:public"],
)
""" % json.encode(archive) + _ROW_EXPORT)

source_manifest_archive = repository_rule(
    implementation = _source_manifest_archive_impl,
    attrs = {
        "manifest": attr.label(allow_single_file = True, mandatory = True, doc = "The JSON manifest: version, archive_url and archive_sha256, as install-strace's source.json holds them."),
        "row": attr.string(mandatory = True, doc = "The name ci_tools_row.txt gives what the repository holds."),
    },
    doc = "A source archive a JSON manifest names by URL and SHA-256, as :archive, unextracted.",
)
