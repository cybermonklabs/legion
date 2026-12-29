"""The repository rules that fetch the tools tests run as declared inputs, each held to a digest a
file of this repository pins.

ci_tools_row: the fields of one row of .github/ci-tools.yaml, which bun_toolchain
  (bazel/bun/repositories.bzl), ci_tools_archive and pinned_release_archive read.
ci_tools_registry: the package the manifest's `registry:` line names, where every ghcr-mirror copy
  lives.
ci_tools_archive: a row's asset, from each source the row names, in the row's order, each held to
  the row's one digest, as .github/scripts/ci-tools.sh holds every install a CI job makes: an hour
  of 504s on GitHub's release assets otherwise holds every merge. An archive is extracted (tar.gz,
  tgz, tar.xz, tar.zst or zip); a single-file asset, or the member of an archive a row's digest is
  of (jj), is written as one executable. An archive a member is taken out of is first held to the
  row's `primary_digest` or `second_digest`, by the source that served it, so no unverified archive
  is extracted. jj-pin-attestation.sh's pin_fields lists the row fields this fetch reads, and the
  two change together.
ci_tools_primary_archive: a row's primary asset whole, as its primary serves it, held to the row's
  `primary_digest`: the release archive a test reads as a file (//:jj_pin_attestation verifies the
  jj archives against their attestations), where ci_tools_archive keeps only the member.
pinned_release_archive: an asset that a pin file of its own names (Oh My Pi: .omp-pin), held to
  the digest in the manifest's no_second_source row.
npm_pinned_tarball: an npm package at the version a pin file names (Claude Code's .claude-code-pin,
  Codex's .codex-pin), held to its registry integrity.

Each repository writes ci_tools_row.txt at its root, one line naming what it holds: a tool entry
(bazel/tools/defs.bzl) names that file where it needs the repository's own directory (QUINT_HOME).
"""

def ci_tools_row(text, name, section = "tools"):
    """The fields of the named row in a section of .github/ci-tools.yaml, as strings.

    A row starts at a `  -` line, alone or with a first key or a comment after it,
    and holds flat `key: value` lines indented four spaces; its `name:` may sit on the dash line or
    below it, as the manifest's first row, which opens with a comment, has it. Starlark has no YAML
    reader, and a row of another shape fails its caller's fetch by name. ci_tools_excerpt
    (bazel/ci_tools_excerpt.bzl) reads a row in this shape too. ci_tools_line_reader in
    .github/scripts/ci-tools.sh is its Python copy, //:jj_pin_attestation decides pin moves with
    it, and the two change together.
    """
    if section not in ("tools", "no_second_source"):
        fail("ci_tools_row: unsupported manifest section %r" % section)
    rows = []
    heading = section + ":"
    in_section = False
    for line in text.splitlines():
        if line.startswith(heading):
            in_section = True
            continue
        if not in_section:
            continue
        if line and not line.startswith(" ") and not line.startswith("#"):
            break
        if line.startswith("  - ") or line.rstrip() == "  -":
            rows.append({})
            line = "    " + line[len("  - "):]
        if not rows:
            continue
        stripped = line.strip()
        if not line.startswith("    ") or line[4:5] in (" ", "\t") or stripped.startswith("#") or ":" not in stripped:
            continue
        key, _, value = stripped.partition(":")
        rows[-1][key.strip()] = value.strip().strip("\"")
    for fields in rows:
        if fields.get("name") == name:
            return fields
    return None

def ci_tools_registry(text):
    """The value of the top-level `registry:` line of .github/ci-tools.yaml, or None.

    The manifest names the package every ghcr-mirror copy lives in once for all its rows
    (ghcr.io/cybermonklabs/legion/ci). ci_tools_line_reader in .github/scripts/ci-tools.sh is its
    Python copy, //:jj_pin_attestation compares the base's and the head's with it, and the two
    change together.
    """
    for line in text.splitlines():
        if line.startswith("registry:"):
            return line[len("registry:"):].strip().strip("\"") or None
    return None

_DOWNLOADS = "_ci_tools_downloads"

_ARCHIVES = (".tar.gz", ".tgz", ".tar.xz", ".txz", ".tar.zst", ".tzst", ".zip", ".whl")

