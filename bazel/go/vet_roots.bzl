"""The trees of the root Go module that vets of their own cover."""

# A tree below another comes after it.
VET_ROOTS = ["packages/daemon", "packages/envoy", "packages/envoy/infra"]

def vet_root(package):
    """The innermost tree of VET_ROOTS that holds the package, or None."""
    for root in reversed(VET_ROOTS):
        if package == root or package.startswith(root + "/"):
            return root
    return None
