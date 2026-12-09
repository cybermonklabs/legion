"""The repository rule of the outage drill's markers.

cache_fetch_drill: one marker for each target of bazel/fetch/targets.json, the targets that fetch
  at their own run time, but the eight that R13 excepts (exception: true). A marker is a file of
  this repository named by marker_name of the target's label, and it holds `0`. The target holds
  its marker: a test in its data and a release build's action as an input, which its macro adds
  (bazel/fetch/defs.bzl). So a change of a marker's content changes the key of its target's
  fetch-dependent spawn, and that spawn executes again; no route that delivers a fetched input
  changes.

  LEGION_FETCH_FORCE_ID, which the scratch branch of c-fetch-outage passes with
  --repo_env=LEGION_FETCH_FORCE_ID=<run id>, writes that id into every marker: the drill's forced
  run. LEGION_FETCH_FORCE_OMIT=<label> leaves that one target's marker at `0` in a forced run: the
  fourth run's negative control, which must fail the exact-eight comparison of tools/bazelci/fetch.
  The rule declares both in environ, so Bazel fetches the repository again when either changes
  (https://bazel.build/external/repo).

  inventory.bzl holds FETCH_MARKERS, each such target's label and its marker's name, which the
  macros read. The repository fetches nothing from the network, and it is outside the source tree,
  so no glob of a package, all_files or //:tree holds a marker.
"""

_FORCE_ID = "LEGION_FETCH_FORCE_ID"
_FORCE_OMIT = "LEGION_FETCH_FORCE_OMIT"

# The bytes a marker name keeps; marker_name writes each other byte as %XX.
_KEPT = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-"

# Printable ASCII from the space (32): Starlark has no ord().
_ASCII = " !\"#$%&'()*+,-./0123456789:;<=>?@ABCDEFGHIJKLMNOPQRSTUVWXYZ[\\]^_`abcdefghijklmnopqrstuvwxyz{|}~"

_HEX = "0123456789ABCDEF"

def marker_name(label):
    """The file name of label's marker.

    Each byte of label but an ASCII letter, a digit, `_`, `.` and `-` is written as `%` and two
    upper-case hex digits, so the name holds no `/` and the label can be read back from it: the
    encoding of tools/bazelci/fetch's MarkerName.

    Args:
      label: a label of this repository, //<package>:<name>.

    Returns:
      The name.
    """
    name = []
    for c in label.elems():
        if c in _KEPT:
            name.append(c)
            continue
        code = _ASCII.find(c)
        if code < 0:
            fail("cache_fetch_drill: %r holds %r, which is no printable ASCII" % (label, c))
        code += 32
        name.append("%" + _HEX[code // 16] + _HEX[code % 16])
    return "".join(name)

def _cache_fetch_drill_impl(rctx):
    inventory = json.decode(rctx.read(rctx.attr.targets))
    markers = {}
    for target in inventory["targets"]:
        if not target.get("exception", False):
            markers[target["label"]] = marker_name(target["label"])

    force_id = rctx.os.environ.get(_FORCE_ID, "")
    omit = rctx.os.environ.get(_FORCE_OMIT, "")
    if force_id and (force_id == "0" or [c for c in force_id.elems() if c not in _KEPT]):
        fail("cache_fetch_drill: %s=%r is no run id: a forced run writes one word of letters, digits, _, . and -, other than 0, into each marker" % (_FORCE_ID, force_id))
    if omit and not force_id:
        fail("cache_fetch_drill: %s=%s leaves one marker at 0 in a forced run, and %s is unset, so no run is forced" % (_FORCE_OMIT, omit, _FORCE_ID))
    if omit and omit not in markers:
        fail("cache_fetch_drill: %s=%s names no target of %s that holds a marker" % (_FORCE_OMIT, omit, rctx.attr.targets))

    for label, name in markers.items():
        rctx.file(name, (force_id if force_id and label != omit else "0") + "\n", executable = False)
    rctx.file("inventory.bzl", "FETCH_MARKERS = %r\n" % markers, executable = False)
    rctx.file("BUILD.bazel", _BUILD.format(names = repr(sorted(markers.values()))), executable = False)

# Each marker for its holder, and all of them as one target, which `bazel build
# @cache_fetch_drill//:all` builds.
_BUILD = """exports_files({names}, visibility = ["//visibility:public"])

filegroup(
    name = "markers",
    srcs = {names},
    visibility = ["//visibility:public"],
)
"""

cache_fetch_drill = repository_rule(
    implementation = _cache_fetch_drill_impl,
    attrs = {
        "targets": attr.label(
            allow_single_file = True,
            mandatory = True,
            doc = "The runtime-fetcher inventory: //bazel/fetch:targets.json.",
        ),
    },
    environ = [_FORCE_ID, _FORCE_OMIT],
    doc = "A marker holding 0, or the forced run's id, for each runtime fetcher outside R13's exceptions.",
)
