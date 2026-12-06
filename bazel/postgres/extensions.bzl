"""The PostgreSQL 18 that //bazel/postgres's servers run: one repository for each CPU type of CI's
runners, `postgresql_x86_64` and `postgresql_aarch64`.

Each is theseus-rs's build of PostgreSQL 18.7 with conda-forge's pgvector 0.8.6 merged into it, one
tree of `bin/`, `lib/` and `share/`, each archive checked by its sha256:

- theseus-rs/postgresql-binaries bundles every library its binaries load but glibc's (2.36 or
  later; Ubuntu 24.04 has 2.39), with the RUNPATH `$ORIGIN:$ORIGIN/../lib`, and PostgreSQL's own
  time-zone data, so the tree runs wherever it is unpacked. Its contrib extensions hold
  `btree_gin`, `pgcrypto`, `pg_stat_statements` and `auto_explain`. conda-forge's own `postgresql`
  binaries name a build's placeholder path for their time-zone data, which only conda's installer
  rewrites, so unpacked they know no named zone; the pgvector image's binaries need ICU 76 or 72,
  which Ubuntu 24.04 does not carry.
- No pgvector is in that archive. conda-forge's `vector.so` loads nothing but libc, and an
  extension built for one minor version of a major loads on another (it was built for 18.6).
  A `.conda` file is a zip holding the package's files as `pkg-<name>-<version>-<build>.tar.zst`:
  `lib/vector.so`, `share/extension/vector*` and the headers under `include/`.

The extension declares both repositories on every host, so its entry in MODULE.bazel.lock is
`general`, as `--lockfile_mode=error` in .bazelrc needs, and //bazel/postgres:postgres picks the
host's by `@platforms//cpu`.
"""

_POSTGRESQL = "https://github.com/theseus-rs/postgresql-binaries/releases/download/18.7.0/postgresql-18.7.0-{cpu}-unknown-linux-gnu.tar.gz"
_PGVECTOR = "https://conda.anaconda.org/conda-forge/{subdir}/{package}.conda"

_ARCHIVES = {
    "aarch64": struct(
        postgresql_sha256 = "6fcf45163aa044fe58597885b0e27c4b1614c53ad088d4d0ebbbfdf5df510eaf",
        pgvector_subdir = "linux-aarch64",
        pgvector_package = "pgvector-0.8.6-h5a35c78_0",
        pgvector_sha256 = "507d3ebfe2e04e20adb64d4d17281803d6fa6e5c3198893c6faed5cd434900dc",
    ),
    "x86_64": struct(
        postgresql_sha256 = "53ca01952cb581145e4fb16b6b3b675da345a82879f350707b9f65863a0642f4",
        pgvector_subdir = "linux-64",
        pgvector_package = "pgvector-0.8.6-h1b92c21_0",
        pgvector_sha256 = "c822d543da828d00f48fd67973a8661edcc67342ea7bda8aa51d7d05ee6f4395",
    ),
}

_BUILD = """\
# The tree a server runs from (//bazel/postgres): PostgreSQL finds its share/ and lib/ beside the
# bin/ its programs run from. The manual is left out.
filegroup(
    name = "tree",
    srcs = glob(
        ["bin/**", "lib/**", "share/**"],
        exclude = ["share/doc/**"],
    ),
    visibility = ["//visibility:public"],
)

exports_files(
    ["bin/pg_isready", "bin/postgres"],
    visibility = ["//visibility:public"],
)
"""

def _postgresql_impl(rctx):
    rctx.download_and_extract(
        url = rctx.attr.postgresql_url,
        sha256 = rctx.attr.postgresql_sha256,
        stripPrefix = rctx.attr.postgresql_strip_prefix,
    )
    rctx.download_and_extract(
        url = rctx.attr.pgvector_url,
        sha256 = rctx.attr.pgvector_sha256,
        type = "zip",
        output = "pgvector",
    )

    # Into the root, so its lib/ and share/extension/ merge into the archive's.
    rctx.extract("pgvector/pkg-%s.tar.zst" % rctx.attr.pgvector_package)
    rctx.delete("pgvector")
    for path in ["bin/postgres", "lib/btree_gin.so", "lib/vector.so", "share/extension/vector.control"]:
        if not rctx.path(path).exists:
            fail("%s: the merged tree holds no %s" % (rctx.name, path))
    rctx.file("BUILD.bazel", _BUILD)

_postgresql = repository_rule(
    implementation = _postgresql_impl,
    attrs = {
        "pgvector_package": attr.string(mandatory = True),
        "pgvector_sha256": attr.string(mandatory = True),
        "pgvector_url": attr.string(mandatory = True),
        "postgresql_sha256": attr.string(mandatory = True),
        "postgresql_strip_prefix": attr.string(mandatory = True),
        "postgresql_url": attr.string(mandatory = True),
    },
)

def _postgres_impl(module_ctx):
    for cpu, archive in _ARCHIVES.items():
        _postgresql(
            name = "postgresql_" + cpu,
            postgresql_url = _POSTGRESQL.format(cpu = cpu),
            postgresql_sha256 = archive.postgresql_sha256,
            postgresql_strip_prefix = "postgresql-18.7.0-%s-unknown-linux-gnu" % cpu,
            pgvector_url = _PGVECTOR.format(subdir = archive.pgvector_subdir, package = archive.pgvector_package),
            pgvector_sha256 = archive.pgvector_sha256,
            pgvector_package = archive.pgvector_package,
        )
    return module_ctx.extension_metadata(
        root_module_direct_deps = "all",
        root_module_direct_dev_deps = [],
    )

postgres = module_extension(
    implementation = _postgres_impl,
    doc = "The PostgreSQL 18 trees of //bazel/postgres, one for each CPU type.",
)
