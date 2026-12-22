"""dispatch_build_pins: the values of packages/envoy/scripts/dispatch-build-pins.txt, for BUILD files.

The pins file is the one place each earlier Dispatch build's commit is written, one NAME=value a
line. Its shell reader (packages/envoy/scripts/dispatch-build-prepare.sh) reads the file itself;
this rule reads it for the BUILD files that fetch those commits (dispatch_release_source in
packages/envoy/scripts/defs.bzl), and writes pins.bzl, whose PINS maps each NAME to its value. A
build takes its own commit as a string, so its action's key holds that commit alone: a change to
another line of the file changes no other build's key. Bazel reads the file again whenever it
changes, and the lock file records nothing of it, so a change to a pin is a change to that file
alone.

PINS also holds NEWEST_RELEASE_COMMIT, which is no line of the file: the release that
dispatch_twobuild_newest_release_test runs beside. Where DISPATCH_NEWEST_RELEASE is resolve, as
.bazelrc's ci config sets it, the rule resolves it from the checkout's history
(bazel/newest_release/dispatch-newest-release.sh): the release TWO_BUILDS_PREVIOUS names where it is
set (a ci.yaml dispatch's two-builds-previous input), else the newest legion-envoy-v* release in the
history of the merge base of HEAD and main, which is the checkout's origin/main (CI's test legs
point it at the run's change base), or origin's main where the checkout holds none; a commit that
main does not hold fails the fetch, and so does a main the reader cannot read, never giving the
pinned release in its place. DISPATCH_NEWEST_RELEASE_COMMIT=<sha> names it ahead of both. With
neither, as in a local run, it is the pinned previous release, and the rule reads no git.

Repository variables, not build settings: a build setting is part of the configuration, so a new
release would move every output of the graph to a new path and miss the cache, while a change of
one of them fetches this small repository again and changes the key of the newest release's build
alone. A resolving fetch also watches the checkout's HEAD, its refs and its shallow list, so the
next command after a commit, a checkout or a fetch resolves again; it writes nothing of the
checkout's, and fetches what the checkout lacks into a scratch repository of its own, which it
deletes.
"""

NEWEST_RELEASE_VARIABLE = "DISPATCH_NEWEST_RELEASE_COMMIT"

RESOLVE_VARIABLE = "DISPATCH_NEWEST_RELEASE"

def parse_pins(text, path):
    """PINS of the pins file's text: each line NAME=value, but blank lines and `#` comments.

    A line of another shape, or a NAME given twice, fails the fetch, naming the line.
    """
    pins = {}
    for number, line in enumerate(text.splitlines()):
        if not line or line.startswith("#"):
            continue
        name, separator, value = line.partition("=")
        if not separator or not name or not value or " " in name:
            fail("%s:%d is %r, not a NAME=value line" % (path, number + 1, line))
        if name in pins:
            fail("%s:%d gives %s a second value" % (path, number + 1, name))
        pins[name] = value
    return pins

def full_sha(name, value):
    """value, refused unless it is 40 lower-case hex.

    dispatch_release_source fetches a commit by its sha, so a tag or an abbreviation would fetch
    nothing it could check.
    """
    if len(value) != 40 or [c for c in value.elems() if c not in "0123456789abcdef"]:
        fail("%s is %r, not the full sha of a commit (40 lower-case hex)" % (name, value))
    return value

def _git(rctx, checkout, *arguments):
    result = rctx.execute(["git", "-C", checkout] + list(arguments))
    if result.return_code != 0:
        fail("dispatch_build_pins: git %s in %s failed: %s" % (" ".join(arguments), checkout, result.stderr.strip()))
    return result.stdout.strip()

def _resolve(rctx):
    """The newest release, resolved from the checkout's history by dispatch-newest-release.sh."""
    checkout = str(rctx.path(rctx.attr._workspace).dirname)
    git_dir = _git(rctx, checkout, "rev-parse", "--absolute-git-dir")
    common = _git(rctx, checkout, "rev-parse", "--path-format=absolute", "--git-common-dir")
    rctx.watch(git_dir + "/HEAD")
    rctx.watch(common + "/packed-refs")
    rctx.watch(common + "/shallow")
    rctx.watch_tree(common + "/refs")
    for script in [rctx.attr._reader, rctx.attr._prepare, rctx.attr._build]:
        rctx.watch(rctx.path(script))
    scratch = rctx.path("resolving")
    result = rctx.execute(
        ["bash", rctx.path(rctx.attr._reader), checkout, str(scratch)],
        environment = {"TWO_BUILDS_PREVIOUS": rctx.getenv("TWO_BUILDS_PREVIOUS", "")},
        timeout = 1200,
    )
    rctx.delete(scratch)
    if result.return_code != 0:
        fail("dispatch_build_pins: %s=resolve could not resolve the newest release: %s" % (RESOLVE_VARIABLE, result.stderr.strip()))
    return full_sha("dispatch-newest-release.sh's answer", result.stdout.strip())

def newest_release(rctx, pins):
    """NEWEST_RELEASE_COMMIT of PINS (the module's docstring says which)."""
    named = rctx.getenv(NEWEST_RELEASE_VARIABLE)
    mode = rctx.getenv(RESOLVE_VARIABLE)
    if mode not in [None, "", "resolve"]:
        fail("%s is %r: resolve, or unset for the pinned previous release" % (RESOLVE_VARIABLE, mode))
    if named:
        return full_sha(NEWEST_RELEASE_VARIABLE, named)
    if mode == "resolve":
        return _resolve(rctx)
    return pins["PREVIOUS_RELEASE_COMMIT"]

def _dispatch_build_pins_impl(rctx):
    path = str(rctx.attr.pins)
    pins = parse_pins(rctx.read(rctx.attr.pins), path)
    if "NEWEST_RELEASE_COMMIT" in pins:
        fail("%s pins NEWEST_RELEASE_COMMIT, which no pin holds: this rule resolves it (bazel/dispatch_pins.bzl)" % path)
    pins["NEWEST_RELEASE_COMMIT"] = newest_release(rctx, pins)
    rctx.file("BUILD.bazel", "")
    rctx.file("pins.bzl", "\"\"\"The values of %s, and NEWEST_RELEASE_COMMIT (bazel/dispatch_pins.bzl).\"\"\"\n\nPINS = %s\n" % (path, json.encode_indent(pins, indent = "    ")))

dispatch_build_pins = repository_rule(
    implementation = _dispatch_build_pins_impl,
    attrs = {
        "pins": attr.label(allow_single_file = True, mandatory = True, doc = "The pins file: //packages/envoy/scripts:dispatch-build-pins.txt."),
        "_build": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_prepare": attr.label(default = "//packages/envoy/scripts:dispatch-build-prepare.sh", allow_single_file = True),
        "_reader": attr.label(default = "//bazel/newest_release:dispatch-newest-release.sh", allow_single_file = True),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "pins.bzl, whose PINS holds each NAME=value line of the pins file and NEWEST_RELEASE_COMMIT.",
)
