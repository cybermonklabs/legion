"""Playwright's Chromium, as `playwright install chromium` lays it out, as a repository a test holds
(bazel/tools/defs.bzl's playwright_chromium tool).

playwright_browsers: each archive of `archives` (its directory, then its sha256 and its addresses),
extracted under that directory, which is the one Playwright's own install gives it at its revision:
Chrome for Testing, which `chromium.executablePath()` names and e2e/global-setup.ts looks for; its
headless shell, which Playwright launches for a headless Chromium page; and ffmpeg, which records a
page's video. A test that names the repository's root in PLAYWRIGHT_BROWSERS_PATH launches them and
downloads nothing. Beside them, host-runtime.json: the sha256 of each system library each program of
`programs` loads from the host (ldd's closure, as bazel/deb/repositories.bzl keys its packages'
programs), and of each file of the host's fontconfig configuration and font directories, from which
Chromium draws text. The repository watches each of them, so a host whose libraries or fonts differ
fetches it again and gives every test that holds it another key. A host that is not Linux x86_64
cannot run them, and its host-runtime.json names the host and no digest: every test that holds them
is an x86_64 test (the filegroup's target_compatible_with), which no such host runs.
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
        "programs": attr.string_list(
            mandatory = True,
            doc = "The programs, from the repository's root, whose host libraries host-runtime.json holds.",
        ),
    },
    doc = "Playwright's Chromium, laid out as its install lays it out, with the digests of the host libraries and fonts it reads.",
)
