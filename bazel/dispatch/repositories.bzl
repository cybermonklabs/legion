"""The repository rule of the Dispatch releases the two-build tests run beside this tree.

dispatch_release_source: GitHub's archive of the commit one pin file names, as the one file
  source.tar.gz, held to the sha256 the same file names. A pin file is two lines: the commit, 40
  lower-case hex, then the sha256 of https://github.com/cybermonklabs/legion/archive/<commit>.tar.gz,
  64 lower-case hex (packages/envoy/scripts/dispatch-previous-build-commit.txt and
  dispatch-first-rollout-commit.txt). A download with a sha256 reads Bazel's repository cache
  before any URL, so the cache holds the source and the pin decides it: a new commit or a new
  digest is a new fetch, and nothing else is.

The archive stays one file, and the build that reads it (dispatch_build, defs.bzl) extracts it:
the source of a commit holds BUILD.bazel files at many levels, each of which would be a package of
this repository once extracted, where a glob of its root stops.

Where the archive GitHub serves has another sha256 than the pin's, the fetch still succeeds, and
the repository's one target fails the analysis of every build that holds it, naming both digests
(source_digest_mismatch_test in BUILD.bazel holds the message). The pin is what is wrong, so the
answer lasts until the pin file changes. A download that brings no bytes at all fails the fetch
itself, and the next build tries again.
"""

_URL = "https://github.com/cybermonklabs/legion/archive/{commit}.tar.gz"

_SOURCE_BUILD = """exports_files(["source.tar.gz"], visibility = ["//visibility:public"])
"""

_ERROR_RULE = """
def _source_error_impl(ctx):
    fail(MESSAGE)

source_error = rule(implementation = _source_error_impl)
"""

_ERROR_BUILD = """load(":error.bzl", "source_error")

source_error(
    name = "source.tar.gz",
    visibility = ["//visibility:public"],
)
"""

def _is_hex(text, length):
    return len(text) == length and all([c in "0123456789abcdef" for c in text.elems()])

def parse_pin(text, name):
    """The commit and sha256 of a pin file's text, and None; or None and what is wrong with it.

    Args:
      text: the file's text.
      name: the file, as a message names it.

    Returns:
      (struct(commit, sha256), None), or (None, a sentence naming the fault).
    """
    lines = text.split("\n")
    if lines[-1] == "":
        lines = lines[:-1]
    if len(lines) != 2:
        return None, "%s holds %d lines; a pin file holds two, the commit and then the sha256 of GitHub's archive of it" % (name, len(lines))
    commit, digest = lines
    if not _is_hex(commit, 40):
        return None, "the first line of %s is %r, not a commit of 40 lower-case hex" % (name, commit)
    if not _is_hex(digest, 64):
        return None, "the second line of %s is %r, not a sha256 of 64 lower-case hex" % (name, digest)
    return struct(commit = commit, sha256 = digest), None

def _dispatch_release_source_impl(rctx):
    pin = rctx.attr.pin
    name = pin.package + "/" + pin.name
    parsed, fault = parse_pin(rctx.read(pin), name)
    if fault:
        fail("dispatch_release_source: " + fault)
    if rctx.attr.archive:
        url = "file://%s" % rctx.path(rctx.attr.archive)
    else:
        url = _URL.format(commit = parsed.commit)
    pinned = rctx.download(url = url, output = "source.tar.gz", sha256 = parsed.sha256, allow_fail = True)
    if pinned.success:
        rctx.file("BUILD.bazel", _SOURCE_BUILD)
        return

    # The same URL without the digest: bytes that come are an archive of another digest, the
    # pin's fault, which every build of the source then fails on; none is the network's, and the
    # fetch fails.
    served = rctx.download(url = url, output = "served.tar.gz", allow_fail = True)
    if not served.success:
        fail("dispatch_release_source: %s, the archive %s pins, could not be downloaded" % (url, name))
    rctx.delete("served.tar.gz")
    rctx.delete("source.tar.gz")
    message = (
        "dispatch_release_source: %s pins the archive of %s to the sha256 %s, and %s served one " +
        "whose sha256 is %s. GitHub makes the archive of a commit on demand, so a change in how " +
        "it makes one changes the digest: once the archive is checked to be that commit's tree, " +
        "write %s on the second line of %s."
    ) % (name, parsed.commit, parsed.sha256, url, served.sha256, served.sha256, name)
    rctx.file("error.bzl", "MESSAGE = %r\n%s" % (message, _ERROR_RULE))
    rctx.file("BUILD.bazel", _ERROR_BUILD)

dispatch_release_source = repository_rule(
    implementation = _dispatch_release_source_impl,
    attrs = {
        "archive": attr.label(
            allow_single_file = True,
            doc = "A file of this repository served in place of GitHub's archive: the rule's own test (BUILD.bazel) alone sets it.",
        ),
        "pin": attr.label(
            allow_single_file = True,
            mandatory = True,
            doc = "The pin file: the commit and the sha256 of GitHub's archive of it, on two lines.",
        ),
    },
    doc = "GitHub's archive of the commit a pin file names, held to the pin's sha256, as source.tar.gz.",
)
