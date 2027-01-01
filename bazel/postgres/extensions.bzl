"""The PostgreSQL servers and the pool that //bazel/postgres's targets run, one repository of each
for each CPU type of CI's runners, every archive checked by its sha256:

- `postgresql_x86_64` and `postgresql_aarch64`: PostgreSQL 18.7 with pgvector 0.8.7 and
  pg_textsearch 1.5.1, the tree
  //bazel/postgres's servers run and a test that starts its own PostgreSQL 18 takes.
- `postgresql17_x86_64` and `postgresql17_aarch64`: PostgreSQL 17.12 with pgvector 0.8.7 and no
  pg_textsearch, as Aurora PostgreSQL 17 offers them. A database's own login may not create either.
- `postgresql17_textsearch_x86_64` and `postgresql17_textsearch_aarch64`: the same server with
  pg_textsearch 1.5.1 too, and both control files trusted, for the AWS Dispatch test.
- `postgresql16_x86_64` and `postgresql16_aarch64`: PostgreSQL 16.16 with pgvector 0.8.7, whose
  control file is trusted for the same test.
- `pgbouncer_x86_64` and `pgbouncer_aarch64`: PgBouncer 1.25.2 for a test that starts a pool in
  front of a server.

Each PostgreSQL is theseus-rs's build: one tree of `bin/`, `lib/` and `share/`, with PGDG's
pgvector merged into every tree and pg_textsearch into the ones that name it. A trusted control file
lets a login that is no superuser create the extension, as Aurora lets its master.

- theseus-rs/postgresql-binaries bundles every library its binaries load but glibc's (2.36 or
  later; Ubuntu 24.04 has 2.39), with the RUNPATH `$ORIGIN:$ORIGIN/../lib`, and PostgreSQL's own
  time-zone data, so the tree runs wherever it is unpacked. Its contrib extensions hold
  `btree_gin`, `pgcrypto`, `pg_stat_statements` and `auto_explain`. conda-forge's own `postgresql`
  binaries name a build's placeholder path for their time-zone data, which only conda's installer
  rewrites, so unpacked they know no named zone; the pgvector image's binaries need ICU 76 or 72,
  which Ubuntu 24.04 does not carry.
- The PostgreSQL 18 service also carries compiled `en_US.utf8` and `C.utf8` locale data from
  Ubuntu's pinned glibc packages. Its server uses these inputs rather than the host locale archive.
- No pgvector is in that archive. PGDG's archive holds 0.8.7 for each major as a `.deb` for
  Ubuntu 24.04, `0.8.7-2.pgdg24.04+1`. An older version would leave the Dispatch migration to
  0.8.7 untested on this server. Its `data.tar.*`
  holds `usr/lib/postgresql/<major>/lib/vector.so` (which loads nothing but libc), the control file, the
  full script of 0.8.7 and every update script up to it under
  `usr/share/postgresql/<major>/extension/`, and the package's copyright file, which the tree keeps as it
  keeps pg_textsearch's. Each sha256 is the one noble-pgdg's `Packages` index gives the file. The
  library is built for its major, and an extension built for one minor version of a major loads
  on another.
- PGDG's archive holds pg_textsearch 1.5.1 for PostgreSQL 17 and 18 as a `.deb` for Ubuntu 24.04.
  Its `data.tar.*` holds
  `usr/lib/postgresql/<major>/lib/pg_textsearch.so` (which loads nothing but libc), the control file and
  the versioned SQL files under `usr/share/postgresql/<major>/extension/`, and the package's copyright
  file, which the tree keeps because the PostgreSQL License asks that its notice go with every copy.
  The archive has no `Packages` index for this version, so each sha256 is that of the bytes the host
  served. The library is built for its major, and an extension built for one minor version of a
  major loads on another.

PgBouncer publishes its source alone, and 1.25.2 is in no binary archive but the Debian packages of
apt.postgresql.org's archive (the current pool holds 1.26 and later, which reset
default_transaction_read_only for each client and so would hide what the ompsessions tests are for).
Its tree is `bin/pgbouncer` from PGDG's noble package and, in `lib/`, the two libraries it loads that
Ubuntu 24.04 may lack, libevent and c-ares, from Ubuntu noble's own packages; a test runs it with
`LD_LIBRARY_PATH` naming that `lib/`, and the rest (libc, OpenSSL, libldap, libpam, libsystemd) is the
host's, as glibc is the PostgreSQL trees'. Each sha256 is the one the archive's `Packages` index
gives the file. A `.deb` is an `ar` archive of `debian-binary`, `control.tar.*` and `data.tar.*`,
which Bazel's own extraction reads (type `deb`), so the files come out of `data.tar.*` with no
program of the host.

The extension declares every repository on every host, so its entry in MODULE.bazel.lock is
`general`, as `--lockfile_mode=error` in .bazelrc needs, and each alias of //bazel/postgres picks
the host's by `@platforms//cpu`.
"""

