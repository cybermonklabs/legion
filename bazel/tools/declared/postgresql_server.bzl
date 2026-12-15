"""The postgresql_server tool of with_tools_test (//bazel/tools:defs.bzl): the PostgreSQL 18 tree
of //bazel/postgres (checksum-pinned, with pgvector and pg_textsearch merged in).

Its bin/ is first on PATH (postgres, initdb, pg_ctl, psql, pg_isready, pg_config) and in PGBIN, the
server directory packages/daemon/docker/legion-testpg takes. Each of it and "postgresql" sets PGBIN,
so tool_attributes refuses a target that names both.
"""

TOOL = struct(
    path = ["//bazel/postgres:bin_postgres"],
    dirs = {"PGBIN": "//bazel/postgres:bin_postgres"},
    data = ["//bazel/postgres:postgres"],
)
