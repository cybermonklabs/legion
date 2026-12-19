"""Playwright's Chromium, as `playwright install chromium` lays it out, as a repository a test holds
(bazel/tools/defs.bzl's playwright_chromium tool).

playwright_browsers: each archive of `archives` (its directory, then its sha256 and its addresses),
extracted under that directory, which is the one Playwright's own install gives it at its revision:
Chrome for Testing, which `chromium.executablePath()` names and e2e/global-setup.ts looks for; its
headless shell, which Playwright launches for a headless Chromium page; and ffmpeg, which records a
page's video. A test that names the repository's root in PLAYWRIGHT_BROWSERS_PATH launches them and
downloads nothing. Beside them, host-runtime.json: the sha256 of each system library each program of
`programs` loads from the host (ldd's closure, as bazel/deb/repositories.bzl keys its packages'
programs), of each library of `opened` the loader's cache names, which Chromium opens at run time
with dlopen and ldd does not list, with that library's own closure, of each file of the host's
fontconfig configuration and font directories, from which Chromium draws text, of each file of
glibc's compiled locales and its locale aliases and conversion modules, of the zone files a process
reads for its local time, and of the Vulkan loader's layer directories, which only the browser
lists. The repository watches each of them, and the loader's cache, which names the library dlopen
opens for each soname, so a host whose libraries, fonts, locales, zones or layers differ fetches it
again and gives every test that holds it another key. The host files that every program the harness
runs reads, the loader's cache among them, are keyed apart (bazel/host_files.bzl, MODULE.bazel's
dispatch_e2e_host). A host that is not Linux x86_64 cannot run them, and its host-runtime.json names
the host and no digest: every test that holds them is an x86_64 test (the filegroup's
target_compatible_with), which no such host runs.
"""

# The host's fontconfig configuration, the font directories Ubuntu's fonts.conf names, and the
# configuration files /etc/fonts/conf.d links into, whose directory fontconfig also reads. The user
# directories it names too are under HOME, which a test's runner makes its own.
_FONTS = ["/etc/fonts", "/usr/share/fontconfig", "/usr/share/fonts", "/usr/local/share/fonts"]

# glibc's compiled locales, the locale archive and each locale's own directory, from which a process
# under the job's LANG and LC_ALL reads its character classes, collation and formats; the aliases
# setlocale reads a locale's name through; and the cache of the conversion modules iconv loads.
_LOCALES = [
    "/usr/lib/locale",
    "/usr/share/locale/locale.alias",
    "/usr/lib/x86_64-linux-gnu/gconv/gconv-modules.cache",
]

# The directories the Vulkan loader Chromium starts lists for layers: a layer a host installs there
# is loaded into the browser. A host may have none of their files, which keys nothing of them but
# their absence.
_VULKAN = ["/etc/vulkan"]

# The zone files a process reads for its local time: /etc/localtime where TZ is unset, and glibc's
# UTC zone where TZ=UTC, as packages/dispatch/e2e/embedder-run.sh and ask-card-run.sh set it.
_ZONES = ["/etc/localtime", "/usr/share/zoneinfo/UTC"]

_BUILD = """\
exports_files(["host-runtime.json"], visibility = ["//visibility:public"])

filegroup(
    name = "browsers",
    srcs = ["host-runtime.json"] + glob({directories}),
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    visibility = ["//visibility:public"],
)
"""

def _hashes(rctx, paths, what):
    """{path: sha256} of each file of paths."""
    if not paths:
        return {}
    result = rctx.execute(["sha256sum", "--"] + paths)
    if result.return_code != 0:
        fail("playwright_browsers: cannot hash the host's %s: %s" % (what, result.stderr))
    hashes = {}
    for line in result.stdout.splitlines():
        digest, _, path = line.partition("  ")
        hashes[path] = digest
    return hashes

def _libraries(rctx, program):
    """The real paths of the system libraries ldd resolves for program, each watched."""
    result = rctx.execute(["ldd", program], environment = {"LC_ALL": "C"})
    if result.return_code != 0:
        fail("playwright_browsers: cannot resolve %s's libraries: %s" % (program, result.stderr))
    libraries = {}
    for line in result.stdout.splitlines():
        if "=> not found" in line:
            fail("playwright_browsers: the host lacks a library %s loads: %s" % (program, line.strip()))
        fields = [field for field in line.strip().replace("\t", " ").split(" ") if field]
        if "=>" in fields:
            library = fields[fields.index("=>") + 1]
        elif fields and fields[0].startswith("/"):
            library = fields[0]
        else:
            continue
        path = rctx.path(library)
        rctx.watch(path)
        rctx.watch(path.realpath)
        libraries[str(path.realpath)] = True
    if not libraries:
        fail("playwright_browsers: ldd resolved no system library for %s" % program)
    return libraries

