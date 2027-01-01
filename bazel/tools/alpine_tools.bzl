"""Alpine Git and strace, run with the repository's own musl loader.

The repository fetches each package of bazel/tools/alpine-tools.lock.json for one CPU (x86_64
or aarch64) from Alpine's CDN, with a GHCR blob as a fallback if the mirror holds it. Both
sources must match the pinned SHA-256. Bazel unpacks the APK (a tar.gz stream) into pkg/<package>.
LEGION_ALPINE_CDN and LEGION_ALPINE_COPY_BASE replace the two hosts for tests.
A wrapper starts each program with the pinned loader and libraries. Git's attributes are off, and
its system configuration is too unless the caller names a file (GIT_CONFIG_SYSTEM). Its templates
come from the pinned packages, and so do its network trust roots wherever neither the caller's
environment nor git's configuration names a bundle. Git's helper path holds its shell commands
and wraps each executable with the same loader.

Fetching runs no program of the host: each helper's kind is read from its first bytes.
"""

load("//bazel:ci_tools.bzl", "ci_tools_registry")

_SOURCED = ["git-mergetool--lib", "git-sh-i18n", "git-sh-setup"]

_DAEMON_HELPERS = ["git-daemon", "git-http-backend"]

_PROGRAMS = {
    "git": "git/usr/bin/git",
}

_WRAPPER = """#!/bin/sh
# {program} of Alpine {release}, run by the repository's musl loader with its own libraries.
# It finds itself through its links with the PATH's readlink, or the system's where a caller's PATH
# holds none (a fixture that names only git), as it takes the system's /bin/sh.
case "${{readlink+x}}:$-" in
    x:*|*a*) readlink=$(command -v readlink) || readlink=/usr/bin/readlink ;;
    *)
        readlink=readlink
        command -v readlink >/dev/null || readlink=/usr/bin/readlink
        ;;
esac
self=$("$readlink" -f -- "$0") || exit 2
here=${{self%/*/*}}
p=$here/pkg
run() {{ "$p/musl/lib/ld-musl-{arch}.so.1" --library-path "{library_path}" "$@"; }}
: "${{GIT_EXEC_PATH:=$here/exec}}"
# The host's /etc/gitconfig is no input: a git reads a system file only where its caller names one.
[ -n "${{GIT_CONFIG_SYSTEM:-}}" ] || : "${{GIT_CONFIG_NOSYSTEM:=1}}"
: "${{GIT_ATTR_NOSYSTEM:=1}}"
export GIT_EXEC_PATH GIT_ATTR_NOSYSTEM
[ -z "${{GIT_CONFIG_NOSYSTEM:-}}" ] || export GIT_CONFIG_NOSYSTEM
case "${{0##*/}}" in
    git)
        : "${{GIT_TEMPLATE_DIR:=$p/git-init-template/usr/share/git-core/templates}}"
        export GIT_TEMPLATE_DIR
        ;;
    git-remote-http|git-remote-https)
        export OPENSSL_MODULES="$p/libcrypto3/usr/lib/ossl-modules" OPENSSL_ENGINES="$p/libcrypto3/usr/lib/engines-3"
        : "${{OPENSSL_CONF:=$p/libcrypto3/etc/ssl/openssl.cnf}}"
        export OPENSSL_CONF
        # The pinned roots are the default: a GIT_SSL_CAINFO would outrank every http.sslCAInfo, so it
        # is set only where neither the caller's environment nor git's configuration for the URL
        # (http.<url>.sslCAInfo included) names a bundle.
        if [ -z "${{GIT_SSL_CAINFO:-}}" ] && ! run "$p/git/usr/bin/git" config --get-urlmatch http.sslcainfo "${{2:-$1}}" > /dev/null 2>&1; then
            GIT_SSL_CAINFO=$p/ca-certificates-bundle/etc/ssl/certs/ca-certificates.crt
            export GIT_SSL_CAINFO
        fi
        ;;
esac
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

def alpine_registry(rctx):
    registry = ci_tools_registry(rctx.read(rctx.attr.ci_tools))
    if not registry or "/" not in registry:
        fail("alpine_tools: %s names no registry: <host>/<path>, where each package's copy lives" % rctx.attr.ci_tools)
    return registry

def fetch_alpine_packages(rctx, release, arches, packages, registry):
    """Downloads and verifies the APKs at downloads/<arch>/<package>.tar.gz.

    Starts both architectures together when the caller needs both.
    Alpine's CDN can remove superseded APKs, so each pinned digest has a registry copy."""
    host, _, path = registry.partition("/")
    base = rctx.getenv("LEGION_ALPINE_COPY_BASE", "https://" + host)
    cdn = rctx.getenv("LEGION_ALPINE_CDN", "https://dl-cdn.alpinelinux.org")

    token = _pull_token(rctx, "%s/token?service=%s&scope=repository:%s:pull" % (base, host, path))
    pending = []
    for arch in arches:
        for name in sorted(packages.keys()):
            entry = packages[name]
            digest = entry[arch]
            copy = "%s/v2/%s/blobs/sha256:%s" % (base, path, digest)
            apk = "%s/alpine/%s/main/%s/%s-%s.apk" % (cdn, release, arch, name, entry["version"])
            auth = {copy: {"type": "pattern", "pattern": "Bearer <password>", "password": token}} if token else {}
            download = rctx.download(
                url = [apk, copy],
                output = "downloads/%s/%s.tar.gz" % (arch, name),
                sha256 = digest,
                auth = auth,
                allow_fail = True,
                block = False,
            )
            pending.append((arch, "%s-%s (sha256 %s): neither %s nor its copy %s" % (name, entry["version"], digest, apk, copy), download))
    failed = {}
    for arch, failure, download in pending:
        if not download.wait().success:
            failed.setdefault(arch, []).append(failure)
    if failed:
        fail("alpine_tools: %s. %s. Run Publish Alpine tools mirror with the commit that contains this lock." % (
            "; ".join(["for %s, %s served the bytes the lock pins" % (arch, "; ".join(errors)) for arch, errors in failed.items()]),
            "the copy was asked for with the pull token" if token else "the token request answered no token, so the copy was asked for with none",
        ))

