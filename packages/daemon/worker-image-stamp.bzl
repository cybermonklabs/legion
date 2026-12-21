"""Extract the daemon contract order from Bazel's stable workspace status.

CI selects bazel/go/contract-order-status.sh as its workspace status command. Only the order,
not the checkout's commit, the runner's name or the other status lines, enters the test key.
"""

def _worker_image_stamp_impl(ctx):
    order = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.run_shell(
        inputs = [ctx.info_file],
        outputs = [order],
        arguments = [ctx.info_file.path, order.path],
        command = """awk '$1 == "STABLE_DAEMON_CONTRACT_ORDER" { print $2 }' "$1" > "$2" """,
    )
    return [DefaultInfo(files = depset([order]))]

worker_image_stamp = rule(implementation = _worker_image_stamp_impl)
