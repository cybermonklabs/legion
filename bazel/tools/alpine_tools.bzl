"""Alpine Git and curl, run with the repository's own musl loader.

The repository fetches each package of bazel/tools/alpine-tools.lock.json for one CPU (x86_64
or aarch64) from Alpine's CDN, with a GHCR blob as a fallback if the mirror holds it. Both
sources must match the pinned SHA-256. Bazel unpacks the APK (a tar.gz stream) into pkg/<package>.
LEGION_ALPINE_CDN and LEGION_ALPINE_COPY_BASE replace the two hosts for tests.
A wrapper starts each program with the pinned loader and libraries. Each program's wrapper is alone
in its directory (bin/git, curl/curl), the directory a test's declared tool puts first on PATH, so
a test that names one of the two gets no other. Git's attributes are off, and
its system configuration is too unless the caller names a file (GIT_CONFIG_SYSTEM). Its templates
come from the pinned packages, and so do its network trust roots wherever neither the caller's
environment nor git's configuration names a bundle. Git's helper path holds its shell commands
and wraps each executable with the same loader. curl always takes OpenSSL's configuration and
modules from the pinned packages, and runs with no LD_PRELOAD. Each transfer trusts the pinned
bundle (SSL_CERT_FILE) and the bundle's directory (SSL_CERT_DIR), which holds no hashed name, so
libcurl's built-in file and directory, /etc/ssl/cert.pem and /etc/ssl/certs, add none to the
verification of a server or an HTTPS proxy. A caller's SSL_CERT_FILE or SSL_CERT_DIR replaces the
matching default, and a caller's CURL_CA_BUNDLE replaces SSL_CERT_FILE. curl reads neither variable
for a transfer that names --cacert or --capath, and never reads one for a proxy's file, so the
wrapper passes them as --cacert, --capath and --proxy-cacert where each of curl's operations
starts: after the -q it passes first, so curl reads no .curlrc, and after each --next or -:, alone
or in a group of short options (-s:). A proxy's directory is --capath's. It reads the arguments as
curl does: an option's value is no separator, a short option that takes a value ends its group,
and every argument after -- is a URL. _CURL_VALUE_OPTIONS and _CURL_VALUE_LETTERS name curl
8.14.1's options that take a value: those its --help all shows with one, and --krb4, which it
leaves out; //bazel/tools/curlwrapper:curlwrapper_test compares them with the pinned curl. A
caller's own --cacert, --capath or --proxy-cacert comes later in its operation and replaces the one
the wrapper passed, and its --proxy-capath replaces the proxy's directory. Before curl starts, the
wrapper reads each config file that -K or --config names, and standard input for -, once, with
the pinned curl, and passes curl the bytes it read: a file's on a descriptor of their own
(/dev/fd/3 and up), standard input's on standard input. It exits 2 instead of starting curl for a
config that curl cannot read or that holds a NUL byte, where a config line starts another
operation (next, --next, -: or a group of short options that holds :), names another config file
or imports a variable, and for --expand-config and --expand-variable, which curl reads only after
expanding variables. It also exits 2 for an option that skips a certificate check or trusts the
system's roots (-k, --insecure, --proxy-insecure, --doh-insecure, --ca-native, --proxy-ca-native),
on the command line or in a config: no caller of the curl tool uses one. The shell that starts
curl assigns no variable but those it exports for curl. Before curl starts, it checks that each
variable that --variable %name imports holds the value the caller gave the shell, and exits 2
where the shell's start changed it, as a shell sets PWD to its working directory.

Fetching runs no program of the host: each helper's kind is read from its first bytes.
"""

load("//bazel:ci_tools.bzl", "ci_tools_registry")

_SOURCED = ["git-mergetool--lib", "git-sh-i18n", "git-sh-setup"]

_DAEMON_HELPERS = ["git-daemon", "git-http-backend"]

_PROGRAMS = {
    "bin/git": "git/usr/bin/git",
    "curl/curl": "curl/usr/bin/curl",
}

