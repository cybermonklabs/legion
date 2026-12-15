"""The go tool of with_tools_test (//bazel/tools:defs.bzl): the go command and complete SDK.

It also holds //:go_work, the workspace and module files its go reads.
"""

TOOL = struct(path = ["//bazel/tools:go"], data = ["//:go_work"])