_POSTGRESQL = "https://github.com/theseus-rs/postgresql-binaries/releases/download/{version}/postgresql-{version}-{cpu}-unknown-linux-gnu.tar.gz"
_PGVECTOR = "https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pgvector/postgresql-{major}-pgvector_0.8.7-2.pgdg24.04%2B1_{arch}.deb"
_PGDG = "https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pgbouncer/pgbouncer_1.25.2-1.pgdg24.04%2B1_{arch}.deb"
_PGTEXTSEARCH = "https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pg-textsearch/postgresql-{major}-pg-textsearch_1.5.1-3.pgdg24.04%2B2_{arch}.deb"

_ARCHIVES = {
    "aarch64": struct(
        postgresql_sha256 = "6fcf45163aa044fe58597885b0e27c4b1614c53ad088d4d0ebbbfdf5df510eaf",
        pgvector_sha256 = "4b5e5e332135fa2296e93fbbb4f11eb5f4c1d0acda6fd71c9c2b3918d02744ed",
        pg_textsearch_sha256 = "fa496ced2eba67df681580621035fd42ccc4a97dec7706cf385e98d080e6f014",
        libc_bin_sha256 = "2ecb09dc18787ccef3abb87964e4b80d7bd96f2ef376a1e4b7f39765b94534d8",
        locales_sha256 = "48bd01832575ba3511ba8c48702eeb35f1f06a08149d6422c3d7cbc5398616c3",
        postgresql16_sha256 = "05f13472e1da9df11e801fc7b1ad92408ba02fb6af7f7cbaffd346934a5e5b0a",
        pgvector16_sha256 = "a5197b43696c8e4473c669761b5aea8227011d3b5d555e906192d54f088a46bb",
        postgresql17_sha256 = "9b3ca376cbdecb297711f9b09bfe834ae0f7c231042de58b7cb4bb2c0a526301",
        pgvector17_sha256 = "1a5cb28aec1e81bffb0bd226c363a3aa7cc2ed29b937eab8d653fa90a8a89b83",
        pg_textsearch17_sha256 = "3e46cd7c76072cea4bc3acd85746ed45c6c719e86e6f42b6e4fe19a4a6308668",
        deb_arch = "arm64",
        multiarch = "aarch64-linux-gnu",
        pgbouncer_sha256 = "5d62e021af4c60bb4e7c2d931214fcd34cbb9c05009e837fe8243dda69abc1c3",
        ubuntu = "http://ports.ubuntu.com/ubuntu-ports",
        libevent_sha256 = "e095ad42f0ab92bc63c007234ad90c34bc27b1e01d55f971161581d96bc0107a",
        libcares_sha256 = "67947d310297512ac7882455b4d2a153e95ad11fad574c51a3494038cf06da52",
    ),
    "x86_64": struct(
        postgresql_sha256 = "53ca01952cb581145e4fb16b6b3b675da345a82879f350707b9f65863a0642f4",
        pgvector_sha256 = "6ea44b99e9fec7453638ea598f4cc9adc228f3de250700a523a9c716326f5a03",
        pg_textsearch_sha256 = "5889340d153f7454e773725d187f196cd8d2914c51e0cee9fba518e9ab83ba33",
        libc_bin_sha256 = "4ff873a8ae9622f0bc4e4be8cb1e5b3e94ff53a93a18af10e54f6e55cd7f92d0",
        locales_sha256 = "4ed366bba96eff18bc98ebf3af7e7ac8317d6963afe3b2f33abdb1bd1dd2ae2b",
        postgresql16_sha256 = "f668fbc685cdcb71d6a82f57035bed7d97b059e2d8a1d3adf317ec36c5e861d2",
        pgvector16_sha256 = "8db618ce0d3505fbe81edcbcb6518be0e113bb9ce4f569f934b0101bcba4bfc2",
        postgresql17_sha256 = "af316b6e42266ec0a153bdc9194e0b1b5f12c9ce4f0b13d9a96dfca77d9aaecc",
        pgvector17_sha256 = "990115df72e50ea8805d6279fbd5c8e530d944cd1eb8d2b190907ea8eec0b04c",
        pg_textsearch17_sha256 = "6f24dd365e5169d971e8a25931b5cc176c1ca91531871fa8590a53fbc4d40a7d",
        deb_arch = "amd64",
        multiarch = "x86_64-linux-gnu",
        pgbouncer_sha256 = "660146d7e434f1a74b3514dffd29519cb9c7882dd4aa40ac1d47ad8a42e7c47e",
        ubuntu = "http://archive.ubuntu.com/ubuntu",
        libevent_sha256 = "f95eddfc9e9028567a21b8162a1cb8aae96b2fb168f149c0a5b01d72bfd42471",
        libcares_sha256 = "f84475f79e5b95c4caf98a7aef781bada3de44e9db05438b45b231da8fc7fc04",
    ),
}