_CURL_VALUE_OPTIONS = [
    "abstract-unix-socket",
    "alt-svc",
    "aws-sigv4",
    "cacert",
    "capath",
    "cert",
    "cert-type",
    "ciphers",
    "config",
    "connect-timeout",
    "connect-to",
    "continue-at",
    "cookie",
    "cookie-jar",
    "create-file-mode",
    "crlfile",
    "curves",
    "data",
    "data-ascii",
    "data-binary",
    "data-raw",
    "data-urlencode",
    "delegation",
    "dns-interface",
    "dns-ipv4-addr",
    "dns-ipv6-addr",
    "dns-servers",
    "doh-url",
    "dump-header",
    "ech",
    "egd-file",
    "engine",
    "etag-compare",
    "etag-save",
    "expect100-timeout",
    "form",
    "form-string",
    "ftp-account",
    "ftp-alternative-to-user",
    "ftp-method",
    "ftp-port",
    "ftp-ssl-ccc-mode",
    "happy-eyeballs-timeout-ms",
    "haproxy-clientip",
    "header",
    "help",
    "hostpubmd5",
    "hostpubsha256",
    "hsts",
    "interface",
    "ip-tos",
    "ipfs-gateway",
    "json",
    "keepalive-cnt",
    "keepalive-time",
    "key",
    "key-type",
    "krb",
    "krb4",
    "libcurl",
    "limit-rate",
    "local-port",
    "login-options",
    "mail-auth",
    "mail-from",
    "mail-rcpt",
    "max-filesize",
    "max-redirs",
    "max-time",
    "netrc-file",
    "noproxy",
    "oauth2-bearer",
    "output",
    "output-dir",
    "parallel-max",
    "pass",
    "pinnedpubkey",
    "preproxy",
    "proto",
    "proto-default",
    "proto-redir",
    "proxy",
    "proxy-cacert",
    "proxy-capath",
    "proxy-cert",
    "proxy-cert-type",
    "proxy-ciphers",
    "proxy-crlfile",
    "proxy-header",
    "proxy-key",
    "proxy-key-type",
    "proxy-pass",
    "proxy-pinnedpubkey",
    "proxy-service-name",
    "proxy-tls13-ciphers",
    "proxy-tlsauthtype",
    "proxy-tlspassword",
    "proxy-tlsuser",
    "proxy-user",
    "proxy1.0",
    "pubkey",
    "quote",
    "random-file",
    "range",
    "rate",
    "referer",
    "request",
    "request-target",
    "resolve",
    "retry",
    "retry-delay",
    "retry-max-time",
    "sasl-authzid",
    "service-name",
    "sigalgs",
    "socks4",
    "socks4a",
    "socks5",
    "socks5-gssapi-service",
    "socks5-hostname",
    "speed-limit",
    "speed-time",
    "ssl-sessions",
    "stderr",
    "telnet-option",
    "tftp-blksize",
    "time-cond",
    "tls-max",
    "tls13-ciphers",
    "tlsauthtype",
    "tlspassword",
    "tlsuser",
    "trace",
    "trace-ascii",
    "trace-config",
    "unix-socket",
    "upload-file",
    "upload-flags",
    "url",
    "url-query",
    "user",
    "user-agent",
    "variable",
    "vlan-priority",
    "write-out",
]

_CURL_VALUE_LETTERS = "ACDEFHKPQTUXYbcdehmortuwxyz"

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

