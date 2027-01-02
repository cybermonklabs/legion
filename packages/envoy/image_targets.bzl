"""Bazel versions of the listener, intake receiver and merge-window release images, and of the Dispatch image of a live test."""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_oci//oci:defs.bzl", "oci_image")
load("@rules_pkg//pkg:mappings.bzl", "pkg_attributes", "pkg_files")
load("@rules_pkg//pkg:tar.bzl", "pkg_tar")
load("@tar.bzl", "tar")
load("//bazel/go:static_binaries.bzl", "static_binaries")
load("//bazel/images:debian.bzl", "debian_layers")
load("//bazel/images:go_notices.bzl", "go_notices")
load("//bazel/images:oci_files.bzl", "image_account", "oci_file", "oci_layer_files")

_BOOKWORM = "@base_debian_bookworm_slim"
_TRIXIE = "@base_debian_trixie_slim"
_CA_FILE = "/etc/ssl/certs/ca-certificates.crt"
_SOURCE = {"org.opencontainers.image.source": "https://github.com/cybermonklabs/legion"}
_WEB = "//packages/dispatch:envoy_image_web_dist"
_WEB_NOTICE = "THIRD_PARTY_NOTICES.txt"
_ASSEMBLE = "//scripts:assemble-third-party-notices.sh"
_COLLECT = "//scripts:go-third-party-notices.sh"
_WORK = ["//:go_work", "//tools:pinned_go_licenses"]
_LISTENER = "//packages/envoy/cmd/listener"
_DISPATCH = "//packages/envoy/cmd/dispatch"
_INFRA = "//packages/envoy/infra/cmd/envoy-infra"
_RDS = "docker/rds-global-bundle.pem"
_TELEMETRY = "//packages/envoy/eventstoreaccess:redpanda-connect.yaml"
_STE = "//packages/envoy/internal/dispatch/specform/ste:LICENSE"
_CHART = "//packages/envoy/infra/internal/natschart:LICENSE"
_PLAIN_WORDS = "//packages/envoy/internal/dispatch/writingcheck/plainwords:skill/LICENSE"
_MULTIPART = "//packages/envoy/internal/dispatch/api:artifact_upload_multipart_LICENSE"

def _deb_repos(name):
    return {arch: "envoy_%s_debs_%s" % (name, arch) for arch in ["amd64", "arm64"]}

def _program_layer(name, binaries, notice, uid = 0, web = None, assets = {}):
    static_binaries(name = name + "_bin", binaries = binaries)
    pkg_files(
        name = name + "_programs",
        srcs = [":" + name + "_bin"],
        renames = {":" + name + "_bin": "usr/local/bin"},
        attributes = pkg_attributes(mode = "0755", uid = 0, gid = 0),
    )
    pkg_files(
        name = name + "_data",
        srcs = [notice] + list(assets),
        renames = {notice: "usr/share/doc/legion/THIRD_PARTY_NOTICES"} | assets,
        attributes = pkg_attributes(mode = "0644", uid = 0, gid = 0),
    )
    parts = [":" + name + "_programs", ":" + name + "_data"]
    if web:
        pkg_files(
            name = name + "_web",
            srcs = [web],
            renames = {web: "srv/dispatch-web"},
            attributes = pkg_attributes(mode = "0644", uid = uid, gid = uid),
        )
        parts.append(":" + name + "_web")
    pkg_tar(name = name, srcs = parts, create_parents = False)

def _notices(name, binaries, description):
    go_notices(
        name = name + "_go_notices",
        binaries = binaries,
        collector = _COLLECT,
        module = "packages/envoy",
        srcs = _WORK,
    )
    native.genrule(
        name = name + "_notices",
        srcs = [":" + name + "_go_notices"],
        outs = [name + "_third_party_notices.txt"],
        tools = [_ASSEMBLE],
        cmd = "sh $(location %s) $@ %s %s $(location :%s_go_notices)" % (
            _ASSEMBLE,
            shell.quote(description),
            shell.quote("Go modules compiled into the image's executable"),
            name,
        ),
    )
    return ":" + name + "_notices"

