"""The repository rules that prepare the worker image's downloads, each held to its sha256.

Each rule reads committed lock files, named by label attributes (and oci_layout_pull the FROM line
of a Dockerfile), downloads every byte with its sha256, and writes the result under context/ of its
own repository, exported as the filegroup `@<repository>//:context`. buildx gets each one as a named
build context (packages/daemon/docker/contexts.bzl). context/ is made read-only.

A download with a sha256 reads Bazel's repository cache, and through --experimental_remote_downloader
bazel-remote's CAS, before any URL, so a warm cache fetches nothing. The one download with no
checksum is oci_layout_pull's anonymous ghcr.io token request, made only when a blob is in no cache.

  dockerfile_fetch    a pins lock (packages/daemon/docker/pins/<context>.lock): each expanded URL
                      of a file with its sha256; scripts/check-pins-locks.sh holds the lock to the
                      Dockerfile's ARGs, and this rule reads no Dockerfile
  oci_layout_pull     a base image by the digest of a Dockerfile's FROM, as an OCI image layout
                      holding one platform's manifest, config and layers
  apt_lock_debs       the .debs of an apt lock (version 2: each row's URL)
  recorded_proxy      a recorded proxy (tools/proxyreplay's record), the tree proxy-replay serves
  notices_lock_files  the files notices.lock binds, from raw.githubusercontent.com by commit
  url_lock_files      a TSV lock of sha256, URL and file
"""

_CONTEXT_BUILD = """package(default_visibility = ["//visibility:public"])

filegroup(
    name = "context",
    srcs = glob(["context/**"]),
)
"""

_HEX = "0123456789abcdef"

def _is_hex(text, length):
    if len(text) != length:
        return False
    for c in text.elems():
        if c not in _HEX:
            return False
    return True

def _plain_name(name):
    """True for a file name that stays inside context/: no separator, no . or .., nothing empty."""
    return name != "" and name != "." and name != ".." and "/" not in name and "\\" not in name

def _relative_path(path):
    """True for a relative path of plain names, which stays inside context/."""
    if path == "" or path.startswith("/"):
        return False
    for part in path.split("/"):
        if not _plain_name(part):
            return False
    return True

def _words(line):
    """The words of line, split at spaces and tabs: Bazel's Starlark split() takes a separator."""
    return [word for word in line.replace("\t", " ").split(" ") if word]

def _finish(rctx, rule, exports = []):
    """Makes context/ read-only and writes the repository's BUILD.bazel."""
    made = rctx.execute(["chmod", "-R", "a-w", "context"])
    if made.return_code != 0:
        fail("%s: %s: cannot make context/ read-only: %s" % (rule, rctx.attr.name, made.stderr))
    build = _CONTEXT_BUILD
    if exports:
        build += "\nexports_files(%s)\n" % json.encode(exports)
    rctx.file("BUILD.bazel", build)

def _lines(rctx):
    """(the lock's label as text, its lines)."""
    return str(rctx.attr.lock), rctx.read(rctx.attr.lock).splitlines()

# --------------------------------------------------------------------------------- dockerfile_fetch

def _dockerfile_fetch_impl(rctx):
    lock, lines = _lines(rctx)
    if not lines or lines[0] != "# pins-lock-v1":
        fail("dockerfile_fetch: %s:1: the lock has no `# pins-lock-v1` header" % lock)
    seen = {}
    for number, line in enumerate(lines, 1):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        fields = _words(line)
        if len(fields) < 3:
            fail("dockerfile_fetch: %s:%d: a row is `<file> <checksums> <url>...`, and this one has %d fields" % (lock, number, len(fields)))
        file, checksums, urls = fields[0], fields[1], fields[2:]
        if not _plain_name(file):
            fail("dockerfile_fetch: %s:%d: %s is no plain file name" % (lock, number, file))
        if file in seen:
            fail("dockerfile_fetch: %s:%d: %s is named twice, on lines %d and %d" % (lock, number, file, seen[file], number))
        seen[file] = number
        sha256 = None
        for checksum in checksums.split(","):
            if checksum.startswith("sha256:"):
                sha256 = checksum[len("sha256:"):]
        if sha256 == None or not _is_hex(sha256, 64):
            fail("dockerfile_fetch: %s:%d: %s has no sha256:<64 hex> checksum, and every download is held to one" % (lock, number, file))
        rctx.download(url = urls, output = "context/" + file, sha256 = sha256)
    if not seen:
        fail("dockerfile_fetch: %s: the lock holds no row, so this context would be empty" % lock)
    _finish(rctx, "dockerfile_fetch")

