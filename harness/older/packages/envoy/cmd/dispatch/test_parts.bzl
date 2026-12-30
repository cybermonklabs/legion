load("//bazel/go:defs.bzl", "anchored", "go_test_part")

def dispatch_test_parts(parts):
    for part in parts:
        go_test_part(
            args = ["-test.run", anchored(part["cases"])] + part.get("args", []),
            **part["rule"]
        )
