"""Playwright's browsers, each as `playwright install <engine>` lays it out, as a repository a test
holds (bazel/tools/defs.bzl's playwright_chromium, playwright_firefox and playwright_webkit tools).

playwright_browsers: each archive of `archives` (its directory, then its sha256 and its addresses),
extracted under that directory, which is the one Playwright's own install gives it at its revision.
For Chromium: Chrome for Testing, which `chromium.executablePath()` names and e2e/global-setup.ts
looks for; its headless shell, which Playwright launches for a headless Chromium page; and ffmpeg,
which records a page's video. For Firefox, Playwright's Firefox build; for WebKit, Playwright's
WebKit build, whose launcher (pw_run.sh) starts the MiniBrowser beside its own libraries. A test
that names the repository's root in PLAYWRIGHT_BROWSERS_PATH launches them and downloads nothing.
Beside them, host-runtime.json: the sha256 of each system library the browser loads from the host,
and of each file of the host's fontconfig configuration and font directories, from which the
browser draws text. The libraries are ldd's closure of each program of `programs` (as
bazel/deb/repositories.bzl keys its packages' programs) and of each executable and shared library
of `program_directories` (the files Playwright's own host check reads, with those directories on
LD_LIBRARY_PATH, so the archive's own libraries resolve inside it and are no host input), and each
library of `dlopen_libraries` the host's loader cache names. The repository watches each of them,
so a host whose libraries or fonts differ fetches it again and gives every test that holds it
another key. A host that is not Linux x86_64 cannot run them, and its host-runtime.json names the
host and no digest: every test that holds them is an x86_64 test (the filegroup's
target_compatible_with), which no such host runs.

The file keeps the name it had when Chromium was its one browser: the notes and comments that name
bazel/chromium.bzl are many, and a rename would only move them.
"""

# The host's fontconfig configuration and the font directories Ubuntu's fonts.conf names. The user
# directories it names too are under HOME, which a test's runner makes its own.
_FONTS = ["/etc/fonts", "/usr/share/fonts", "/usr/local/share/fonts"]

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

def _watch(rctx, library, libraries):
    """Watch library, a path ldd or the loader cache named, and its real path, and add the real
    path to libraries."""
    path = rctx.path(library)
    rctx.watch(path)
    rctx.watch(path.realpath)
    libraries[str(path.realpath)] = True

def _libraries(rctx, program, library_path = "", scanned = False):
    """The real paths of the system libraries ldd resolves for program, each watched. With
    library_path, ldd resolves with it as LD_LIBRARY_PATH, and a library it resolves inside this
    repository is the archive's own, held by the archive's sha256, so it is left out. A scanned
    file (one of program_directories) that ldd calls no dynamic executable, a script such as
    WebKit's MiniBrowser wrapper, is passed over, as Playwright's host check passes it over; a
    program named in programs must be one."""
    environment = {"LC_ALL": "C"}
    if library_path:
        environment["LD_LIBRARY_PATH"] = library_path
    result = rctx.execute(["ldd", program], environment = environment)
    if result.return_code != 0:
        if scanned and "not a dynamic executable" in result.stdout + result.stderr:
            return {}
        fail("playwright_browsers: cannot resolve %s's libraries: %s" % (program, result.stderr))
    own = str(rctx.path(".").realpath) + "/"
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
        if str(rctx.path(library).realpath).startswith(own):
            continue
        _watch(rctx, library, libraries)
    if not libraries and not scanned:
        fail("playwright_browsers: ldd resolved no system library for %s" % program)
    return libraries

def _scanned(rctx, directories):
    """Each executable or shared library directly in each of directories, as Playwright's host
    check (validateDependenciesLinux, executablesOrSharedLibraries) lists them."""
    files = []
    for directory in directories:
        result = rctx.execute(["find", str(rctx.path(directory)), "-maxdepth", "1", "-type", "f", "(", "-name", "*.so", "-o", "-name", "*.so.*", "-o", "-perm", "-u+x", ")"])
        if result.return_code != 0:
            fail("playwright_browsers: cannot list %s: %s" % (directory, result.stderr))
        listed = sorted([path for path in result.stdout.splitlines() if path])
        if not listed:
            fail("playwright_browsers: %s holds no executable and no shared library" % directory)
        files += listed
    return files

