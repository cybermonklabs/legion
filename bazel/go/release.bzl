"""Release cross-links and independent, declared license-notice actions."""

load("@release_manifests//:release.bzl", "LEGION_X_DEFS", "RELEASE_PLATFORMS")
load("@rules_go//go:def.bzl", _go_binary = "go_binary")
load("//bazel/fetch:defs.bzl", "fetch_marker")
load(":srcs.bzl", "go_srcs", "go_srcs_for_platform")

_LEGION = "packages/daemon/cmd/legion"
_CIPHER = "packages/envoy/cmd/cipher"

def release_binaries(binary):
    """Add cross go_binary outputs beside their private command library, not source-only checks.

    The Go wrapper calls this for every binary. Infra's ./cmd/... population therefore follows
    Gazelle's command packages, including new commands, rather than a fixed list of two labels.
    """
    package = native.package_name()
    if package == _LEGION:
        family = "legion"
    elif package == _CIPHER:
        family = "cipher"
    elif package.startswith("packages/envoy/infra/cmd/"):
        family = "infra"
    else:
        return
    # rules_go invokes the SDK compiler/linker directly, not `go build`, so there is no
    # go-build VCS stamping step or -buildvcs flag here. Literal x_defs retain the release links.
    for platform in RELEASE_PLATFORMS[family]:
        goos, goarch = platform.split("/")
        name = binary["name"] + "_release_" + goos + "_" + goarch
        attrs = dict(binary)
        attrs.update(
            name = name,
            goos = goos,
            goarch = goarch,
            pure = "on",
            tags = ["release-cross-build"],
            visibility = ["//visibility:public"],
        )
        if family == "legion":
            attrs["x_defs"] = LEGION_X_DEFS
        _go_binary(**attrs)

def _release_notice_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_file(ctx.label.name + "/" + ctx.attr.filename)
    license = [file for file in ctx.files.sdk_notices if file.basename == "LICENSE"][0]
    args = ctx.actions.args()
    args.add_all([sdk.go, ctx.executable.checker, ctx.file.helper])
    args.add(ctx.attr.module)
    args.add(out)
    args.add(license.dirname)
    args.add_all(ctx.attr.packages)
    env = {"GOOS": ctx.attr.goos, "GOARCH": ctx.attr.goarch}
    if ctx.attr.cgo_off:
        env["CGO_ENABLED"] = "0"
    ctx.actions.run_shell(
        arguments = [args],
        command = """
            set -eu
            root="$PWD"
            go="$root/$1" checker="$root/$2" helper="$root/$3"
            module="$4" out="$root/$5" sdk_notices="$root/$6"
            shift 6
            scratch=$(mktemp -d)
            trap 'chmod -R u+w "$scratch" 2>/dev/null || true; rm -rf "$scratch"' EXIT
            export PATH="$(dirname "$go"):$PATH" GOROOT="$(dirname "$(dirname "$go")")"
            export HOME="$scratch" TMPDIR="$scratch" GOENV=off GOTOOLCHAIN=local GOFLAGS=-trimpath
            export GO_LICENSES_BIN="$checker" GO_LICENSES_MODULE="$root/tools"
            export GO_SDK_LICENSE_DIR="$sdk_notices" GOWORK="$root/go.work"
            mkdir -p "$(dirname "$out")"
            cd "$module"
            sh "$helper" "$out" "$@"
        """,
        inputs = depset(
            ctx.files.srcs + ctx.files.sdk_notices + ctx.files.fetch_markers + [
                ctx.file.helper,
                sdk.go,
                sdk.root_file,
                sdk.package_list,
            ],
            transitive = [sdk.srcs, sdk.headers, sdk.tools, sdk.libs],
        ),
        tools = [ctx.attr.checker[DefaultInfo].files_to_run],
        outputs = [out],
        env = env,
        use_default_shell_env = True,
        execution_requirements = {"no-sandbox": "1", "requires-network": "1"},
        mnemonic = "GoReleaseNotices",
        progress_message = "Writing release notices %{label}",
    )
    return [DefaultInfo(files = depset([out]))]

