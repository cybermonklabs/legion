"""dispatch_build_pins: the values of packages/envoy/scripts/dispatch-build-pins.txt, for BUILD files.

The pins file is the one place each earlier Dispatch build's commit is written, one NAME=value a
line. Its shell reader (packages/envoy/scripts/dispatch-build-prepare.sh) reads the file itself;
this rule reads it for the BUILD files that fetch those commits (dispatch_release_source in
packages/envoy/scripts/defs.bzl), and writes pins.bzl, whose PINS maps each NAME to its value. A
build takes its own commit as a string, so its action's key holds that commit alone: a change to
another line of the file changes no other build's key. Bazel reads the file again whenever it
changes, and the lock file records nothing of it, so a change to a pin is a change to that file
alone.

The release workflow may set TWO_BUILDS_PREVIOUS to the full commit of the release it replaces.
This changes only PREVIOUS_RELEASE_COMMIT. An empty value uses the checked-in pin. The rule
reads no checkout history; the release source action verifies the commit against main.
"""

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

def _dispatch_build_pins_impl(rctx):
    path = str(rctx.attr.pins)
    pins = parse_pins(rctx.read(rctx.attr.pins), path)
    override = rctx.getenv("TWO_BUILDS_PREVIOUS", "")
    if override:
        if len(override) != 40 or any([char not in "0123456789abcdef" for char in override.elems()]):
            fail("TWO_BUILDS_PREVIOUS is %r; expected the full commit (40 lower-case hex characters)" % override)
        pins["PREVIOUS_RELEASE_COMMIT"] = override
    rctx.file("BUILD.bazel", "")
    rctx.file("pins.bzl", "\"\"\"The values of %s (bazel/dispatch_pins.bzl).\"\"\"\n\nPINS = %s\n" % (path, json.encode_indent(pins, indent = "    ")))

dispatch_build_pins = repository_rule(
    implementation = _dispatch_build_pins_impl,
    attrs = {
        "pins": attr.label(allow_single_file = True, mandatory = True, doc = "The pins file: //packages/envoy/scripts:dispatch-build-pins.txt."),
    },
    doc = "pins.bzl, whose PINS holds the checked-in pins and an optional TWO_BUILDS_PREVIOUS input.",
)
