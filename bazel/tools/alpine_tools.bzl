"""alpine_tools: Alpine's git, curl, openssl, flock and ssh-keygen, each run by the repository's own musl loader.

The repository holds every package of bazel/tools/alpine-tools.lock.json for one CPU (x86_64 or
aarch64), each fetched by its SHA-256 from Alpine's CDN, or where that fails from its copy in the
package .github/ci-tools.yaml's `registry:` names (.github/scripts/mirror-ci-tools.sh fills it,
since a stable Alpine branch keeps only the newest build of a package), and unpacked by Bazel
itself (an APK is a tar.gz stream), each into pkg/<package>. LEGION_ALPINE_CDN and
LEGION_ALPINE_COPY_BASE replace the two hosts for a test of the fallback; no CI job sets either.
A wrapper in bin/ runs a program with pkg/musl's loader, an empty loader search path, and the
packages' lib directories alone, so the program reads no loader, library or configuration file of the host:
Git's system configuration and attributes are off, and its templates, OpenSSL's configuration,
modules and engines, and the certificate bundle curl, Git and OpenSSL verify with are the
packages' own (a caller's GIT_TEMPLATE_DIR, OPENSSL_CONF, CURL_CA_BUNDLE, GIT_SSL_CAINFO,
SSL_CERT_FILE or SSL_CERT_DIR still wins). exec/ is Git's exec
path: a loader wrapper for each of Git's own programs, Git's shell commands and the shell libraries
they source as the package holds them.

Fetching runs no program of the host: each helper's kind is read from its first bytes.
"""

load("//bazel:ci_tools.bzl", "ci_tools_registry")

_SOURCED = ["git-mergetool--lib", "git-sh-i18n", "git-sh-setup"]

_PROGRAMS = {
    "curl": "curl/usr/bin/curl",
    "flock": "flock/usr/bin/flock",
    "git": "git/usr/bin/git",
    "openssl": "openssl/usr/bin/openssl",
    "ssh-keygen": "openssh-keygen/usr/bin/ssh-keygen",
}

_WRAPPER = """#!/bin/sh
# {program} of Alpine {release}, run by the repository's musl loader with its own libraries.
self=$(readlink -f -- "$0") || exit 2
here=${{self%/*/*}}
p=$here/pkg
export GIT_EXEC_PATH="$here/exec" GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1
export OPENSSL_MODULES="$p/libcrypto3/usr/lib/ossl-modules" OPENSSL_ENGINES="$p/libcrypto3/usr/lib/engines-3"
: "${{GIT_TEMPLATE_DIR:=$p/git-init-template/usr/share/git-core/templates}}"
: "${{OPENSSL_CONF:=$p/libcrypto3/etc/ssl/openssl.cnf}}"
: "${{CURL_CA_BUNDLE:=$p/ca-certificates-bundle/etc/ssl/certs/ca-certificates.crt}}"
: "${{GIT_SSL_CAINFO:=$CURL_CA_BUNDLE}}"
: "${{SSL_CERT_FILE:=$CURL_CA_BUNDLE}}"
: "${{SSL_CERT_DIR:=$p/ca-certificates-bundle/etc/ssl/certs}}"
export GIT_TEMPLATE_DIR OPENSSL_CONF CURL_CA_BUNDLE GIT_SSL_CAINFO SSL_CERT_FILE SSL_CERT_DIR
exec "$p/musl/lib/ld-musl-{arch}.so.1" --library-path "{library_path}" "$p/{program}" "$@"
"""

_BUILD = """package(default_visibility = ["//visibility:public"])

filegroup(
    name = "runtime",
    srcs = glob(["pkg/**", "exec/**"], exclude_directories = 1),
)
""" + "".join([
    'filegroup(name = "{0}", srcs = ["bin/{0}"], data = [":runtime"])\n'.format(name)
    for name in sorted(_PROGRAMS.keys())
])

def _wrapper(rctx, release, library_path, program):
    return _WRAPPER.format(
        arch = rctx.attr.arch,
        library_path = library_path,
        program = program,
        release = release,
    )

def _pull_token(rctx, url):
    """The anonymous pull token the token request `url` answers, or None.

    It is the request bazel/ci_tools.bzl's ci_tools_archive makes for a ghcr-mirror copy."""
    answer = "downloads/token.json"
    if not rctx.download(url = url, output = answer, allow_fail = True).success:
        return None
    decoded = json.decode(rctx.read(answer), default = None)
    rctx.delete(answer)
    if type(decoded) != "dict" or type(decoded.get("token")) != "string" or not decoded["token"]:
        return None
    return decoded["token"]

