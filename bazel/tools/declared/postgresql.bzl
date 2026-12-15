"""The postgresql tool of with_tools_test (//bazel/tools:defs.bzl): the PostgreSQL of @postgresql,
the directory of its psql first on PATH and in PGBIN."""

TOOL = struct(path = ["@postgresql//:psql"], dirs = {"PGBIN": "@postgresql//:psql"})