_URL_SOURCES = ("github-release", "pypi", "pulumi-releases", "helm-releases", "nodejs-dist", "docker-static")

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
            fail("ci_tools_archive: the row %s of .github/ci-tools.yaml takes %s out of %s and pins no primary_digest for that archive, which would be extracted unverified" % (name, member, primary))
        sides.append(struct(word = row["primary_source"], url = primary, member = member, served_digest = row.get("primary_digest", ""), file = _base_name(primary), token = ""))
    if second == "ghcr-mirror":
        if not registry or "/" not in registry:
            fail("ci_tools_archive: .github/ci-tools.yaml names no registry: package <host>/<path>, where the ghcr-mirror copy of the row %s lives" % name)
        host, _, path = registry.partition("/")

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
        member = row.get("second_member", "")
        if member and not row.get("second_digest"):
            fail("ci_tools_archive: the row %s of .github/ci-tools.yaml takes %s out of %s and pins no second_digest for that archive, which would be extracted unverified" % (name, member, second_url))
        sides.append(struct(word = second, url = second_url, member = member, served_digest = row.get("second_digest", ""), file = _base_name(second_url), token = ""))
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
            token = _ghcr_pull_token(rctx, side.token)
            if token == None:
                failures.append("%s %s (its pull token request %s answered no token)" % (side.word, side.url, side.token))
                continue
            auth = {side.url: {"type": "pattern", "pattern": "Bearer <password>", "password": token}}
        fetched = rctx.download(url = side.url, output = served, auth = auth, allow_fail = True)
        if not fetched.success:
            failures.append("%s %s" % (side.word, side.url))
            rctx.delete(served)
            continue
        if side.served_digest and fetched.sha256 != side.served_digest:
            fail("ci_tools_archive: %s served %s whose sha256 is %s, and the row %s of .github/ci-tools.yaml pins %s for it: refusing these bytes, and trying no other source" % (side.word, side.url, fetched.sha256, name, side.served_digest))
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

_ROW_EXPORT = """
exports_files(["ci_tools_row.txt"], visibility = ["//visibility:public"])
"""

def _finish(rctx, what, version):
    rctx.delete(_DOWNLOADS)
    rctx.file("ci_tools_row.txt", what + "\n")
    rctx.file("BUILD.bazel", _expand(rctx.attr.build_file_content, version) + _ROW_EXPORT)

def _ci_tools_archive_impl(rctx):
    name = rctx.attr.row
    text = rctx.read(rctx.attr.ci_tools)
    row = ci_tools_row(text, name)
    if row == None:
        fail("ci_tools_archive: .github/ci-tools.yaml has no row %s" % name)
    digest = row.get("digest")
    if not digest:
        fail("ci_tools_archive: the row %s of .github/ci-tools.yaml has no digest" % name)
    version = row.get("version", "")
    if rctx.attr.pin_file:
        pinned = rctx.read(rctx.attr.pin_file).strip()
        if pinned != rctx.attr.pin_prefix + version:
            fail("ci_tools_archive: %s names %r, and the row %s of .github/ci-tools.yaml is %s%s: move the row, its -aarch64 row and the file together" % (rctx.attr.pin_file, pinned, name, rctx.attr.pin_prefix, version))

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

    cached = rctx.download(url = "file:///nonexistent/%s-%s" % (name, digest), output = held, sha256 = digest, executable = not archive, allow_fail = True)
    if not cached.success:
        _fetch_row(rctx, row, name, held, not archive, ci_tools_registry(text))
    if archive:
        rctx.extract(archive = held, output = _expand(rctx.attr.output, version), strip_prefix = _expand(rctx.attr.strip_prefix, version))
        if rctx.attr.read_only_executable:
            path = _expand(rctx.attr.read_only_executable, version)
            result = rctx.execute(["chmod", "0555", rctx.path(path)])
            if result.return_code:
                fail("ci_tools_archive: cannot set the mode of %s: %s" % (path, result.stderr))
    _finish(rctx, "%s %s %s" % (name, version, digest), version)

ci_tools_archive = repository_rule(
    implementation = _ci_tools_archive_impl,
    attrs = {
        "build_file_content": attr.string(mandatory = True, doc = "The repository's BUILD.bazel, which names the files laid out; each {version} is the row's version."),
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The tool manifest whose row holds the asset's addresses and digest: //:.github/ci-tools.yaml."),
        "executable": attr.string(doc = "For a row whose digest is of one file (a single-file asset, or an archive's member): the path of the repository it is written at, executable; each {version} is the row's version."),
        "output": attr.string(doc = "For an archive: the directory of the repository it is extracted into, the root by default; each {version} is the row's version."),
        "pin_file": attr.label(allow_single_file = True, doc = "A file of this repository that also names the row's release, which must hold pin_prefix and the row's version and nothing else."),
        "pin_prefix": attr.string(doc = "What pin_file holds before the version."),
        "read_only_executable": attr.string(doc = "An extracted member to give Bazel's read-only output mode (0555) before exposing it through a symlink; each {version} is the row's version."),
        "row": attr.string(mandatory = True, doc = "The name of that row."),
        "strip_prefix": attr.string(doc = "For an archive: the directory of it whose contents are extracted, none by default; each {version} is the row's version."),
    },
    doc = "A row's asset, from each source .github/ci-tools.yaml names for it, held to the row's digest and laid out: an archive extracted, one file written executable.",
)