def _opened(rctx, sonames):
    """{soname: real path, or None where the host has none} of each library the loader's cache
    (`ldconfig -p`) maps soname to for x86-64, the one dlopen loads; each found library is watched.
    A library installed or removed later rewrites /etc/ld.so.cache, which the caller watches."""
    if not sonames:
        return {}
    ldconfig = rctx.which("ldconfig") or rctx.path("/sbin/ldconfig")
    result = rctx.execute([ldconfig, "-p"], environment = {"LC_ALL": "C"})
    if result.return_code != 0:
        fail("playwright_browsers: cannot read the loader's cache with %s -p: %s" % (ldconfig, result.stderr))
    cached = {}
    for line in result.stdout.splitlines():
        name, arrow, library = line.strip().partition(" => ")
        soname, _, flags = name.partition(" ")
        if arrow and "x86-64" in flags and soname not in cached:
            cached[soname] = library
    found = {}
    for soname in sonames:
        if soname not in cached:
            found[soname] = None
            continue
        path = rctx.path(cached[soname])
        rctx.watch(path)
        rctx.watch(path.realpath)
        found[soname] = str(path.realpath)
    return found

def _files(rctx, roots, what, empty = False):
    """Every file under the roots the host has, links followed, each directory's tree and each file
    root watched. Each root is watched before its existence is read, so a root created later
    refetches this repository: path.exists watches nothing. A link that names nothing is no file a
    program reads, so find's complaint about it fails nothing; unless `empty`, roots that hold no
    file at all fail the fetch, since an empty list would key nothing of them."""
    for root in roots:
        rctx.watch(root)
    present = [root for root in roots if rctx.path(root).exists]
    for root in present:
        path = rctx.path(root)
        if path.is_dir:
            rctx.watch_tree(path)
        else:
            rctx.watch(path.realpath)
    if not present:
        return []
    result = rctx.execute(["find", "-L"] + present + ["-type", "f"])
    paths = sorted([path for path in result.stdout.splitlines() if path])
    if not paths and not empty:
        fail("playwright_browsers: find listed no file of the host's %s under %s (exit %d): %s" % (what, ", ".join(present), result.return_code, result.stderr))
    return paths

def _zones(rctx):
    """{zone path: sha256 of the file it names} of each zone file of _ZONES the host has, each path
    and the file it names watched."""
    zones = {}
    for zone in _ZONES:
        path = rctx.path(zone)
        rctx.watch(path)
        if not path.exists:
            continue
        rctx.watch(path.realpath)
        zones[zone] = _hashes(rctx, [str(path.realpath)], "zones").values()[0]
    return zones

def _playwright_browsers_impl(rctx):
    for directory, archive in rctx.attr.archives.items():
        if len(archive) < 2:
            fail("playwright_browsers: %s names no sha256 and address" % directory)
        rctx.download_and_extract(url = archive[1:], sha256 = archive[0], output = directory, type = "zip")
    programs = []
    for program in rctx.attr.programs:
        path = rctx.path(program)
        if not path.exists:
            fail("playwright_browsers: no archive holds %s" % program)
        programs.append(str(path))
    if rctx.os.name == "linux" and rctx.os.arch in ("amd64", "x86_64"):
        libraries = {}
        for program in programs:
            libraries.update(_libraries(rctx, program))
        opened = _opened(rctx, rctx.attr.opened)
        for library in opened.values():
            if library:
                libraries[library] = True
                libraries.update(_libraries(rctx, library))

        # A changed loader mapping resolves the libraries again.
        cache = rctx.path("/etc/ld.so.cache")
        if cache.exists:
            rctx.watch(cache)
        runtime = {
            "fonts": _hashes(rctx, _files(rctx, _FONTS, "fonts"), "fonts"),
            "libraries": _hashes(rctx, sorted(libraries.keys()), "libraries"),
            "locales": _hashes(rctx, _files(rctx, _LOCALES, "locales"), "locales"),
            "opened": opened,
            "schema": 3,
            "vulkan": _hashes(rctx, _files(rctx, _VULKAN, "Vulkan layers", empty = True), "Vulkan layers"),
            "zones": _zones(rctx),
        }
    else:
        runtime = {"host": "%s/%s" % (rctx.os.name, rctx.os.arch), "schema": 3}
    rctx.file("host-runtime.json", json.encode(runtime) + "\n", executable = False)
    directories = ["%s/**" % directory for directory in sorted(rctx.attr.archives.keys())]
    rctx.file("BUILD.bazel", _BUILD.format(directories = json.encode(directories)))

playwright_browsers = repository_rule(
    implementation = _playwright_browsers_impl,
    attrs = {
        "archives": attr.string_list_dict(
            mandatory = True,
            doc = "Each directory Playwright's install gives a browser at its revision (playwright-core's browsers.json), with the sha256 of the zip archive extracted into it, then the addresses that serve it, tried in order.",
        ),
        "opened": attr.string_list(
            doc = "The libraries, by soname, the programs open at run time with dlopen, which ldd does not list: host-runtime.json holds the one the loader's cache names for each, with its own closure, or none where the host has none.",
        ),
        "programs": attr.string_list(
            mandatory = True,
            doc = "The programs, from the repository's root, whose host libraries host-runtime.json holds.",
        ),
    },
    doc = "Playwright's Chromium, laid out as its install lays it out, with the digests of the host libraries, fonts, locales, zones and Vulkan layers it reads.",
)
