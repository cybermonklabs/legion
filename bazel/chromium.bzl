"""Playwright's pinned Linux x86-64 Chromium, with its libraries and fonts.

The archives keep Playwright's directory layout, including its headless shell and video ffmpeg.
Both Chromium entry points launch with the declared Debian libraries and font configuration;
only the platform's glibc and ELF loader are needed at runtime. Fetching this repository never
runs a host command or reads the host's libraries or fonts.
"""

_BUILD = """\
exports_files(["fonts.conf"], visibility = ["//visibility:public"])

filegroup(
    name = "browsers",
    srcs = ["fonts.conf"] + glob({directories} + [
        "runtime/lib/x86_64-linux-gnu/**",
        "runtime/usr/lib/x86_64-linux-gnu/**",
        "runtime/usr/share/fonts/**/*.ttf",
    ]),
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
  <dir prefix="relative">runtime/usr/share/fonts</dir>
  <cachedir prefix="xdg">fontconfig</cachedir>
  <alias><family>sans-serif</family><prefer><family>Liberation Sans</family></prefer></alias>
  <alias><family>serif</family><prefer><family>Liberation Serif</family></prefer></alias>
  <alias><family>monospace</family><prefer><family>Liberation Mono</family></prefer></alias>
</fontconfig>
"""

# Keep LD_LIBRARY_PATH in the browser process tree. Setting it on the test itself would also
# change what Node, Bun and PostgreSQL load. Leave the binary beside its resources so Chromium
# can use its own executable path to find them and start its child processes.
_LAUNCHER = """\
#!/bin/sh
set -eu
dir=$(CDPATH= cd -- "${{0%/*}}" && pwd)
root=${{dir%/*/*}}
export LD_LIBRARY_PATH="$dir:$root/runtime/usr/lib/x86_64-linux-gnu:$root/runtime/lib/x86_64-linux-gnu"
export FONTCONFIG_FILE="$root/fonts.conf"
unset FONTCONFIG_PATH FONTCONFIG_SYSROOT
exec "$dir/{binary}.real" "$@"
"""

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
    for program in rctx.attr.programs:
        if not rctx.path(program + ".real").exists:
            fail("%s: no archive holds %s" % (rctx.name, program))
        rctx.file(program, _LAUNCHER.format(binary = program.split("/")[-1]))
    for package, archive in json.decode(rctx.read(rctx.attr.runtime_lock))["packages"].items():
        _extract_deb(rctx, package, archive)
    rctx.file("fonts.conf", _FONTS_CONF, executable = False)
    directories = ["%s/**" % directory for directory in sorted(rctx.attr.archives.keys())]
    rctx.file("BUILD.bazel", _BUILD.format(directories = json.encode(directories)))

_playwright_browsers = repository_rule(
    implementation = _playwright_browsers_impl,
    attrs = {
        "archives": attr.string_list_dict(
            mandatory = True,
            doc = "Each directory Playwright's install gives a browser at its revision (playwright-core's browsers.json), with the sha256 of the zip archive extracted into it, then the addresses that serve it, tried in order.",
        ),
        "programs": attr.string_list(
            mandatory = True,
            doc = "The Chromium entry points to wrap, one per archive directory (full browser and headless shell).",
        ),
        "runtime_lock": attr.label(
            allow_single_file = [".json"],
            mandatory = True,
            doc = "Checksum-pinned Linux x86-64 Debian library and font packages.",
        ),
    },
    doc = "Playwright's Chromium and its declared Linux library and font inputs.",
)

# Playwright's browsers.json (1.64.1 in bun.lock) names Chromium revision 1248, Chrome for Testing
# 156.0.8078.4, and ffmpeg revision 1013. Update the archive URLs, digests and directory names
# together when Playwright changes these revisions.
def _chromium_impl(module_ctx):
    _playwright_browsers(
        name = "playwright_chromium_linux_amd64",
        archives = {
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
            "ffmpeg-1013": [
                "ee986434d158f74fb5d9c5ff1092026ceedb63f324fe90b5be89460926b7b679",
                "https://cdn.playwright.dev/dbazure/download/playwright/builds/ffmpeg/1013/ffmpeg-linux.zip",
                "https://playwright.download.prss.microsoft.com/dbazure/download/playwright/builds/ffmpeg/1013/ffmpeg-linux.zip",
            ],
        },
        programs = [
            "chromium-1248/chrome-linux64/chrome",
            "chromium_headless_shell-1248/chrome-headless-shell-linux64/chrome-headless-shell",
        ],
        runtime_lock = Label("//bazel:chromium-runtime.lock.json"),
    )
    return module_ctx.extension_metadata(
        reproducible = True,
        root_module_direct_deps = "all",
        root_module_direct_dev_deps = [],
    )

chromium = module_extension(
    implementation = _chromium_impl,
    doc = "Registers the pinned Chromium runtime for Linux x86-64.",
)