_CURL_WRAPPER = r"""#!/bin/sh
# {program} of Alpine {release}, run by the repository's musl loader with its own libraries.
# This shell assigns no variable but those it exports for curl. A subshell reads the arguments and,
# with the pinned curl, each config file they name once, and prints the commands that start curl,
# which this shell evaluates. Those first check that each variable that --variable %name imports
# still holds the value this shell's caller gave it, which the start of a shell can change (PWD).
eval "$(
    nl='
'
    pair='--cacert "$SSL_CERT_FILE" --capath "$SSL_CERT_DIR" --proxy-cacert "$SSL_CERT_FILE"'
    trust='makes curl skip a certificate check or trust the roots of the system, beyond the roots the wrapper pins'
    import='imports an environment variable, which the wrapper checks only in --variable %name on the command line'
    refuse() {{
        printf 'curl wrapper: %s\n' "$1" >&2
        printf '%s\n' 'exit 2'
        exit
    }}
    quote() {{
        q=$1
        quoted=
        while :; do
            case $q in
                (*\'*)
                    quoted=$quoted${{q%%\'*}}\'\\\'\'
                    q=${{q#*\'}}
                    ;;
                (*) break ;;
            esac
        done
        quoted=\'$quoted$q\'
    }}
    classify() {{
        kind=
        rest=
        case $1 in
            (-[!-]*)
                n=${{1#-}}
                while [ -n "$n" ]; do
                    c=${{n%"${{n#?}}"}}
                    n=${{n#?}}
                    case $c in
                        (:) kind=next; return ;;
                        (k) kind=trust; return ;;
                        ([{curl_value_letters}]) kind=value; rest=$n; [ "$c" != K ] || kind=config; return ;;
                    esac
                done
                ;;
            (*)
                n=${{1#--}}
                case $n in
                    (next|expand-next) kind=next ;;
                    (config) kind=config ;;
                    (expand-config) kind=expand ;;
                    (variable) kind=variable ;;
                    (expand-variable) kind=import ;;
                    (no-*) ;;
                    (insecure|proxy-insecure|doh-insecure|ca-native|proxy-ca-native) kind=trust ;;
                    (expand-insecure|expand-proxy-insecure|expand-doh-insecure|expand-ca-native|expand-proxy-ca-native) kind=trust ;;
                    (*) case ${{n#expand-}} in ({curl_values}) kind=value ;; esac ;;
                esac
                ;;
        esac
    }}
    inspect() {{
        encoded=$(LD_PRELOAD= OPENSSL_MODULES="$p/libcrypto3/usr/lib/ossl-modules" OPENSSL_ENGINES="$p/libcrypto3/usr/lib/engines-3" OPENSSL_CONF="$p/libcrypto3/etc/ssl/openssl.cnf" \
            "$p/musl/lib/ld-musl-{arch}.so.1" --library-path "{library_path}" "$p/{program}" -q -s -o /dev/null --variable "c@$1" --expand-write-out '{{{{c:url}}}}' file:///dev/null 2>/dev/null)
    }}
    decode() {{
        e=$1
        f=
        while [ -n "$e" ]; do
            case $e in
                (%*)
                    h=${{e#%}}
                    e=${{h#??}}
                    h=${{h%"$e"}}
                    v=$((0x$h))
                    f=$f\\$((v / 64))$((v / 8 % 8))$((v % 8))
                    ;;
                (*)
                    l=${{e%%\%*}}
                    f=$f$l
                    e=${{e#"$l"}}
                    ;;
            esac
        done
        decoded=$(printf "x$f"x)
        decoded=${{decoded#x}}
        decoded=${{decoded%x}}
    }}
    readconfig() {{
        text=
        lineno=0
        t=$decoded
        while [ -n "$t" ]; do
            line=${{t%%"$nl"*}}
            t=${{t#"$line"}}
            t=${{t#"$nl"}}
            lineno=$((lineno + 1))
            text=$text$line$nl
            w=$line
            while :; do
                case $w in
                    ([[:blank:]]*) w=${{w#?}} ;;
                    (*) break ;;
                esac
            done
            case $w in
                (-*) w=${{w%%[[:blank:]]*}} ;;
                (*) w=${{w%%[[:blank:]=:]*}} ;;
            esac
            classify "$w"
            case $kind in
                (next) refuse "$1, line $lineno: $w starts another operation, which gets no pinned trust roots from the wrapper; start each operation on the command line (--next)" ;;
                (config|expand) refuse "$1, line $lineno: $w reads another config file; name each config file on the command line" ;;
                (trust) refuse "$1, line $lineno: $w $trust" ;;
                (import) refuse "$1, line $lineno: $w $import" ;;
                (variable) case $line in (*%*) refuse "$1, line $lineno: $w $import" ;; esac ;;
            esac
        done
    }}
    config() {{
        path=
        if [ "$1" = - ]; then
            [ -z "$stdin" ] || return 0
            stdin=1
            where='the config on standard input'
        else
            where=$1
        fi
        inspect "$1" || refuse "$where: the pinned curl cannot read it, and the wrapper passes curl only a config it read"
        case $encoded in
            (*%00*) refuse "$where holds a NUL byte, where curl ends its line and the wrapper would not" ;;
        esac
        decode "$encoded"
        readconfig "$where"
        if [ "$1" = - ]; then
            heredoc 0
            return
        fi
        [ -d /dev/fd ] || refuse "$1: this machine has no /dev/fd, through which the wrapper passes curl the config file it read"
        while :; do
            fd=$((fd + 1))
            [ "$fd" -le 9 ] || refuse "$1: no file descriptor from 3 to 9 is free to pass curl the config file the wrapper read"
            {{ true >&"$fd"; }} 2>/dev/null || break
        done
        heredoc "$fd"
        path=/dev/fd/$fd
    }}
    variable() {{
        case $1 in
            (%*) ;;
            (*) return 0 ;;
        esac
        name=${{1#%}}
        name=${{name%%[!A-Za-z0-9_]*}}
        case $name in
            ([A-Za-z_]*) ;;
            (*) refuse "--variable $1: the wrapper checks only a variable whose name starts with a letter or _" ;;
        esac
        if [ -z "$environ" ]; then
            inspect "/proc/$$/environ" || refuse "--variable $1: the pinned curl cannot read /proc/$$/environ, the environment that the wrapper's caller gave it"
            environ=%00$encoded
        fi
        quote "curl wrapper: --variable %$name: the shell that runs the wrapper changed $name from what its caller gave it, so curl would not read the caller's value"
        m=$quoted
        case $environ in
            (*"%00$name%3D"*)
                v=${{environ#*"%00$name%3D"}}
                decode "${{v%%\%00*}}"
                quote "$decoded"
                checks="$checks{{ [ \"\${{$name+x}}\" = x ] && [ \"\$$name\" = $quoted ]; }} || {{ printf '%s\n' $m >&2; exit 2; }}$nl"
                ;;
            (*) checks="$checks[ -z \"\${{$name+x}}\" ] || {{ printf '%s\n' $m >&2; exit 2; }}$nl" ;;
        esac
    }}
    heredoc() {{
        d=CURL_CONFIG
        while :; do
            case $nl$text in
                (*"$nl$d$nl"*) d=${{d}}_ ;;
                (*) break ;;
            esac
        done
        redirections="$redirections $1<<'$d'"
        documents=$documents$text$d$nl
    }}
    if command -v readlink >/dev/null; then
        self=$(readlink -f -- "$0")
    else
        self=$(/usr/bin/readlink -f -- "$0")
    fi || refuse "readlink -f -- $0 failed"
    p=${{self%/*/*}}/pkg
    words=
    take=
    end=
    i=0
    fd=2
    stdin=
    redirections=
    documents=
    environ=
    checks=
    for a do
        i=$((i + 1))
        word="\"\${{$i}}\""
        if [ -n "$take" ]; then
            case $take in
                (config)
                    config "$a"
                    if [ -n "$path" ]; then
                        quote "$path"
                        word=$quoted
                    fi
                    ;;
                (variable) variable "$a" ;;
            esac
            take=
        elif [ -z "$end" ]; then
            case $a in
                (--) end=1 ;;
                (-?*)
                    classify "$a"
                    case $kind in
                        (next) word="$word $pair" ;;
                        (expand) refuse "$a: curl names this config file only after expanding variables, later than the wrapper reads config files; use --config" ;;
                        (import) refuse "$a: curl reads this definition only after expanding variables, so the wrapper cannot check the variable it imports; use --variable" ;;
                        (trust) refuse "$a $trust" ;;
                        (config|value|variable)
                            if [ -z "$rest" ]; then
                                take=$kind
                            elif [ "$kind" = config ]; then
                                quote "${{a%"$rest"}}"
                                head=$quoted
                                config "$rest"
                                if [ -n "$path" ]; then
                                    quote "$path"
                                    word="$head $quoted"
                                fi
                            fi
                            ;;
                    esac
                    ;;
            esac
        fi
        words="$words $word"
    done
    printf '%s' "$checks"
    quote "$p/libcrypto3/usr/lib/ossl-modules"
    modules=$quoted
    quote "$p/libcrypto3/usr/lib/engines-3"
    engines=$quoted
    quote "$p/libcrypto3/etc/ssl/openssl.cnf"
    printf 'export OPENSSL_MODULES=%s OPENSSL_ENGINES=%s OPENSSL_CONF=%s\n' "$modules" "$engines" "$quoted"
    printf '%s\n' 'unset LD_PRELOAD' 'if [ -n "${{CURL_CA_BUNDLE:-}}" ]; then SSL_CERT_FILE=$CURL_CA_BUNDLE; unset CURL_CA_BUNDLE; fi'
    quote "$p/ca-certificates-bundle/etc/ssl/certs/ca-certificates.crt"
    printf '[ -n "${{SSL_CERT_FILE:-}}" ] || SSL_CERT_FILE=%s\n' "$quoted"
    quote "$p/ca-certificates-bundle/etc/ssl/certs"
    printf '[ -n "${{SSL_CERT_DIR:-}}" ] || SSL_CERT_DIR=%s\n' "$quoted"
    printf '%s\n' 'export SSL_CERT_FILE SSL_CERT_DIR'
    quote "$p/musl/lib/ld-musl-{arch}.so.1"
    loader=$quoted
    quote "{library_path}"
    libraries=$quoted
    quote "$p/{program}"
    printf 'exec %s --library-path %s %s -q %s%s%s\n%s%s\n' "$loader" "$libraries" "$quoted" "$pair" "$words" "$redirections" "$documents" 'exit 2'
)"
exit 2
"""

_BUILD = """package(default_visibility = ["//visibility:public"])

filegroup(
    name = "runtime",
    srcs = glob(["pkg/**", "exec/**"], exclude_directories = 1),
)
""" + "".join([
    'filegroup(name = "{0}", srcs = ["{1}"], data = [":runtime"])\n'.format(wrapper.rpartition("/")[2], wrapper)
    for wrapper in sorted(_PROGRAMS.keys())
])

def _wrapper(rctx, release, library_path, program):
    if program == _PROGRAMS["curl/curl"]:
        return _CURL_WRAPPER.format(
            arch = rctx.attr.arch,
            curl_value_letters = _CURL_VALUE_LETTERS,
            curl_values = "|".join(_CURL_VALUE_OPTIONS),
            library_path = library_path,
            program = program,
            release = release,
        )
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
        fail("alpine_tools: %s; %s" % (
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
    for wrapper, program in _PROGRAMS.items():
        rctx.file(wrapper, _wrapper(rctx, release, library_path, program))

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
    doc = "Alpine Git and curl for one CPU, with their pinned loader and libraries.",
)
