load("//bazel/go:defs.bzl", "anchored", "go_test_part")

def dispatch_test_parts(parts):
    for part in parts:
        run = anchored(part["cases"])
        if "subtests" in part:
            run += "/" + anchored(part["subtests"])
        go_test_part(
            args = ["-test.run", run] + part.get("args", []),
            **part["rule"]
        )