_LIBEVENT = "{ubuntu}/pool/main/libe/libevent/libevent-2.1-7t64_2.1.12-stable-9ubuntu2_{arch}.deb"
_LIBCARES = "{ubuntu}/pool/main/c/c-ares/libcares2_1.27.0-1.0ubuntu1_{arch}.deb"
_LOCALES = "{ubuntu}/pool/universe/g/glibc/locales-all_2.39-0ubuntu8_{arch}.deb"
_LIBC_BIN = "{ubuntu}/pool/main/g/glibc/libc-bin_2.39-0ubuntu8_{arch}.deb"

_BUILD = """\
# The tree a server runs from (//bazel/postgres): PostgreSQL finds its share/ and lib/ beside the
# bin/ its programs run from. The locale filegroup below selects only the categories it needs.
filegroup(
    name = "tree",
    srcs = glob(
        ["bin/**", "lib/**", "share/**"],
        exclude = ["share/doc/**", "share/locale/**", "share/locale-input.sha256"],
    ),
    visibility = ["//visibility:public"],
)

cc_library(
    name = "server_headers",
    hdrs = glob(["include/server/**/*.h"]),
    includes = ["include/server"],
    visibility = ["//visibility:public"],
)

exports_files(
    ["bin/initdb", "bin/pg_isready", "bin/postgres"],
    visibility = ["//visibility:public"],
)
"""

_LOCALE_BUILD = """
filegroup(
    name = "locale",
    srcs = glob([
        "share/locale/C.UTF-8/**",
        "share/locale/C.UTF8/**",
        "share/locale/C.utf8/**",
        "share/locale/en_US.utf8/**",
        "share/locale/en_US.UTF-8/**",
        "share/locale/en_US.UTF8/**",
    ]) + [
        "share/locale-input.sha256",
        "share/locale/aa_DJ.utf8/LC_COLLATE",
        "share/locale/aa_ET/LC_NUMERIC",
        "share/locale/bi_VU/LC_NAME",
        "share/locale/chr_US/LC_MEASUREMENT",
        "share/locale/chr_US/LC_MONETARY",
        "share/locale/chr_US/LC_PAPER",
        "share/locale/chr_US/LC_TELEPHONE",
        "share/locale/en_AG/LC_MESSAGES/SYS_LC_MESSAGES",
        "share/licenses/locales/copyright",
    ],
    visibility = ["//visibility:public"],
)

exports_files(
    ["share/locale/C.utf8/LC_CTYPE"],
    visibility = ["//visibility:public"],
)
"""

