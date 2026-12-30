load("//bazel/bun:defs.bzl", "API_GENERATED", "bun_test")
load(":test-inputs-rule.bzl", _test_inputs = "test_inputs_rule")

def envoy_bun_test(name, srcs, candidates, reads, api = False, **kwargs):
    inputs = name + "_inputs"
    _test_inputs(
        name = inputs,
        candidates = candidates + ["package.json"],
        generated = [API_GENERATED] if api else [],
        reads = reads,
        roots = srcs,
        testonly = True,
    )
    bun_test(name = name, srcs = srcs, overlay = ":" + inputs, **kwargs)

def envoy_bun_test_parts(name, bun_args, parts, **kwargs):
    """Divides the rows of one envoy_bun_test among targets, so that each row runs in exactly one.

    A row runs in the first part whose pattern its title starts with, and in the target called
    name when no part takes it, so a new or renamed row always runs.

    Args:
      name: the target of the rows that no part takes. A part's target is <name>_<part>.
      bun_args: envoy_bun_test's, without -t.
      parts: (part, pattern) pairs, in order. A pattern is a regular expression for the start of a
        row's title: its describes' titles, then its own, joined by spaces. Bun looks for a -t
        expression anywhere in that title, so the macro adds the ^. Alternatives that make up a
        whole pattern go in parentheses, or the ^ binds the first one alone. The macro puts the
        pattern in double quotes, because Bazel splits a test's args at their spaces; a $ is
        written $$.
      **kwargs: envoy_bun_test's, the same for every target.
    """
    taken = ""
    for part, pattern in parts:
        envoy_bun_test(
            name = "%s_%s" % (name, part),
            bun_args = bun_args + ["-t", "\"^%s%s\"" % (taken, pattern)],
            **kwargs
        )
        taken += "(?!%s)" % pattern
    envoy_bun_test(name = name, bun_args = bun_args + ["-t", "\"^%s\"" % taken], **kwargs)