def _dlopened(rctx, names):
    """The real paths of the host libraries the loader cache names for each of names, each watched:
    the libraries a browser opens by name at run time, which no ldd lists. Playwright's host check
    reads `ldconfig -p` for them (missingDLOPENLibraries), and so does this."""
    if not names:
        return {}
    result = rctx.execute(["/sbin/ldconfig", "-p"], environment = {"LC_ALL": "C"})
    if result.return_code != 0:
        fail("playwright_browsers: cannot read the host's loader cache: %s" % result.stderr)
    libraries = {}
    for name in names:
        found = False
        for line in result.stdout.splitlines():
            fields = line.strip().split(" => ")
            if len(fields) == 2 and fields[0].startswith(name):
                _watch(rctx, fields[1].strip(), libraries)
                found = True
        if not found:
            fail("playwright_browsers: the host's loader cache names no %s, which the browser opens at run time" % name)
    return libraries

def _fonts(rctx):
    """Every file under the font directories the host has, links followed, each tree watched. Each
    root is watched before its existence is read, so a root created later refetches this
    repository: path.exists watches nothing. A link that names nothing is no file fontconfig reads,
    so find's complaint about it fails nothing; directories that hold no file at all fail the
    fetch, since an empty list would key no font."""
    for directory in _FONTS:
        rctx.watch(directory)
    present = [directory for directory in _FONTS if rctx.path(directory).exists]
    for directory in present:
        rctx.watch_tree(directory)
    if not present:
        return []
    result = rctx.execute(["find", "-L"] + present + ["-type", "f"])
    paths = sorted([path for path in result.stdout.splitlines() if path])
    if not paths:
        fail("playwright_browsers: find listed no file under %s (exit %d): %s" % (", ".join(present), result.return_code, result.stderr))
    return paths

def _playwright_browsers_impl(rctx):
    if not rctx.attr.programs and not rctx.attr.program_directories:
        fail("playwright_browsers: name the programs or the program directories whose host libraries host-runtime.json holds")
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
    for directory in rctx.attr.program_directories:
        if not rctx.path(directory).exists:
            fail("playwright_browsers: no archive holds %s" % directory)
    if rctx.os.name == "linux" and rctx.os.arch in ("amd64", "x86_64"):
        libraries = {}
        for program in programs:
            libraries.update(_libraries(rctx, program))
        library_path = ":".join([str(rctx.path(directory)) for directory in rctx.attr.program_directories])
        for program in _scanned(rctx, rctx.attr.program_directories):
            libraries.update(_libraries(rctx, program, library_path, scanned = True))
        libraries.update(_dlopened(rctx, rctx.attr.dlopen_libraries))

        # A changed loader mapping resolves the libraries again.
        cache = rctx.path("/etc/ld.so.cache")
        if cache.exists:
            rctx.watch(cache)
        runtime = {
            "fonts": _hashes(rctx, _fonts(rctx), "fonts"),
            "libraries": _hashes(rctx, sorted(libraries.keys()), "libraries"),
            "schema": 1,
        }
    else:
        runtime = {"host": "%s/%s" % (rctx.os.name, rctx.os.arch), "schema": 1}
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
        "dlopen_libraries": attr.string_list(
            doc = "Libraries the browser opens by name at run time, which no ldd lists (Playwright's dlOpenLibraries for the engine), each a name the host's loader cache (`ldconfig -p`) must hold; host-runtime.json holds every library the cache names for it.",
        ),
        "program_directories": attr.string_list(
            doc = "Directories, from the repository's root, whose executables and shared libraries host-runtime.json holds the host libraries of, resolved with these directories on LD_LIBRARY_PATH: the directories Playwright's host check reads for the engine (its linuxLddDirectories).",
        ),
        "programs": attr.string_list(
            doc = "The programs, from the repository's root, whose host libraries host-runtime.json holds.",
        ),
    },
    doc = "Playwright's browsers, laid out as its install lays them out, with the digests of the host libraries and fonts they read.",
)
