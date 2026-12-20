"""alpine_tools: Alpine's git, curl, openssl, flock and ssh-keygen, each run by the repository's own musl loader.

The repository holds every package of bazel/tools/alpine-tools.lock.json for one CPU (x86_64 or
aarch64), each fetched by its SHA-256 and unpacked by Bazel itself (an APK is a tar.gz stream), each
into pkg/<package>. A wrapper in bin/ runs a program with pkg/musl's loader and the packages'
lib directories alone, so the program reads no loader, library or configuration file of the host:
Git's system configuration and attributes are off, and its templates, OpenSSL's configuration,
modules and engines, and the certificate bundle curl, Git and OpenSSL verify with are the
packages' own (a caller's GIT_TEMPLATE_DIR, OPENSSL_CONF, CURL_CA_BUNDLE, GIT_SSL_CAINFO,
SSL_CERT_FILE or SSL_CERT_DIR still wins). exec/ is Git's exec
path: a loader wrapper for each of Git's own programs, Git's shell commands and the shell libraries
they source as the package holds them.

Fetching runs no program of the host: each helper's kind is read from its first bytes.
"""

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

def _alpine_tools_impl(rctx):
    arch = rctx.attr.arch
    lock = json.decode(rctx.read(rctx.attr.lock))
    release = lock["release"]
    packages = lock["packages"]
    for name in sorted(packages.keys()):
        entry = packages[name]
        rctx.download_and_extract(
            url = "https://dl-cdn.alpinelinux.org/alpine/%s/main/%s/%s-%s.apk" % (release, arch, name, entry["version"]),
            output = "pkg/" + name,
            sha256 = entry[arch],
            type = "tar.gz",
        )

        # The package's own metadata (.PKGINFO, its signature, install scripts): no program reads
        # it, and its names are no valid labels.
        for member in rctx.path("pkg/" + name).readdir():
            if member.basename.startswith("."):
                rctx.delete(member)

    # ca-certificates-bundle's compatibility links for OpenSSL 1.1, a link to a directory, which no
    # program here reads.
    rctx.delete("pkg/ca-certificates-bundle/etc/ssl1.1")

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

    rctx.file("BUILD.bazel", _BUILD)

alpine_tools = repository_rule(
    implementation = _alpine_tools_impl,
    attrs = {
        "arch": attr.string(mandatory = True, values = ["x86_64", "aarch64"]),
        "lock": attr.label(default = "//bazel/tools:alpine-tools.lock.json", allow_single_file = True),
    },
    doc = "Alpine's git, curl, openssl, flock and ssh-keygen for one CPU, with the musl loader and libraries they load.",
)
