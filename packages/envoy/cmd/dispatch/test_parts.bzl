load("//bazel/go:defs.bzl", "anchored", "go_test_part")

def dispatch_test_parts(parts):
    """Declare one go_test_part for each part.

    Args:
      parts: dicts of `cases`, the top-level tests the part runs; `subtests`, when given, the only
        subtests of those tests it runs; `leaves`, when given with `subtests`, the only subtests of
        those subtests it runs; `args`, more test arguments; and `rule`, the go_test_part attributes.
    """
    for part in parts:
        run = anchored(part["cases"])
        if "subtests" in part:
            run += "/" + anchored(part["subtests"])
        if "leaves" in part:
            run += "/" + anchored(part["leaves"])
        go_test_part(
            args = ["-test.run", run] + part.get("args", []),
            **part["rule"]
        )
