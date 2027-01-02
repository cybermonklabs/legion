"""A check, when its package loads, that a target keeps a tag after its macro and test_tags set its tags."""

def require_tag(target, tag):
    """Stops the package from loading when the existing rule target does not hold tag among the tags Bazel holds.

    test_tags drops a caller's no-remote-exec, and a macro can drop others, so this reads the rule's tags, not the
    ones the BUILD file lists. It needs no label of its own: every query, build or test of the package runs it.
    """
    rule = native.existing_rule(target)
    if not rule:
        fail("require_tag: declare %s in this package first" % target)
    if tag not in rule["tags"]:
        fail("//%s:%s has the tags %s, which lack %s" % (native.package_name(), target, rule["tags"], tag))