def _alpine_tools_impl(rctx):
    arch = rctx.attr.arch
    lock = json.decode(rctx.read(rctx.attr.lock))
    release = lock["release"]
    packages = lock["packages"]
    fetch_alpine_packages(rctx, release, [arch], packages, alpine_registry(rctx))
    for name in sorted(packages.keys()):
        rctx.extract(archive = "downloads/%s/%s.tar.gz" % (arch, name), output = "pkg/" + name)

        for member in rctx.path("pkg/" + name).readdir():
            if member.basename.startswith("."):
                rctx.delete(member)

    rctx.delete("pkg/ca-certificates-bundle/etc/ssl1.1")

    rctx.file("pkg/musl/etc/ld-musl-%s.path" % arch, "", executable = False)

    library_path = ":".join([
        "$p/%s/%s" % (name, sub)
        for name in sorted(packages.keys())
        for sub in ["lib", "usr/lib"]
        if rctx.path("pkg/%s/%s" % (name, sub)).exists
    ])
    for name, program in _PROGRAMS.items():
        rctx.file("bin/" + name, _wrapper(rctx, release, library_path, program))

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

    for name in _DAEMON_HELPERS:
        program = "git-daemon/usr/libexec/git-core/" + name
        if rctx.read("pkg/" + program)[:4] != "\177ELF":
            fail("alpine_tools: pkg/%s is no ELF program" % program)
        rctx.file("exec/" + name, _wrapper(rctx, release, library_path, program))

    rctx.delete("downloads")
    rctx.file("BUILD.bazel", _BUILD)

alpine_tools = repository_rule(
    implementation = _alpine_tools_impl,
    attrs = {
        "arch": attr.string(mandatory = True, values = ["x86_64", "aarch64"]),
        "ci_tools": attr.label(default = "//:.github/ci-tools.yaml", allow_single_file = True, doc = "The tool manifest whose registry: names the package each APK's copy lives in."),
        "lock": attr.label(default = "//bazel/tools:alpine-tools.lock.json", allow_single_file = True),
    },
    doc = "Alpine Git for one CPU, with its pinned loader and libraries.",
)

_STRACE_LIBRARIES = ["musl", "zlib", "zstd-libs"]

_STRACE_WRAPPER = """#!/bin/sh
self=$(readlink -f -- "$0" 2>/dev/null || /usr/bin/readlink -f -- "$0") || exit 2
p=${{self%/*/*}}/pkg
exec "$p/musl/lib/ld-musl-{arch}.so.1" --library-path "{library_path}" "$p/strace/usr/bin/strace" "$@"
"""

def _alpine_strace_impl(rctx):
    arch = rctx.attr.arch
    lock = json.decode(rctx.read(rctx.attr.lock))
    packages = {name: lock["packages"][name] for name in _STRACE_LIBRARIES}
    packages.update(lock["strace_packages"])
    fetch_alpine_packages(rctx, lock["release"], [arch], packages, alpine_registry(rctx))
    for name in sorted(packages.keys()):
        rctx.extract(archive = "downloads/%s/%s.tar.gz" % (arch, name), output = "pkg/" + name)
        for member in rctx.path("pkg/" + name).readdir():
            if member.basename.startswith("."):
                rctx.delete(member)
    rctx.file("pkg/musl/etc/ld-musl-%s.path" % arch, "", executable = False)
    library_path = ":".join([
        "$p/%s/%s" % (name, sub)
        for name in sorted(packages.keys())
        for sub in ["lib", "usr/lib"]
        if rctx.path("pkg/%s/%s" % (name, sub)).exists
    ])
    rctx.file("bin/strace", _STRACE_WRAPPER.format(arch = arch, library_path = library_path))
    rctx.delete("downloads")
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])

filegroup(name = "strace", srcs = ["bin/strace"], data = glob(["pkg/**"], exclude_directories = 1))
""")

alpine_strace = repository_rule(
    implementation = _alpine_strace_impl,
    attrs = {
        "arch": attr.string(mandatory = True, values = ["x86_64", "aarch64"]),
        "ci_tools": attr.label(default = "//:.github/ci-tools.yaml", allow_single_file = True, doc = "The tool manifest whose registry: names the package each APK's copy lives in."),
        "lock": attr.label(default = "//bazel/tools:alpine-tools.lock.json", allow_single_file = True),
    },
    doc = "Alpine strace for one CPU, with its pinned loader and libraries: the packages of strace_packages and _STRACE_LIBRARIES.",
)
