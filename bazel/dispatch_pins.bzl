"""Read Dispatch release pins for the build graph and source repositories."""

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

def _is_release_tag(value):
    prefix = "legion-envoy-v"
    if not value.startswith(prefix):
        return False
    parts = value[len(prefix):].split(".")
    return len(parts) == 3 and all([part and not part.strip("0123456789") for part in parts])

def read_dispatch_pins(ctx, path):
    """Read the checked-in pins, with the previous release's commit and tag from TWO_BUILDS_PREVIOUS and TWO_BUILDS_PREVIOUS_TAG."""
    pins = parse_pins(ctx.read(path), str(path))
    if "PREVIOUS_RELEASE_TAG" in pins and not _is_release_tag(pins["PREVIOUS_RELEASE_TAG"]):
        fail("%s: PREVIOUS_RELEASE_TAG=%r is not legion-envoy-v<major>.<minor>.<patch>" % (path, pins["PREVIOUS_RELEASE_TAG"]))
    previous = ctx.getenv("TWO_BUILDS_PREVIOUS", "")
    previous_tag = ctx.getenv("TWO_BUILDS_PREVIOUS_TAG", "")
    if previous_tag and not previous:
        fail("TWO_BUILDS_PREVIOUS_TAG requires TWO_BUILDS_PREVIOUS so the commit and tag move together")
    if previous:
        if len(previous) != 40 or any([char not in "0123456789abcdef" for char in previous.elems()]):
            fail("TWO_BUILDS_PREVIOUS must be a full commit (40 lower-case hex characters)")
        if previous_tag:
            if not _is_release_tag(previous_tag):
                fail("TWO_BUILDS_PREVIOUS_TAG=%r is not legion-envoy-v<major>.<minor>.<patch>" % previous_tag)
            pins["PREVIOUS_RELEASE_TAG"] = previous_tag
        elif previous != pins.get("PREVIOUS_RELEASE_COMMIT", ""):
            # A caller may name the commit alone. Only a contraction reads the tag, and it refuses this value.
            pins["PREVIOUS_RELEASE_TAG"] = "TWO_BUILDS_PREVIOUS without TWO_BUILDS_PREVIOUS_TAG"
        pins["PREVIOUS_RELEASE_COMMIT"] = previous
    return pins

def _dispatch_build_pins_impl(rctx):
    path = rctx.attr.pins
    pins = read_dispatch_pins(rctx, path)
    rctx.file("BUILD.bazel", "")
    rctx.file("pins.bzl", "\"\"\"The values of %s (bazel/dispatch_pins.bzl).\"\"\"\n\nPINS = %s\n" % (path, json.encode_indent(pins, indent = "    ")))

dispatch_build_pins = repository_rule(
    implementation = _dispatch_build_pins_impl,
    attrs = {
        "pins": attr.label(allow_single_file = True, mandatory = True, doc = "The pins file: //packages/envoy/scripts:dispatch-build-pins.txt."),
    },
    doc = "pins.bzl, with checked-in pins and a previous release override from TWO_BUILDS_PREVIOUS.",
)