_PGBOUNCER_BUILD = """\
# PgBouncer and the libraries it loads from lib/, which a test names in LD_LIBRARY_PATH
# (//bazel/postgres:pgbouncer).
filegroup(
    name = "tree",
    srcs = glob(["bin/**", "lib/**"]),
    visibility = ["//visibility:public"],
)

exports_files(
    ["bin/pgbouncer"],
    visibility = ["//visibility:public"],
)
"""

def _postgresql_impl(rctx):
    rctx.download_and_extract(
        url = rctx.attr.postgresql_url,
        sha256 = rctx.attr.postgresql_sha256,
        stripPrefix = rctx.attr.postgresql_strip_prefix,
    )
    required = ["bin/initdb", "bin/postgres", "lib/btree_gin.so"]
    major = rctx.attr.major
    if rctx.attr.pgvector_url:
        data = _deb_data(rctx, "pgvector.deb", rctx.attr.pgvector_url, rctx.attr.pgvector_sha256)

        rctx.extract(data, output = "lib", stripPrefix = "usr/lib/postgresql/%d/lib" % major)
        rctx.extract(data, output = "share/extension", stripPrefix = "usr/share/postgresql/%d/extension" % major)
        rctx.extract(data, output = "share/licenses/pgvector", stripPrefix = "usr/share/doc/postgresql-%d-pgvector" % major)
        rctx.delete("pgvector.deb")
        _trust(rctx, "vector")
        required += [
            "lib/vector.so",
            "share/extension/vector.control",
            "share/extension/vector--0.8.7.sql",
            "share/licenses/pgvector/copyright",
        ]
    if rctx.attr.pg_textsearch_url:
        data = _deb_data(rctx, "pg_textsearch.deb", rctx.attr.pg_textsearch_url, rctx.attr.pg_textsearch_sha256)

        rctx.extract(data, output = "lib", stripPrefix = "usr/lib/postgresql/%d/lib" % major)
        rctx.extract(data, output = "share/extension", stripPrefix = "usr/share/postgresql/%d/extension" % major)
        rctx.extract(data, output = "share/licenses/pg_textsearch", stripPrefix = "usr/share/doc/postgresql-%d-pg-textsearch" % major)
        rctx.delete("pg_textsearch.deb")
        _trust(rctx, "pg_textsearch")
        required += [
            "bin/pg_config",
            "lib/pg_textsearch.so",
            "share/extension/pg_textsearch.control",
            "share/extension/pg_textsearch--1.5.1.sql",
            "share/licenses/pg_textsearch/copyright",
        ]
    if rctx.attr.locales_url:
        locales = _deb_data(rctx, "locales.deb", rctx.attr.locales_url, rctx.attr.locales_sha256)
        rctx.extract(locales, output = "share/locale", stripPrefix = "usr/lib/locale")
        rctx.extract(locales, output = "share/licenses/locales", stripPrefix = "usr/share/doc/locales-all")
        libc_bin = _deb_data(rctx, "libc-bin.deb", rctx.attr.libc_bin_url, rctx.attr.libc_bin_sha256)
        rctx.extract(libc_bin, output = "share/locale/C.utf8", stripPrefix = "usr/lib/locale/C.utf8")
        cp = rctx.which("cp")
        if not cp:
            fail("%s: cp is required to materialize locale spellings" % rctx.name)
        rctx.watch(cp)
        rctx.watch(cp.realpath)
        for source, aliases in {
            "C.utf8": ["C.UTF-8", "C.UTF8"],
            "en_US.utf8": ["en_US.UTF-8", "en_US.UTF8"],
        }.items():
            for alias in aliases:
                result = rctx.execute([cp, "-a", "share/locale/" + source, "share/locale/" + alias])
                if result.return_code:
                    fail("%s: cannot create locale spelling %s: %s" % (rctx.name, alias, result.stderr))
        rctx.file(
            "share/locale-input.sha256",
            rctx.attr.locales_sha256 + "\n" + rctx.attr.libc_bin_sha256 + "\n",
            executable = False,
        )
        rctx.delete("locales.deb")
        rctx.delete("libc-bin.deb")
        required += ["share/locale/C.utf8/LC_CTYPE", "share/locale/en_US.utf8/LC_COLLATE"]
    for path in required:
        if not rctx.path(path).exists:
            fail("%s: the merged tree holds no %s" % (rctx.name, path))
    rctx.file("BUILD.bazel", _BUILD + (_LOCALE_BUILD if rctx.attr.locales_url else ""))