def _ci_tools_primary_archive_impl(rctx):
    name = rctx.attr.row
    row = ci_tools_row(rctx.read(rctx.attr.ci_tools), name)
    if row == None:
        fail("ci_tools_primary_archive: .github/ci-tools.yaml has no row %s" % name)
    primary = row.get("primary", "")
    digest = row.get("primary_digest", "")
    if row.get("primary_source") not in _URL_SOURCES or not primary or not digest:
        fail("ci_tools_primary_archive: the row %s of .github/ci-tools.yaml names no primary at an address (%s) with a primary_digest, the archive this rule keeps" % (name, ", ".join(_URL_SOURCES)))
    asset = _base_name(primary)
    rctx.download(url = primary, output = asset, sha256 = digest)
    rctx.file("ci_tools_row.txt", "%s %s %s\n" % (name, row.get("version", ""), digest))
    rctx.file("BUILD.bazel", 'filegroup(name = "archive", srcs = [%r], visibility = ["//visibility:public"])\n' % asset + _ROW_EXPORT)

ci_tools_primary_archive = repository_rule(
    implementation = _ci_tools_primary_archive_impl,
    attrs = {
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The tool manifest whose row holds the primary and its digest: //:.github/ci-tools.yaml."),
        "row": attr.string(mandatory = True, doc = "The name of that row."),
    },
    doc = "A row's primary asset, whole, held to the row's primary_digest, as the target :archive.",
)

def _pinned_release_archive_impl(rctx):
    pin = rctx.read(rctx.attr.pin).strip()

    scheme, _, rest = pin.partition(":")
    owner, _, rest = rest.partition("/")
    repo, _, version = rest.partition("@")
    allowed = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"
    parts = [owner, repo, version]
    if scheme != "github" or ".." in pin or [p for p in parts if not p or [c for c in p.elems() if c not in allowed]]:
        fail("pinned_release_archive: %s holds %r, which is no github:<owner>/<repo>@<version> pin of [A-Za-z0-9._-] parts without '..'" % (rctx.attr.pin, pin))
    url = rctx.attr.url.replace("{owner}", owner).replace("{repo}", repo).replace("{version}", version)
    name = rctx.attr.row
    row = ci_tools_row(rctx.read(rctx.attr.ci_tools), name, section = "no_second_source")
    digest = row.get("digest") if row else None
    if not digest or len(digest) != 64 or [c for c in digest.elems() if c not in "0123456789abcdef"]:
        fail("pinned_release_archive: row %s needs a 64-digit lowercase hexadecimal digest in %s" % (name, rctx.attr.ci_tools))

    fetched = rctx.download(url = url, output = "%s/%s" % (_DOWNLOADS, _base_name(url)), sha256 = digest, allow_fail = True)
    if not fetched.success:
        fail("pinned_release_archive: %s, the archive %s names, did not download with the sha256 %s that row %s of %s pins" % (url, rctx.attr.pin, digest, name, rctx.attr.ci_tools))
    rctx.extract(archive = "%s/%s" % (_DOWNLOADS, _base_name(url)), strip_prefix = _expand(rctx.attr.strip_prefix, version))
    _finish(rctx, "%s %s %s" % (pin, version, digest), version)

pinned_release_archive = repository_rule(
    implementation = _pinned_release_archive_impl,
    attrs = {
        "build_file_content": attr.string(mandatory = True, doc = "The repository's BUILD.bazel; each {version} is the pin's version."),
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The tool manifest that holds the archive's digest."),
        "pin": attr.label(allow_single_file = True, mandatory = True, doc = "The pin file: github:<owner>/<repo>@<version> on one line."),
        "row": attr.string(mandatory = True, doc = "The name of the archive's row under no_second_source."),
        "strip_prefix": attr.string(doc = "The directory of the archive whose contents are extracted; each {version} is the pin's version."),
        "url": attr.string(mandatory = True, doc = "The archive's address, with {owner}, {repo} and {version} from the pin."),
    },
    doc = "A release archive that a pin file names and the tool manifest holds to a digest.",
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
        where = "the integrity attribute of the repository %s in bazel/tools/tools.MODULE.bazel" % rctx.attr.name
    if not integrity.startswith("sha512-"):
        fail("npm_pinned_tarball: %s holds no sha512 integrity for %s@%s, which %s pins: add the dist.integrity the npm registry gives for it" % (where, rctx.attr.package, version, rctx.attr.pin))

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