def _fetch_package(rctx, release, arch, name, entry, registry):
    """Downloads one APK to downloads/<name>.tar.gz, held to its sha256.

    It reads Alpine's CDN, and where that serves nothing or other bytes, the APK's copy: the blob
    of the package registry: names whose digest is the APK's (.github/scripts/mirror-ci-tools.sh
    fills it). Bazel refuses a download whose sha256 is not the one asked for, so a copy of other
    bytes fails the fetch."""
    digest = entry[arch]

    # An APK is a tar.gz stream, and extract() tells an archive's kind by its name.
    apk = "downloads/%s.tar.gz" % name
    cdn = rctx.getenv("LEGION_ALPINE_CDN", "https://dl-cdn.alpinelinux.org")
    primary = "%s/alpine/%s/main/%s/%s-%s.apk" % (cdn, release, arch, name, entry["version"])
    if rctx.download(url = primary, output = apk, sha256 = digest, allow_fail = True).success:
        return
    host, _, path = registry.partition("/")
    base = rctx.getenv("LEGION_ALPINE_COPY_BASE", "https://" + host)
    blob = "%s/v2/%s/blobs/sha256:%s" % (base, path, digest)

    # ghcr.io serves a public blob to a bearer of the anonymous pull token alone. A host that
    # answers no token is asked for the blob with none: the sha256 still decides the bytes.
    token = _pull_token(rctx, "%s/token?service=%s&scope=repository:%s:pull" % (base, host, path))

    # Bazel applies an auth entry to its exact URL alone, so a redirect to the store that holds
    # the blob carries no token.
    auth = {blob: {"type": "pattern", "pattern": "Bearer <password>", "password": token}} if token else {}
    if not rctx.download(url = blob, output = apk, sha256 = digest, auth = auth, allow_fail = True).success:
        fail("alpine_tools: %s-%s for %s: neither %s nor its copy %s (%s) served the bytes of sha256 %s" % (
            name,
            entry["version"],
            arch,
            primary,
            blob,
            "with the pull token" if token else "its token request answered no token",
            digest,
        ))

def _alpine_tools_impl(rctx):
    arch = rctx.attr.arch
    lock = json.decode(rctx.read(rctx.attr.lock))
    release = lock["release"]
    packages = lock["packages"]
    registry = ci_tools_registry(rctx.read(rctx.attr.ci_tools))
    if not registry or "/" not in registry:
        fail("alpine_tools: %s names no registry: <host>/<path>, where each package's copy lives" % rctx.attr.ci_tools)
    for name in sorted(packages.keys()):
        entry = packages[name]
        _fetch_package(rctx, release, arch, name, entry, registry)
        rctx.extract(archive = "downloads/%s.tar.gz" % name, output = "pkg/" + name)

        # The package's own metadata (.PKGINFO, its signature, install scripts): no program reads
        # it, and its names are no valid labels.
        for member in rctx.path("pkg/" + name).readdir():
            if member.basename.startswith("."):
                rctx.delete(member)

    # ca-certificates-bundle's compatibility links for OpenSSL 1.1, a link to a directory, which no
    # program here reads.
    rctx.delete("pkg/ca-certificates-bundle/etc/ssl1.1")

    # The loader's own search path, empty. musl reads <its prefix>/etc/ld-musl-<arch>.path, the
    # prefix being the directory above the one the loader runs from, and with no such file
    # searches /lib, /usr/local/lib and /usr/lib of the host for a library --library-path does
    # not hold. An empty file is an empty search path, so a library the packages lack fails to
    # load whatever the host holds.
    rctx.file("pkg/musl/etc/ld-musl-%s.path" % arch, "", executable = False)

    library_path = ":".join([
        "$p/%s/%s" % (name, sub)
        for name in sorted(packages.keys())
        for sub in ["lib", "usr/lib"]
        if rctx.path("pkg/%s/%s" % (name, sub)).exists
    ])
    for name, program in _PROGRAMS.items():
        rctx.file("bin/" + name, _wrapper(rctx, release, library_path, program))

    # Git's exec path. Each program Git starts from it by name gets the loader wrapper; each shell
    # command and the libraries those source keep their bytes and run by their own #!/bin/sh.
    core = "git/usr/libexec/git-core"
    kinds = {}
    for helper in rctx.path("pkg/" + core).readdir():
        name = helper.basename
        if name == "mergetools":
            for tool in helper.readdir():
                rctx.file("exec/mergetools/" + tool.basename, rctx.read(tool), executable = False)
            continue
        if name in _SOURCED:
            rctx.file("exec/" + name, rctx.read(helper), executable = False)
            continue
        real = str(helper.realpath)
        if real not in kinds:
            head = rctx.read(helper)[:4]
            if head.startswith("#!"):
                kinds[real] = "script"
            elif head == "\177ELF":
                kinds[real] = "elf"
            else:
                fail("alpine_tools: %s is neither a #! script nor an ELF program" % helper)
        if kinds[real] == "script":
            rctx.file("exec/" + name, rctx.read(helper), executable = True)
        else:
            rctx.file("exec/" + name, _wrapper(rctx, release, library_path, core + "/" + name))

    rctx.delete("downloads")
    rctx.file("BUILD.bazel", _BUILD)

alpine_tools = repository_rule(
    implementation = _alpine_tools_impl,
    attrs = {
        "arch": attr.string(mandatory = True, values = ["x86_64", "aarch64"]),
        "ci_tools": attr.label(default = "//:.github/ci-tools.yaml", allow_single_file = True, doc = "The tool manifest whose registry: names the package each APK's copy lives in."),
        "lock": attr.label(default = "//bazel/tools:alpine-tools.lock.json", allow_single_file = True),
    },
    doc = "Alpine's git, curl, openssl, flock and ssh-keygen for one CPU, with the musl loader and libraries they load.",
)
