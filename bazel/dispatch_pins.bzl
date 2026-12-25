"""Read Dispatch release pins for the build graph and source repositories."""

DISPATCH_RELEASE_RECIPE_FILES = {
    "downloader": Label("//bazel/go:module-proxy.sh"),
    "finalizer": Label("//bazel/bun:finalize-cyclic-bins.mjs"),
    "install_tar": Label("//packages/envoy/scripts:release-install-tar.sh"),
    "pinned": Label("//bazel/tools:go-module-pinned.sh"),
}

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

def read_dispatch_pins(ctx, path):
    """Read the checked-in pins, overriding only the previous release when requested."""
    pins = parse_pins(ctx.read(path), str(path))
    previous = ctx.getenv("TWO_BUILDS_PREVIOUS", "")
    if previous:
        if len(previous) != 40 or any([char not in "0123456789abcdef" for char in previous.elems()]):
            fail("TWO_BUILDS_PREVIOUS must be a full commit (40 lower-case hex characters)")
        pins["PREVIOUS_RELEASE_COMMIT"] = previous
    return pins

def _dispatch_build_pins_impl(rctx):
    # This is a file read, not a target exported to other repositories.
    # Bazel-diff propagates label attributes through repository mappings.
    path = Label("//packages/envoy/scripts:dispatch-build-pins.txt")
    pins = read_dispatch_pins(rctx, path)
    rctx.file("BUILD.bazel", "")
    rctx.file("pins.bzl", "\"\"\"The values of %s (bazel/dispatch_pins.bzl).\"\"\"\n\nPINS = %s\n" % (path, json.encode_indent(pins, indent = "    ")))

dispatch_build_pins = repository_rule(
    implementation = _dispatch_build_pins_impl,
    doc = "pins.bzl, with checked-in pins and a previous release override from TWO_BUILDS_PREVIOUS.",
)