dockerfile_fetch = repository_rule(
    implementation = _dockerfile_fetch_impl,
    attrs = {
        "lock": attr.label(mandatory = True, allow_single_file = True, doc = "A pins lock: `# pins-lock-v1`, then rows `<file> sha256:<hex>[,sha512:<hex>] <url>...`."),
    },
    doc = "context/<file> for each row of a pins lock, downloaded from the row's URLs, in order, with its sha256.",
)

# ---------------------------------------------------------------------------------- oci_layout_pull

_REGISTRY = "ghcr.io"
_REPOSITORY = "cybermonklabs/legion/ci"
_PREFIX = "%s/%s@sha256:" % (_REGISTRY, _REPOSITORY)
_INDEX_TYPES = [
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
]
_MANIFEST_TYPES = [
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.v2+json",
]
_ACCEPT = ", ".join(_INDEX_TYPES + _MANIFEST_TYPES)

def _from_reference(rctx):
    """The full reference of the Dockerfile's `FROM <reference> AS <stage>` line."""
    dockerfile = str(rctx.attr.dockerfile)
    stage = rctx.attr.stage
    found = {}
    for number, line in enumerate(rctx.read(rctx.attr.dockerfile).splitlines(), 1):
        fields = _words(line)
        if len(fields) < 2 or fields[0].upper() != "FROM" or fields[-1] != stage or fields[-2].upper() != "AS":
            continue
        reference = fields[1]
        if len(fields) != 4 or not reference.startswith(_PREFIX) or not _is_hex(reference[len(_PREFIX):], 64):
            fail("oci_layout_pull: %s: %s:%d: the FROM of stage %s is `%s`, and this rule reads only `FROM %s<64 hex> AS %s`" % (rctx.attr.name, dockerfile, number, stage, line.strip(), _PREFIX, stage))
        found[number] = reference
    if not found:
        fail("oci_layout_pull: %s: %s has no line `FROM %s<64 hex> AS %s`" % (rctx.attr.name, dockerfile, _PREFIX, stage))
    if len(found) > 1:
        fail("oci_layout_pull: %s: %s names stage %s on lines %s" % (rctx.attr.name, dockerfile, stage, ", ".join([str(n) for n in found])))
    return found.values()[0]

def _token(rctx, state):
    """The anonymous pull token, requested at most once a fetch, or None where none is answered."""
    if "token" in state:
        return state["token"]
    answer = "_token.json"
    url = "https://%s/token?service=%s&scope=repository:%s:pull" % (_REGISTRY, _REGISTRY, _REPOSITORY)
    token = None
    if rctx.download(url = url, output = answer, allow_fail = True).success:
        decoded = json.decode(rctx.read(answer), default = None)
        if type(decoded) == "dict" and type(decoded.get("token")) == "string" and decoded["token"]:
            token = decoded["token"]
        rctx.delete(answer)
    state["token"] = token
    return token

def _blob(rctx, state, reference, digest, manifest):
    """Downloads one blob of the layout by its sha256 to context/blobs/sha256/<hex>; returns its
    path. The first call has no credential, so a cache that holds the blob serves it with no
    request to ghcr.io; only when that fails is the token requested and the call made again."""
    hex = digest[len("sha256:"):]
    if not digest.startswith("sha256:") or not _is_hex(hex, 64):
        fail("oci_layout_pull: %s: %s names the blob %s, which is no sha256 digest" % (rctx.attr.name, reference, digest))
    kind = "manifests" if manifest else "blobs"
    url = "https://%s/v2/%s/%s/%s" % (_REGISTRY, _REPOSITORY, kind, digest)
    output = "context/blobs/sha256/" + hex
    headers = {"Accept": _ACCEPT} if manifest else {}
    if rctx.download(url = url, output = output, sha256 = hex, headers = headers, allow_fail = True).success:
        return output
    token = _token(rctx, state)
    if token != None:
        auth = {url: {"type": "pattern", "pattern": "Bearer <password>", "password": token}}
        if rctx.download(url = url, output = output, sha256 = hex, headers = headers, auth = auth, allow_fail = True).success:
            return output
    fail("oci_layout_pull: %s: the blob %s of %s was not served with that digest from %s" % (rctx.attr.name, digest, reference, url))