_postgresql = repository_rule(
    implementation = _postgresql_impl,
    attrs = {
        "libc_bin_sha256": attr.string(),
        "libc_bin_url": attr.string(),
        "locales_sha256": attr.string(),
        "locales_url": attr.string(),
        "major": attr.int(default = 18, doc = "The PostgreSQL major version, which the paths inside the .debs name."),
        "pg_textsearch_sha256": attr.string(),
        "pg_textsearch_url": attr.string(doc = "PGDG's pg_textsearch .deb merged into the tree; none when empty."),
        "pgvector_sha256": attr.string(),
        "pgvector_url": attr.string(doc = "PGDG's pgvector .deb merged into the tree; none when empty."),
        "postgresql_sha256": attr.string(mandatory = True),
        "postgresql_strip_prefix": attr.string(mandatory = True),
        "postgresql_url": attr.string(mandatory = True),
        "trusted": attr.bool(doc = "Marks the control files of the merged extensions trusted."),
    },
)

def _trust(rctx, extension):
    """Marks the extension's control file trusted, where the repository asks for it."""
    if rctx.attr.trusted:
        control = "share/extension/%s.control" % extension
        rctx.file(control, rctx.read(control) + "\ntrusted = true\n", executable = False)

def _deb_data(rctx, name, url, sha256):
    """The data.tar.* of the .deb at url, unpacked by Bazel into the directory name."""
    rctx.download_and_extract(url = url, sha256 = sha256, type = "deb", output = name)
    data = [entry for entry in rctx.path(name).readdir() if entry.basename.startswith("data.tar.")]
    if len(data) != 1:
        fail("%s: %s holds %d data.tar.* members, not one" % (rctx.name, url, len(data)))
    return data[0]

def _pgbouncer_impl(rctx):
    rctx.extract(
        _deb_data(rctx, "pgbouncer.deb", rctx.attr.pgbouncer_url, rctx.attr.pgbouncer_sha256),
        output = "bin",
        stripPrefix = "usr/sbin",
    )
    for library in ["libevent", "libcares"]:
        url, sha256 = getattr(rctx.attr, library + "_url"), getattr(rctx.attr, library + "_sha256")
        rctx.extract(
            _deb_data(rctx, library + ".deb", url, sha256),
            output = "lib",
            stripPrefix = "usr/lib/" + rctx.attr.multiarch,
        )
    for unpacked in ["pgbouncer.deb", "libevent.deb", "libcares.deb"]:
        rctx.delete(unpacked)
    for path in ["bin/pgbouncer", "lib/libevent-2.1.so.7", "lib/libcares.so.2"]:
        if not rctx.path(path).exists:
            fail("%s: the tree holds no %s" % (rctx.name, path))
    rctx.file("BUILD.bazel", _PGBOUNCER_BUILD)

