"""Playwright's pinned Linux x86-64 browsers, each with its libraries and fonts.

One repository per browser a test launches: Chromium with its headless shell, Firefox, and
WebKit. Each also holds the ffmpeg Playwright records a page's video with, since Playwright finds
it beside the browser. The archives keep Playwright's directory layout. Each browser entry point
launches with the declared Debian libraries and font configuration; only the platform's glibc and
ELF loader are needed at runtime, and for WebKit also the machine's bash, with its libtinfo, and
dirname, readlink and uname, which Playwright's pw_run.sh and the archive's MiniBrowser script run.
A launcher gives the browser the declared fonts and ignores FONTCONFIG_FILE, FONTCONFIG_PATH and
FONTCONFIG_SYSROOT from its caller, so the host's fonts draw no page. The one exception is the
file a test names in LEGION_BROWSER_FONTCONFIG_FILE, for a test that draws without the declared
fonts; a launcher refuses a name that is not an absolute path to a readable file that is not
empty, since fontconfig would read the host's configuration instead.
Fetching a repository never runs a host command or reads the host's libraries or fonts.
"""

_BUILD = """\
exports_files(["fonts.conf"], visibility = ["//visibility:public"])

filegroup(
    name = "browsers",
    srcs = ["fonts.conf"] + glob({directories} + [
        "runtime/lib/x86_64-linux-gnu/**",
        "runtime/usr/lib/x86_64-linux-gnu/**",
        "{fonts}/**/*.ttf",
    ] + {data}, exclude = {excluded}) + {included},
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    visibility = ["//visibility:public"],
)
"""

_FONTS_CONF = """\
<?xml version="1.0"?>
<!DOCTYPE fontconfig SYSTEM "urn:fontconfig:fonts.dtd">
<fontconfig>
  <dir prefix="relative">{fonts}</dir>
  <cachedir prefix="xdg">fontconfig</cachedir>
  <alias><family>sans-serif</family><prefer><family>Liberation Sans</family></prefer></alias>
  <alias><family>serif</family><prefer><family>Liberation Serif</family></prefer></alias>
  <alias><family>monospace</family><prefer><family>Liberation Mono</family></prefer></alias>
</fontconfig>
"""

_LAUNCHER = """\
#!/bin/sh
set -eu
dir=$(CDPATH= cd -P -- "${{0%/*}}" && pwd)
root=${{dir%/*/*}}
export LD_LIBRARY_PATH="$dir:$root/runtime/usr/lib/x86_64-linux-gnu:$root/runtime/lib/x86_64-linux-gnu"
named=${{LEGION_BROWSER_FONTCONFIG_FILE:-}}
if [ -n "$named" ] && {{ [ "${{named#/}}" = "$named" ] || [ ! -f "$named" ] || [ ! -r "$named" ] || [ ! -s "$named" ]; }}; then
  echo "{binary}: LEGION_BROWSER_FONTCONFIG_FILE must name a readable file that is not empty, by an absolute path: $named" >&2
  exit 2
fi
export FONTCONFIG_FILE="${{named:-$root/fonts.conf}}"
unset FONTCONFIG_PATH FONTCONFIG_SYSROOT
{env}exec "$dir/{binary}.real" "$@"
"""

_DEBIAN_FONTS = "runtime/usr/share/fonts"
_GSTREAMER_PLUGINS = "runtime/usr/lib/x86_64-linux-gnu/gstreamer-1.0"

def _extract_deb(rctx, package, archive):
    digest = archive["sha256"]
    if len(digest) != 64:
        fail("%s: %s needs a SHA-256 digest" % (rctx.name, package))
    staging = "_deb/" + package
    rctx.download_and_extract(url = archive["urls"], sha256 = digest, output = staging, type = "deb")
    payloads = [entry for entry in rctx.path(staging).readdir() if entry.basename.startswith("data.tar.")]
    if len(payloads) != 1:
        fail("%s: %s has %d data.tar.* members, expected one" % (rctx.name, package, len(payloads)))
    rctx.extract(payloads[0], output = "runtime")
    rctx.delete(staging)

def _keep_library_path(rctx, script):
    lines = rctx.read(script).split("\n")
    assignments = [
        index
        for index, line in enumerate(lines)
        if line.startswith("export LD_LIBRARY_PATH=\"") and line.endswith("\"")
    ]
    if len(assignments) != 1:
        fail("%s: %s has %d LD_LIBRARY_PATH assignments, expected one" % (rctx.name, script, len(assignments)))
    lines[assignments[0]] = lines[assignments[0]][:-1] + ":$LD_LIBRARY_PATH\""
    rctx.file(script, "\n".join(lines))