def _oci_layout_pull_impl(rctx):
    reference = _from_reference(rctx)
    digest = reference[len(_REGISTRY) + 1 + len(_REPOSITORY) + 1:]
    os, _, arch = rctx.attr.platform.partition("/")
    state = {}
    top_path = _blob(rctx, state, reference, digest, True)
    top_text = rctx.read(top_path)
    top = json.decode(top_text)
    media_type = top.get("mediaType", "")
    manifest = top
    if media_type in _INDEX_TYPES:
        chosen = [
            entry
            for entry in top.get("manifests", [])
            if entry.get("platform", {}).get("os") == os and entry.get("platform", {}).get("architecture") == arch
        ]
        if len(chosen) != 1:
            fail("oci_layout_pull: %s: the index %s holds %d manifests for %s, not one" % (rctx.attr.name, reference, len(chosen), rctx.attr.platform))
        manifest = json.decode(rctx.read(_blob(rctx, state, reference, chosen[0]["digest"], True)))
    elif media_type not in _MANIFEST_TYPES:
        fail("oci_layout_pull: %s: %s is a %r, neither an image index nor an image manifest" % (rctx.attr.name, reference, media_type))
    for descriptor in [manifest["config"]] + manifest.get("layers", []):
        _blob(rctx, state, reference, descriptor["digest"], False)
    rctx.file("context/oci-layout", json.encode({"imageLayoutVersion": "1.0.0"}) + "\n", executable = False)
    rctx.file("context/index.json", json.encode({
        "schemaVersion": 2,
        "manifests": [{"mediaType": media_type, "digest": digest, "size": len(top_text)}],
    }) + "\n", executable = False)
    rctx.file("digest", digest + "\n", executable = False)
    rctx.file("reference", reference + "\n", executable = False)
    _finish(rctx, "oci_layout_pull", exports = ["digest", "reference"])

oci_layout_pull = repository_rule(
    implementation = _oci_layout_pull_impl,
    attrs = {
        "dockerfile": attr.label(mandatory = True, allow_single_file = True, doc = "The Dockerfile whose FROM names the base."),
        "stage": attr.string(mandatory = True, doc = "The stage the FROM line names with AS."),
        "platform": attr.string(default = "linux/amd64", doc = "The one platform of an index whose manifest, config and layers the layout holds."),
    },
    doc = "An OCI image layout of the base a FROM names by digest (context/), and its digest and reference.",
)

# ------------------------------------------------------------------------------------ apt_lock_debs

def _apt_lock_debs_impl(rctx):
    lock, lines = _lines(rctx)
    if not lines or lines[0] != "# apt-lock-v2":
        fail("apt_lock_debs: %s:1: the lock has no `# apt-lock-v2` header, and this rule reads each row's url" % lock)
    seen = {}
    for number, line in enumerate(lines, 1):
        if not line.strip() or line.startswith("#"):
            continue
        fields = _words(line)
        if len(fields) != 6:
            fail("apt_lock_debs: %s:%d: a row is `name version arch sha256 filename url`, and this one has %d fields" % (lock, number, len(fields)))
        sha256, filename, url = fields[3], fields[4], fields[5]
        if not _is_hex(sha256, 64):
            fail("apt_lock_debs: %s:%d: %s is no sha256" % (lock, number, sha256))
        if not _plain_name(filename):
            fail("apt_lock_debs: %s:%d: %s is no plain file name" % (lock, number, filename))
        if filename in seen:
            fail("apt_lock_debs: %s:%d: %s is named twice, on lines %d and %d" % (lock, number, filename, seen[filename], number))
        seen[filename] = number
        rctx.download(url = url, output = "context/" + filename, sha256 = sha256)
    if not seen:
        fail("apt_lock_debs: %s: the lock holds no row" % lock)
    rctx.file("context/" + rctx.path(rctx.attr.lock).basename, "\n".join(lines) + "\n", executable = False)
    _finish(rctx, "apt_lock_debs")

apt_lock_debs = repository_rule(
    implementation = _apt_lock_debs_impl,
    attrs = {
        "lock": attr.label(mandatory = True, allow_single_file = True, doc = "An apt lock, version 2."),
    },
    doc = "context/<filename> for each row of an apt lock, from the row's url with its sha256, and the lock beside them.",
)

# ----------------------------------------------------------------------------------- recorded_proxy

def _recorded_proxy_impl(rctx):
    lock = rctx.path(rctx.attr.lock)
    record = json.decode(rctx.read(lock))
    rows = []
    for row in record["responses"]:
        digest = row["sha256"]
        rows.append({key: row[key] for key in ["content_type", "path", "sha256", "status"]})
        body = "context/bodies/" + digest
        if not row["file"]:
            rctx.download(
                url = [record["upstream"] + row["path"]] + [mirror + row["path"] for mirror in rctx.attr.mirrors],
                output = body,
                sha256 = digest,
            )
            continue

        # The committed body is read by its sha256, so the repository cache, or bazel-remote through
        # the remote downloader, serves it with no download, and a fetch with
        # --repository_disable_download passes over a warm cache. A cache miss reads the file and
        # fails on a mismatch with Bazel's checksum line, naming the file. A cache hit reads no file,
        # so the file is then held byte for byte to the bytes served (rctx.read keeps every byte):
        # a body edited by hand without its row fails here too, whichever way the bytes came.
        committed = lock.dirname.get_child(row["file"])
        rctx.watch(committed)
        rctx.download(url = "file://%s" % committed, output = body, sha256 = digest)
        if rctx.read(committed) != rctx.read(body):
            fail("recorded_proxy: %s gives %s the sha256 %s, and its committed body %s holds other bytes: refusing these bytes" % (rctx.attr.lock, row["path"], digest, row["file"]))
    rctx.file("context/record.json", json.encode_indent({"responses": rows, "upstream": record["upstream"]}, indent = "  ") + "\n", executable = False)
    _finish(rctx, "recorded_proxy", exports = ["context/record.json"])

