"""The outage drill's marker of a target that fetches at its own run time.

fetch_marker: the marker in @cache_fetch_drill (repositories.bzl) of one target of this package,
  as a list to add to the target's data or to its action's inputs: one label for a target of
  bazel/fetch/targets.json outside R13's eight exceptions, and none for any other target. The
  macros of bazel/go, bazel/sh and bazel/bun and the rule of bazel/dispatch call it with the
  target's name, so a target listed in targets.json holds its marker with no line of its BUILD
  file. A target is forced by its own marker alone (tools/bazelci/fetch), and a go_test_part that
  takes its go_test's data holds that go_test's marker beside its own.
"""

load("@cache_fetch_drill//:inventory.bzl", "FETCH_MARKERS")

def fetch_marker(name):
    """The marker of //<this package>:<name>, in a list.

    Args:
      name: the target's name.

    Returns:
      [the marker's label] for a runtime fetcher of bazel/fetch/targets.json outside the eight
      exceptions, else [].
    """
    marker = FETCH_MARKERS.get("//%s:%s" % (native.package_name(), name))
    return ["@cache_fetch_drill//:" + marker] if marker else []
