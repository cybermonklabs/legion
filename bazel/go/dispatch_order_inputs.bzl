load("@dispatch_lint_roots//:roots.bzl", "LINT_ROOTS")
load("@legion_workspace_packages//:envoy_go_names.bzl", "ENVOY_GO_NAMES")
load("@legion_workspace_packages//:packages.bzl", "PACKAGES")

# The check also reads its fixed roots, even when a new package has no marker or note claim.
_FIXED_ROOTS = [
    "packages/envoy/internal/dispatch",
    "packages/envoy/dispatchwire",
    "packages/envoy/dispatchbody",
    "packages/envoy/steprecord",
    "packages/envoy/going",
    "packages/envoy/loadtest",
    "packages/envoy/internal/tests3",
]

def _inputs_impl(ctx):
    names = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.write(output = names, content = "\n".join(ctx.attr.go_names) + "\n")
    return [DefaultInfo(files = depset([names], transitive = [src[DefaultInfo].files for src in ctx.attr.srcs]))]

_inputs = rule(
    implementation = _inputs_impl,
    attrs = {
        "go_names": attr.string_list(mandatory = True),
        "srcs": attr.label_list(),
    },
)

def dispatch_order_inputs(name):
    roots = {root: True for root in LINT_ROOTS + _FIXED_ROOTS}
    _inputs(
        name = name,
        go_names = ENVOY_GO_NAMES,
        srcs = [
            "//%s:go_files" % package
            for package, _ in PACKAGES
            if package.startswith("packages/envoy/cmd/dispatch") or _under_root(package, roots)
        ],
    )

def _under_root(package, roots):
    parts = package.split("/")
    return any(["/".join(parts[:end]) in roots for end in range(3, len(parts) + 1)])