_pgbouncer = repository_rule(
    implementation = _pgbouncer_impl,
    attrs = {
        "libcares_sha256": attr.string(mandatory = True),
        "libcares_url": attr.string(mandatory = True),
        "libevent_sha256": attr.string(mandatory = True),
        "libevent_url": attr.string(mandatory = True),
        "multiarch": attr.string(mandatory = True, doc = "The Debian multiarch directory under usr/lib that holds the libraries."),
        "pgbouncer_sha256": attr.string(mandatory = True),
        "pgbouncer_url": attr.string(mandatory = True),
    },
)

def _postgres_impl(module_ctx):
    for cpu, archive in _ARCHIVES.items():
        _postgresql(
            name = "postgresql_" + cpu,
            postgresql_url = _POSTGRESQL.format(version = "18.7.0", cpu = cpu),
            postgresql_sha256 = archive.postgresql_sha256,
            postgresql_strip_prefix = "postgresql-18.7.0-%s-unknown-linux-gnu" % cpu,
            pgvector_url = _PGVECTOR.format(major = 18, arch = archive.deb_arch),
            pgvector_sha256 = archive.pgvector_sha256,
            pg_textsearch_url = _PGTEXTSEARCH.format(major = 18, arch = archive.deb_arch),
            pg_textsearch_sha256 = archive.pg_textsearch_sha256,
            libc_bin_url = _LIBC_BIN.format(ubuntu = archive.ubuntu.replace("http://", "https://"), arch = archive.deb_arch),
            libc_bin_sha256 = archive.libc_bin_sha256,
            locales_url = _LOCALES.format(ubuntu = archive.ubuntu.replace("http://", "https://"), arch = archive.deb_arch),
            locales_sha256 = archive.locales_sha256,
        )
        _postgresql(
            name = "postgresql16_" + cpu,
            postgresql_url = _POSTGRESQL.format(version = "16.16.0", cpu = cpu),
            postgresql_sha256 = archive.postgresql16_sha256,
            postgresql_strip_prefix = "postgresql-16.16.0-%s-unknown-linux-gnu" % cpu,
            major = 16,
            pgvector_url = _PGVECTOR.format(major = 16, arch = archive.deb_arch),
            pgvector_sha256 = archive.pgvector16_sha256,
            trusted = True,
        )
        postgresql17 = dict(
            postgresql_url = _POSTGRESQL.format(version = "17.12.0", cpu = cpu),
            postgresql_sha256 = archive.postgresql17_sha256,
            postgresql_strip_prefix = "postgresql-17.12.0-%s-unknown-linux-gnu" % cpu,
            major = 17,
            pgvector_url = _PGVECTOR.format(major = 17, arch = archive.deb_arch),
            pgvector_sha256 = archive.pgvector17_sha256,
        )
        _postgresql(
            name = "postgresql17_" + cpu,
            **postgresql17
        )
        _postgresql(
            name = "postgresql17_textsearch_" + cpu,
            pg_textsearch_url = _PGTEXTSEARCH.format(major = 17, arch = archive.deb_arch),
            pg_textsearch_sha256 = archive.pg_textsearch17_sha256,
            trusted = True,
            **postgresql17
        )
        _pgbouncer(
            name = "pgbouncer_" + cpu,
            pgbouncer_url = _PGDG.format(arch = archive.deb_arch),
            pgbouncer_sha256 = archive.pgbouncer_sha256,
            libevent_url = _LIBEVENT.format(ubuntu = archive.ubuntu, arch = archive.deb_arch),
            libevent_sha256 = archive.libevent_sha256,
            libcares_url = _LIBCARES.format(ubuntu = archive.ubuntu, arch = archive.deb_arch),
            libcares_sha256 = archive.libcares_sha256,
            multiarch = archive.multiarch,
        )
    return module_ctx.extension_metadata(
        root_module_direct_deps = "all",
        root_module_direct_dev_deps = [],
    )

postgres = module_extension(
    implementation = _postgres_impl,
    doc = "The PostgreSQL 18, 17 and 16 and PgBouncer trees of //bazel/postgres, one of each for each CPU type.",
)