def _listener_and_dispatch_proof_images():
    binaries = {
        "//packages/envoy/cmd/audit-reader": "envoy-audit-reader",
        "//packages/envoy/cmd/catchup": "envoy-catchup",
        "//packages/envoy/cmd/cipher": "agent-secrets",
        "//packages/envoy/cmd/cipherd": "envoy-broker",
        "//packages/envoy/cmd/envoy-admin": "envoy-admin",
        "//packages/envoy/cmd/envoy-login": "envoy-login",
        _DISPATCH: "envoy-dispatch",
        "//packages/envoy/cmd/event-jobs": "event-jobs",
        "//packages/envoy/cmd/fanout": "envoy-fanout",
        "//packages/envoy/cmd/merge-bot-fault-proxy": "envoy-merge-bot-fault-proxy",
        "//packages/envoy/cmd/role-service": "envoy-role-service",
        _LISTENER: "envoy-listener",
    }
    go_notices(
        name = "smoke_envoy_go_notices",
        binaries = list(binaries),
        collector = _COLLECT,
        module = "packages/envoy",
        srcs = _WORK + [_STE, _MULTIPART],
    )
    go_notices(
        name = "smoke_infra_go_notices",
        binaries = [_INFRA],
        collector = _COLLECT,
        module = "packages/envoy/infra",
        srcs = _WORK + [_CHART, _STE],
    )
    native.genrule(
        name = "smoke_web_notice",
        srcs = [_WEB],
        outs = ["smoke_web_notice.txt"],
        cmd = "cp $(location %s)/%s $@" % (_WEB, _WEB_NOTICE),
    )
    native.genrule(
        name = "smoke_combined_notice",
        srcs = [":smoke_envoy_go_notices", ":smoke_infra_go_notices", ":smoke_web_notice", _PLAIN_WORDS],
        outs = ["smoke_combined_notice.txt"],
        tools = [_ASSEMBLE],
        cmd = " ".join([
            "sh $(location %s) $@" % _ASSEMBLE,
            shell.quote("Third-party software in the Legion Envoy image. Legion's own code is under the Apache License 2.0. Debian package terms are in /usr/share/doc/<package>/copyright."),
            shell.quote("Go modules compiled into the Envoy commands"),
            "$(location :smoke_envoy_go_notices)",
            shell.quote("Go modules compiled into envoy-infra"),
            "$(location :smoke_infra_go_notices)",
            shell.quote("Packages and typefaces shipped with the Dispatch web application"),
            "$(location :smoke_web_notice)",
            shell.quote("The plain-words rules embedded in envoy-dispatch, adapted from ce-noslop (EveryInc/compound-engineering-plugin)"),
            "$(location %s)" % _PLAIN_WORDS,
        ]),
    )
    user, uid, home = "envoy", 999, "/home/envoy"
    env = {
        "DISPATCH_WEB_DIST": "/srv/dispatch-web",
        "HOME": home,
        "SSL_CERT_FILE": _CA_FILE,
    }
    _program_layer(
        name = "smoke_application",
        binaries = binaries | {_INFRA: "envoy-infra"},
        notice = ":smoke_combined_notice",
        uid = uid,
        web = _WEB,
        assets = {
            _RDS: "etc/ssl/rds/global-bundle.pem",
            _TELEMETRY: "usr/local/share/legion/telemetry/redpanda-connect.yaml",
        },
    )
    image_account(
        name = "smoke_account",
        base = _BOOKWORM,
        user = user,
        uid = uid,
        home = home,
        owned_dirs = [
            home.lstrip("/"),
            home.lstrip("/") + "/.local",
            home.lstrip("/") + "/.local/share",
            home.lstrip("/") + "/.local/share/dispatch",
            "srv/dispatch-web",
        ],
    )
    layers = debian_layers("smoke_debs", _BOOKWORM, _deb_repos("listener")) + [":smoke_account"]
    image = {
        "base": _BOOKWORM,
        "env": env,
        "labels": _SOURCE,
        "target_compatible_with": ["@platforms//os:linux"],
        "user": user,
    }
    oci_image(
        name = "smoke_image",
        entrypoint = ["/usr/local/bin/envoy-listener"],
        exposed_ports = ["9020/tcp"],
        tars = layers + [":smoke_application"],
        **(image | {"labels": image["labels"] | {"org.cybermonklabs.envoy.login-levels": '{"levels":[{"level":0,"settings":{}},{"level":1,"settings":{}},{"level":2,"settings":{}},{"level":3,"settings":{}},{"level":4,"settings":{}},{"level":5,"settings":{}},{"level":6,"settings":{}},{"level":7,"settings":{}},{"level":8,"settings":{}}]}'}})
    )
    oci_file(name = "shipped_combined_notice", image = ":smoke_image", path = "/usr/share/doc/legion/THIRD_PARTY_NOTICES")
    oci_file(name = "shipped_web_notice", image = ":smoke_image", path = "/srv/dispatch-web/" + _WEB_NOTICE)
    oci_layer_files(
        name = "dispatch_proof_shell",
        image = _BOOKWORM,
        paths = [
            "bin",
            "lib*",
            "tmp",
            "usr/bin/cat",
            "usr/bin/dash",
            "usr/bin/mkdir",
            "usr/bin/rm",
            "usr/bin/sh",
            "usr/bin/sleep",
            "usr/bin/stat",
            "usr/bin/true",
            "usr/lib*/ld-linux-*.so.*",
            "usr/lib/*/libc.so.6",
            "usr/lib/*/libpcre2-8.so.*",
            "usr/lib/*/libselinux.so.1",
        ],
    )
    static_binaries(name = "dispatch_proof_bin", binaries = {_DISPATCH: binaries[_DISPATCH]})
    tar(
        name = "dispatch_proof_application",
        srcs = [":dispatch_proof_bin"],
        compress = "zstd",
        mtree = ["./usr/local/bin/envoy-dispatch uid=0 gid=0 mode=0755 time=0 type=file content=$(execpath :dispatch_proof_bin)/envoy-dispatch"],
    )
    oci_image(
        name = "dispatch_proof_image",
        architecture = select({
            "@platforms//cpu:aarch64": "arm64",
            "@platforms//cpu:x86_64": "amd64",
        }),
        entrypoint = ["/usr/local/bin/" + binaries[_DISPATCH]],
        os = "linux",
        tars = [":dispatch_proof_shell", ":smoke_debs_cacerts", ":smoke_account", ":dispatch_proof_application"],
        **{key: value for key, value in image.items() if key != "base"}
    )