def _playwright_browsers_impl(rctx):
    programs = {path.split("/", 1)[0]: path.split("/", 1)[1] for path in rctx.attr.programs}
    for directory, archive in rctx.attr.archives.items():
        if len(archive) < 2 or len(archive[0]) != 64:
            fail("%s: %s needs a SHA-256 digest and a URL" % (rctx.name, directory))
        binary = programs.get(directory)
        rctx.download_and_extract(
            url = archive[1:],
            sha256 = archive[0],
            output = directory,
            type = "zip",
            rename_files = {binary: binary + ".real"} if binary else {},
        )
    env = "".join(['export %s="$root/%s"\n' % (name, path) for name, path in sorted(rctx.attr.env.items())])
    for program in rctx.attr.programs:
        if not rctx.path(program + ".real").exists:
            fail("%s: no archive holds %s" % (rctx.name, program))
        rctx.file(program, _LAUNCHER.format(binary = program.split("/")[-1], env = env))
    for script in rctx.attr.library_path_scripts:
        if script not in rctx.attr.programs:
            fail("%s: %s is not one of the programs" % (rctx.name, script))
        _keep_library_path(rctx, script + ".real")
    for package, archive in json.decode(rctx.read(rctx.attr.runtime_lock))["packages"].items():
        _extract_deb(rctx, package, archive)
    fonts = _DEBIAN_FONTS
    if rctx.attr.fonts_beside_program:
        fonts = rctx.attr.programs[0].rsplit("/", 1)[0] + "/runtime-fonts"
        rctx.rename(_DEBIAN_FONTS, fonts)
    rctx.file("fonts.conf", _FONTS_CONF.format(fonts = fonts), executable = False)
    directories = ["%s/**" % directory for directory in sorted(rctx.attr.archives.keys())]
    plugins = rctx.attr.plugin_files
    data = [
        "%s/**" % path
        for path in sorted(rctx.attr.env.values())
        if not (plugins and path == _GSTREAMER_PLUGINS)
    ]
    rctx.file("BUILD.bazel", _BUILD.format(
        directories = json.encode(directories),
        data = json.encode(data),
        fonts = fonts,
        excluded = json.encode([_GSTREAMER_PLUGINS + "/**"] if plugins else []),
        included = json.encode([_GSTREAMER_PLUGINS + "/" + name for name in plugins]),
    ))

_playwright_browsers = repository_rule(
    implementation = _playwright_browsers_impl,
    attrs = {
        "archives": attr.string_list_dict(
            mandatory = True,
            doc = "Each directory Playwright's install gives a browser at its revision (playwright-core's browsers.json), with the sha256 of the zip archive extracted into it, then the addresses that serve it, tried in order.",
        ),
        "env": attr.string_dict(
            doc = "Variables each launcher sets to a directory of the declared runtime, relative to the repository's root, so the browser reads that data rather than the host's. The browsers filegroup holds each directory.",
        ),
        "fonts_beside_program": attr.bool(
            doc = "Keep the declared fonts in the first program's own directory. Firefox's content sandbox refuses a page the fonts of runtime/usr/share/fonts; Firefox then draws boxes for letters and keeps trying the files.",
        ),
        "library_path_scripts": attr.string_list(
            doc = "Programs that are the archive's own shell launchers and assign LD_LIBRARY_PATH; each assignment keeps the declared library path after the archive's directories.",
        ),
        "plugin_files": attr.string_list(
            doc = "Exact GStreamer plugins to include instead of scanning unrelated plugins.",
        ),
        "programs": attr.string_list(
            mandatory = True,
            doc = "The entry points to wrap, at most one per archive directory.",
        ),
        "runtime_lock": attr.label(
            allow_single_file = [".json"],
            mandatory = True,
            doc = "Checksum-pinned Linux x86-64 Debian library and font packages.",
        ),
    },
    doc = "A Playwright browser and its declared Linux library and font inputs.",
)

_FFMPEG = {
    "ffmpeg-1013": [
        "ee986434d158f74fb5d9c5ff1092026ceedb63f324fe90b5be89460926b7b679",
        "https://cdn.playwright.dev/dbazure/download/playwright/builds/ffmpeg/1013/ffmpeg-linux.zip",
        "https://playwright.download.prss.microsoft.com/dbazure/download/playwright/builds/ffmpeg/1013/ffmpeg-linux.zip",
    ],
}