recorded_proxy = repository_rule(
    implementation = _recorded_proxy_impl,
    attrs = {
        "lock": attr.label(mandatory = True, allow_single_file = True, doc = "A record that tools/proxyreplay/cmd/proxy-record wrote: each row's path, status, content_type and sha256, and file, the committed body beside the record, or empty for a version-fixed body fetched again from the record's upstream."),
        "mirrors": attr.string_list(doc = "Base URLs tried after the record's upstream, each held to the row's sha256."),
    },
    doc = "context/record.json (the lock's rows without file) and context/bodies/<sha256>, every byte held to its row: the tree proxy-replay serves.",
)

# ------------------------------------------------------------------------------- notices_lock_files

def _notices_lock_files_impl(rctx):
    lock, lines = _lines(rctx)
    seen = {}
    for number, line in enumerate(lines, 1):
        if number == 1 or not line.strip():
            continue
        fields = line.split("\t")
        if len(fields) != 5:
            fail("notices_lock_files: %s:%d: a row is `repo<TAB>tag<TAB>commit<TAB>path<TAB>sha256`, and this one has %d fields" % (lock, number, len(fields)))
        repo, _, commit, path, sha256 = fields
        if not _is_hex(sha256, 64) or not _is_hex(commit, 40) or not _relative_path(repo) or not _relative_path(path):
            fail("notices_lock_files: %s:%d: the row is not `<owner>/<repo> <tag> <40 hex> <relative path> <64 hex>`" % (lock, number))
        output = "context/%s/%s" % (repo, path)
        if output in seen:
            fail("notices_lock_files: %s:%d: %s %s is named twice, on lines %d and %d" % (lock, number, repo, path, seen[output], number))
        seen[output] = number
        rctx.download(url = "https://raw.githubusercontent.com/%s/%s/%s" % (repo, commit, path), output = output, sha256 = sha256)
    if not seen:
        fail("notices_lock_files: %s: the lock holds no row" % lock)
    rctx.file("context/notices.lock", "\n".join(lines) + "\n", executable = False)
    _finish(rctx, "notices_lock_files")

notices_lock_files = repository_rule(
    implementation = _notices_lock_files_impl,
    attrs = {
        "lock": attr.label(mandatory = True, allow_single_file = True, doc = "notices.lock: a header line, then rows repo, tag, commit, path and sha256, tab-separated."),
    },
    doc = "context/<repo>/<path> for each row of notices.lock, read by its commit with its sha256, and the lock as context/notices.lock.",
)

# ----------------------------------------------------------------------------------- url_lock_files

def _url_lock_files_impl(rctx):
    lock, lines = _lines(rctx)
    seen = {}
    for number, line in enumerate(lines, 1):
        if not line.strip() or line.startswith("#"):
            continue
        fields = line.split("\t")
        if len(fields) != 3:
            fail("url_lock_files: %s:%d: a row is `sha256<TAB>url<TAB>file`, and this one has %d fields" % (lock, number, len(fields)))
        sha256, url, file = fields
        if not _is_hex(sha256, 64):
            fail("url_lock_files: %s:%d: %s is no sha256" % (lock, number, sha256))
        if not _plain_name(file):
            fail("url_lock_files: %s:%d: %s is no plain file name" % (lock, number, file))
        if file in seen:
            fail("url_lock_files: %s:%d: %s is named twice, on lines %d and %d" % (lock, number, file, seen[file], number))
        seen[file] = number
        rctx.download(url = url, output = "context/" + file, sha256 = sha256)
    if not seen:
        fail("url_lock_files: %s: the lock holds no row" % lock)
    _finish(rctx, "url_lock_files")

url_lock_files = repository_rule(
    implementation = _url_lock_files_impl,
    attrs = {
        "lock": attr.label(mandatory = True, allow_single_file = True, doc = "A TSV lock: rows sha256, url and file; `#` lines are comments."),
    },
    doc = "context/<file> for each row of the lock, from its url with its sha256.",
)
