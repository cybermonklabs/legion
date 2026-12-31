load("//bazel/go:defs.bzl", "anchored", "go_test_part")

def dispatch_test_parts(parts):
    """Declare one go_test_part for each part.

    Args:
      parts: dicts of `cases`, the top-level tests the part runs; `subtests`, when given, the only
        first-level subtests of them it runs, as `-test.run ^(Case)$/^(sub|sub)$`; `args`, more
        arguments; and `rule`, the go_test_part attributes.
    """
    for part in parts:
        run = anchored(part["cases"])
        if "subtests" in part:
            run += "/" + anchored(part["subtests"])
        go_test_part(
            args = ["-test.run", run] + part.get("args", []),
            **part["rule"]
        )
