"""dispatch_build_pins: the values of packages/envoy/scripts/dispatch-build-pins.txt, for BUILD files.

The pins file is the one place each earlier Dispatch build's commit is written, one NAME=value a
line. Its shell reader (packages/envoy/scripts/dispatch-build-prepare.sh) reads the file itself;
this rule reads it for the BUILD files that fetch those commits (dispatch_release_source in
packages/envoy/scripts/defs.bzl), and writes pins.bzl, whose PINS maps each NAME to its value. A
build takes its own commit as a string, so its action's key holds that commit alone: a change to
another line of the file changes no other build's key. Bazel reads the file again whenever it
changes, and the lock file records nothing of it, so a change to a pin is a change to that file
alone.

PINS also holds NEWEST_RELEASE_COMMIT, which is no line of the file: the newest release in main's
history, or the release a release dispatch names, which a CI leg resolves from git history
(.github/scripts/ci-leg.sh prepare) and passes in --repo_env=DISPATCH_NEWEST_RELEASE_COMMIT=<sha>.
A repository variable, not a build setting: a build setting is part of the configuration, so a new
release would move every output of the graph to a new path and miss the cache, while a change of
this variable fetches this small repository again and changes the key of the newest release's
build alone. Where the variable is unset, as in a local run, it is the pinned previous release.
"""

NEWEST_RELEASE_VARIABLE = "DISPATCH_NEWEST_RELEASE_COMMIT"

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

def newest_release(pins, value):
    """NEWEST_RELEASE_COMMIT of PINS: value, NEWEST_RELEASE_VARIABLE's, where it is set, else the pinned previous release.

    A value that is not 40 lower-case hex fails the fetch: dispatch_release_source fetches a commit
    by its sha, so a tag or an abbreviation would fetch nothing it could check.
    """
    if not value:
        return pins["PREVIOUS_RELEASE_COMMIT"]
    if len(value) != 40 or [c for c in value.elems() if c not in "0123456789abcdef"]:
        fail("%s is %r, not the full sha of a commit (40 lower-case hex)" % (NEWEST_RELEASE_VARIABLE, value))
    return value

def _dispatch_build_pins_impl(rctx):
    path = str(rctx.attr.pins)
    pins = parse_pins(rctx.read(rctx.attr.pins), path)
    if "NEWEST_RELEASE_COMMIT" in pins:
        fail("%s pins NEWEST_RELEASE_COMMIT, which no pin holds: a CI leg passes it in %s" % (path, NEWEST_RELEASE_VARIABLE))
    pins["NEWEST_RELEASE_COMMIT"] = newest_release(pins, rctx.getenv(NEWEST_RELEASE_VARIABLE))
    rctx.file("BUILD.bazel", "")
    rctx.file("pins.bzl", "\"\"\"The values of %s, and NEWEST_RELEASE_COMMIT (bazel/dispatch_pins.bzl).\"\"\"\n\nPINS = %s\n" % (path, json.encode_indent(pins, indent = "    ")))

dispatch_build_pins = repository_rule(
    implementation = _dispatch_build_pins_impl,
    attrs = {
        "pins": attr.label(allow_single_file = True, mandatory = True, doc = "The pins file: //packages/envoy/scripts:dispatch-build-pins.txt."),
    },
    doc = "pins.bzl, whose PINS holds each NAME=value line of the pins file and NEWEST_RELEASE_COMMIT.",
)