_release_notice = rule(
    implementation = _release_notice_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True),
        "sdk_notices": attr.label(default = "@release_sdk_notices//:notices"),
        "fetch_markers": attr.label_list(allow_files = True),
        "helper": attr.label(default = "//scripts:go-third-party-notices.sh", allow_single_file = True),
        "checker": attr.label(default = "//tools:go_licenses", executable = True, cfg = "exec"),
        "module": attr.string(mandatory = True),
        "packages": attr.string_list(mandatory = True),
        "filename": attr.string(mandatory = True),
        "goos": attr.string(mandatory = True),
        "goarch": attr.string(mandatory = True),
        "cgo_off": attr.bool(default = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def _notices_group_impl(ctx):
    return [DefaultInfo(files = depset(transitive = [dep[DefaultInfo].files for dep in ctx.attr.srcs]))]

# The group and every notices action hold the same marker directly. Forcing that marker reruns
# every notices action; it is not returned as an extra notices output.
_notices_group = rule(
    implementation = _notices_group_impl,
    attrs = {
        "srcs": attr.label_list(),
        "fetch_markers": attr.label_list(allow_files = True),
    },
)

def release_checks():
    """Declare the notices for the published archives, separately from command build discovery."""
    common = [
        "//:go_work",
        "//packages/envoy/internal/dispatch/specform/ste:all_files",
        "//packages/envoy/infra/internal/natschart:all_files",
    ]
    go_srcs(
        name = "listener_native_notice_srcs",
        deps = ["//packages/envoy/cmd/listener"],
        tags = ["manual"],
    )
    outputs = []
    families = [
        ("legion", "packages/daemon", ["./cmd/legion"], True, "legion", False),
        ("listener", "packages/envoy", ["./cmd/listener"], False, "legion-envoy", True),
        ("listener", "packages/envoy", ["./cmd/cipher", "./cmd/cipher-helper"], True, "agent-secrets", True),
        ("cipher", "packages/envoy", ["./cmd/cipher"], True, "agent-secrets", False),
        ("infra", "packages/envoy/infra", ["./cmd/pulumi-resource-envoy-infra"], True, "pulumi-resource-envoy-infra", False),
        ("infra", "packages/envoy/infra", ["./cmd/envoy-infra"], True, "envoy-infra", False),
    ]
    for family, module, packages, cgo_off, prefix, arch_only in families:
        for platform in RELEASE_PLATFORMS[family]:
            goos, goarch = platform.split("/")
            filename = prefix + "-" + (goarch if arch_only else goos + "-" + goarch)
            name = "release_notices_" + filename.replace("-", "_")
            source_name = name + "_srcs"
            # Select outside the incoming rule transition: its platform attributes must be
            # literals. The native listener branch keeps its existing cgo configuration.
            go_srcs_for_platform(
                name = source_name if cgo_off else source_name + "_cross",
                deps = ["//" + module + "/" + package[2:] for package in packages],
                goos = goos,
                goarch = goarch,
                pure = "on" if cgo_off else "auto",
                tags = ["manual"],
            )
            if not cgo_off:
                native.filegroup(
                    name = source_name,
                    srcs = select({
                        "@rules_go//go/platform:" + goos + "_" + goarch: [":listener_native_notice_srcs"],
                        "//conditions:default": [":" + source_name + "_cross"],
                    }),
                    tags = ["manual"],
                )
            _release_notice(
                name = name,
                srcs = common + [":" + source_name],
                fetch_markers = fetch_marker("release_notices"),
                module = module,
                packages = packages,
                filename = filename,
                goos = goos,
                goarch = goarch,
                cgo_off = cgo_off,
                tags = ["manual"],
            )
            outputs.append(":" + name)
    _notices_group(
        name = "release_notices",
        srcs = outputs,
        fetch_markers = fetch_marker("release_notices"),
        tags = ["manual"],
        visibility = ["//visibility:public"],
    )