def envoy_images():
    """Declare the native-platform OCI artifacts in the Envoy package."""
    _listener_and_dispatch_proof_images()
    for name, base, binary, user, ports, home, dirs in [
        ("merge_window", _TRIXIE, "merge-window", "merge-window", ["8780/tcp"], "/nonexistent", ["var/lib/merge-window"]),
        ("intake_receiver", _BOOKWORM, "intake-receiver", "intake-receiver", ["8080/tcp", "9090/tcp"], "/nonexistent", []),
    ]:
        executable = "envoy-" + binary
        label = "//packages/envoy/cmd/" + binary
        debs = "merge_window" if name == "merge_window" else "intake"
        _program_layer(
            name = name + "_application",
            binaries = {label: executable},
            notice = _notices(name, [label], "Third-party software in the Legion %s image. Debian package terms are in /usr/share/doc/<package>/copyright." % binary),
        )
        image_account(
            name = name + "_account",
            base = base,
            user = user,
            uid = 10001,
            home = home,
            owned_dirs = dirs,
            dir_mode = "0700",
        )
        oci_image(
            name = name + "_image",
            base = base,
            entrypoint = ["/usr/local/bin/" + executable],
            env = {"SSL_CERT_FILE": _CA_FILE},
            exposed_ports = ports,
            labels = _SOURCE,
            target_compatible_with = ["@platforms//os:linux"],
            tars = debian_layers(name + "_debs", base, _deb_repos(debs)) + [":" + name + "_account", ":" + name + "_application"],
            user = "10001:10001",
        )