def _with_ffmpeg(archives):
    archives = dict(archives)
    archives.update(_FFMPEG)
    return archives

def _metadata(module_ctx):
    return module_ctx.extension_metadata(
        reproducible = True,
        root_module_direct_deps = "all",
        root_module_direct_dev_deps = [],
    )

def _chromium_impl(module_ctx):
    _playwright_browsers(
        name = "playwright_chromium_linux_amd64",
        archives = _with_ffmpeg({
            "chromium-1248": [
                "43fd31766c7533a02dda2ded5ad50c2f861cd5400be7509c0abad71129f79d79",
                "https://cdn.playwright.dev/builds/cft/156.0.8078.4/linux64/chrome-linux64.zip",
                "https://storage.googleapis.com/chrome-for-testing-public/156.0.8078.4/linux64/chrome-linux64.zip",
            ],
            "chromium_headless_shell-1248": [
                "c3e50596aef52c58f8fda3c6b3411c33d34c88b177b3ed1c2243359fd3b8ba20",
                "https://cdn.playwright.dev/builds/cft/156.0.8078.4/linux64/chrome-headless-shell-linux64.zip",
                "https://storage.googleapis.com/chrome-for-testing-public/156.0.8078.4/linux64/chrome-headless-shell-linux64.zip",
            ],
        }),
        programs = [
            "chromium-1248/chrome-linux64/chrome",
            "chromium_headless_shell-1248/chrome-headless-shell-linux64/chrome-headless-shell",
        ],
        runtime_lock = Label("//bazel:chromium-runtime.lock.json"),
    )
    return _metadata(module_ctx)

chromium = module_extension(
    implementation = _chromium_impl,
    doc = "Registers the pinned Chromium runtime for Linux x86-64.",
)

def _firefox_impl(module_ctx):
    _playwright_browsers(
        name = "playwright_firefox_linux_amd64",
        archives = _with_ffmpeg({
            "firefox-1555": [
                "e9e37ebc321e481cf5162f935caec9f5332b14b30852c6d7f5d14fc60cac655a",
                "https://cdn.playwright.dev/dbazure/download/playwright/builds/firefox/1555/firefox-debian-12.zip",
                "https://playwright.download.prss.microsoft.com/dbazure/download/playwright/builds/firefox/1555/firefox-debian-12.zip",
            ],
        }),
        fonts_beside_program = True,
        programs = ["firefox-1555/firefox/firefox"],
        runtime_lock = Label("//bazel:firefox-runtime.lock.json"),
    )
    return _metadata(module_ctx)

firefox = module_extension(
    implementation = _firefox_impl,
    doc = "Registers the pinned Firefox runtime for Linux x86-64.",
)

def _webkit_impl(module_ctx):
    _playwright_browsers(
        name = "playwright_webkit_linux_amd64",
        archives = _with_ffmpeg({
            "webkit-2370": [
                "4eeb0c622e298eaadabc822a2c87ee36e96fb2c6595c0598e991e7632fb78f0f",
                "https://cdn.playwright.dev/dbazure/download/playwright/builds/webkit/2370/webkit-debian-12.zip",
                "https://playwright.download.prss.microsoft.com/dbazure/download/playwright/builds/webkit/2370/webkit-debian-12.zip",
            ],
        }),
        env = {
            "GST_PLUGIN_PATH_1_0": _GSTREAMER_PLUGINS,
            "GST_PLUGIN_SYSTEM_PATH_1_0": _GSTREAMER_PLUGINS,
            "LIBGL_DRIVERS_PATH": "runtime/usr/lib/x86_64-linux-gnu/dri",
            "__EGL_VENDOR_LIBRARY_DIRS": "runtime/usr/share/glvnd/egl_vendor.d",
        },
        library_path_scripts = ["webkit-2370/minibrowser-wpe/MiniBrowser"],
        plugin_files = [
            "libgstapp.so",
            "libgstaudioconvert.so",
            "libgstaudioparsers.so",
            "libgstaudioresample.so",
            "libgstautodetect.so",
            "libgstcoreelements.so",
            "libgstplayback.so",
            "libgsttypefindfunctions.so",
            "libgstvolume.so",
            "libgstwavparse.so",
        ],
        programs = ["webkit-2370/minibrowser-wpe/MiniBrowser"],
        runtime_lock = Label("//bazel:webkit-runtime.lock.json"),
    )
    return _metadata(module_ctx)

webkit = module_extension(
    implementation = _webkit_impl,
    doc = "Registers the pinned WebKit runtime for Linux x86-64.",
)
