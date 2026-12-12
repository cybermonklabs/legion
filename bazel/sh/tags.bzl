"""test_tags: the tags every test macro gives its target.

A file of its own, which loads nothing: defs.bzl here loads //bazel/tools:defs.bzl, so that file
loads test_tags from here, with no cycle.
"""

def test_tags(tags, cacheable = False):
    """Keep undeclared reads external unless this target explicitly proves cacheability.

    cacheable is an eligibility opt-out, not an assertion that keyed job services
    belong to the target. It never removes an explicitly supplied external tag.
    No current target opts out.
    """
    tags = list(tags or [])
    if not cacheable and ("no-sandbox" in tags or "requires-network" in tags) and "external" not in tags:
        return tags + ["external"]
    return tags
