"""Link the owner compatibility driver with the pinned merge order, even on a shallow checkout."""

def _owner_order_impl(rctx):
    api = rctx.path(Label("//packages/daemon/internal/api:BUILD.bazel")).dirname
    ids = {}
    for path in api.readdir(watch = "yes"):
        name = path.basename
        if name.startswith("contract_") and name.endswith(".go") and not name.endswith("_test.go"):
            entry = name.split("_")[1]
            if len(entry) == 14 and entry.isdigit():
                ids[entry] = True

    # The entries already on main retain their numbers. As in daemon-contract-order.sh,
    # entries of the incoming change follow them in ID order.
    prefix = rctx.read(Label("//packages/daemon/internal/daemon:owner_order.txt")).splitlines()
    ordered = [entry for entry in prefix if entry in ids]
    ordered.extend(sorted([entry for entry in ids if entry not in prefix]))
    if not ordered:
        fail("no daemon contract entries in %s" % api)
    rctx.file("BUILD.bazel", "")
    rctx.file("order.bzl", "OWNER_ORDER = %s\n" % repr("v1:" + ",".join(ordered)))

owner_order = repository_rule(implementation = _owner_order_impl)
