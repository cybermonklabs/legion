"""The repository rule of the browser suite's Chromium: playwright_chromium.

playwright_chromium: the Chromium build, and its headless shell, that the pinned @playwright/test
  names (its playwright-core's browsers.json: chromium and chromium-headless-shell, one revision),
  for the host's machine, each a zip fetched by its address in browsers.lock.json and held to its
  sha256, which Bazel's repository cache, and the bucket's remote downloader where a run names one,
  serve before Playwright's CDN. The rule refuses a lock written for another @playwright/test than
  the one bun.lock resolves, so a raise of Playwright that leaves the lock behind fails the fetch.

  The repository is the directory Playwright reads as PLAYWRIGHT_BROWSERS_PATH: browsers/, with
  <name>-<revision>/ for each browser as `playwright install` lays it out (a `-` of the name written
  `_`) and its INSTALLATION_COMPLETE marker, and the filegroup `browsers`, the file
  browsers/.root with every file of both builds in its runfiles. A target holds it and finds it
  through the variable its macro sets (bazel/tools/defs.bzl). Firefox and WebKit are no archive
  this rule could take whole with their system libraries: their targets run the pinned Playwright
  image of .github/ci-images.yaml, by digest, from the repository's ghcr.io copy.
"""

load("//bazel/tools:repositories.bzl", "host_machine")

def _playwright_chromium_impl(rctx):
    machine = host_machine(rctx, "playwright_chromium")
    lock = json.decode(rctx.read(rctx.attr.lock))
    version = lock["playwright"]
    pinned = '"@playwright/test": ["@playwright/test@%s"' % version
    if pinned not in rctx.read(rctx.attr.bun_lock):
        fail("playwright_chromium: %s is written for @playwright/test %s, and bun.lock resolves another; write its builds again from that release's browsers.json" % (rctx.attr.lock.name, version))
    for name, browser in lock["browsers"].items():
        build = browser.get(machine)
        if not build:
            fail("playwright_chromium: %s names no %s build for %s" % (rctx.attr.lock.name, name, machine))
        directory = "browsers/%s-%s" % (name.replace("-", "_"), browser["revision"])
        rctx.download_and_extract(url = build["urls"], output = directory, sha256 = build["sha256"], type = "zip")
        if not rctx.path(directory + "/" + build["executable"]).exists:
            fail("playwright_chromium: the %s build of %s holds no %s" % (name, machine, build["executable"]))
        rctx.file(directory + "/INSTALLATION_COMPLETE", "")
    rctx.file("browsers/.root", "@playwright/test %s\n" % version)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])

# Every file of both builds, which `browsers` holds in its runfiles.
filegroup(
    name = "files",
    srcs = glob(["browsers/**"], exclude_directories = 1),
)

# The directory Playwright reads as PLAYWRIGHT_BROWSERS_PATH: browsers/.root, whose dirname the
# variable of bazel/tools/defs.bzl names.
filegroup(
    name = "browsers",
    srcs = ["browsers/.root"],
    data = [":files"],
)
""")

playwright_chromium = repository_rule(
    implementation = _playwright_chromium_impl,
    attrs = {
        "bun_lock": attr.label(default = "//:bun.lock", allow_single_file = True, doc = "The lockfile that resolves @playwright/test."),
        "lock": attr.label(default = "//bazel/playwright:browsers.lock.json", allow_single_file = True, doc = "The builds: each browser's revision and, per machine, its addresses, sha256 and executable."),
    },
    doc = "The Chromium of the pinned @playwright/test, laid out as PLAYWRIGHT_BROWSERS_PATH reads it.",
)
