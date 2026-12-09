"""The shared installation identity and workspace fields of Bun installation consumers."""

# The workspaces the root manifest lists, each with the Bazel package that owns its manifest and
# package_fields. The nested Dispatch e2e workspace belongs to its parent's Bazel package.
# The root BUILD.bazel derives both whole-manifest and projected-field aggregates from this list.
BUN_WORKSPACES = {
    "docs/site": "docs/site",
    "packages/cipher-client": "packages/cipher-client",
    "packages/claude-envoy": "packages/claude-envoy",
    "packages/contracts": "packages/contracts",
    "packages/dispatch": "packages/dispatch",
    "packages/dispatch/e2e": "packages/dispatch",
    "packages/envoy-client": "packages/envoy-client",
    "packages/envoy/internal/dispatch/pmdoc/gen": "packages/envoy/internal/dispatch/pmdoc/gen",
    "packages/pi-envoy": "packages/pi-envoy",
    "packages/pi-legion": "packages/pi-legion",
    "packages/pi-shared": "packages/pi-shared",
    "packages/proof-editor": "packages/proof-editor",
    "packages/test-fixtures": "packages/test-fixtures",
    "scripts": "scripts",
}

_INSTALL = [
    "@bun_deps//:install_fields.json",
    "@bun_deps//:files",
    "//:bun_install_inputs",
]

def bun_workspace_file(workspace, name):
    """The label of name (package.json, or package_fields) in the directory of a workspace."""
    package = BUN_WORKSPACES[workspace]
    if workspace == package:
        return "//%s:%s" % (package, name)
    return "//%s:%s/%s" % (package, workspace[len(package) + 1:], name)

def _workspace_fields(package):
    """The fields of the deepest containing workspace and each workspace owned by package."""
    found = None
    for workspace in BUN_WORKSPACES:
        if package == workspace or package.startswith(workspace + "/"):
            if found == None or len(workspace) > len(found):
                found = workspace
    installed = [found] if found != None else []
    installed += [workspace for workspace, owner in BUN_WORKSPACES.items() if owner == package and workspace != found]
    return [bun_workspace_file(workspace, "package_fields") for workspace in installed]

def bun_install_inputs(package):
    """The existing install's identity and the resolution fields used by a package's commands.

    Both runner.sh and bun_checkout consumers hold these, regardless of how they place the install.
    Linked-workspace fields come from each package_fields provider's transitive closure.
    """
    return _INSTALL + _workspace_fields(package)
