"""Expose only pre-cutoff pull request numbers, so newer runs keep one test key."""

def _dispatch_change_impl(ctx):
    state = ctx.path(ctx.attr.base_state)
    base_state = ctx.read(state).strip()
    cutoff = state.dirname.get_child("files").get_child("packages/envoy/internal/dispatch/tables/baseline/_cutoff.txt")
    ctx.watch(cutoff)
    bound = None
    if base_state == "base" and cutoff.exists:
        for line in ctx.read(cutoff).splitlines():
            if line.startswith("pull-request="):
                bound = int(line[len("pull-request="):])
    numbers = {}
    for raw in ctx.getenv("LEGION_PULL_REQUESTS", "").replace(",", " ").split(" "):
        if not raw:
            continue
        if raw.strip("0123456789") or int(raw) <= 0:
            fail("LEGION_PULL_REQUESTS holds %r, not a positive decimal pull request number" % raw)
        number = int(raw)
        if bound != None and number < bound:
            numbers[number] = True
    ctx.file("pull_requests", "".join([str(number) + "\n" for number in sorted(numbers)]), executable = False)
    ctx.file("BUILD.bazel", 'filegroup(name = "context", srcs = ["pull_requests"], visibility = ["//visibility:public"])\n', executable = False)

dispatch_change = repository_rule(
    implementation = _dispatch_change_impl,
    attrs = {"base_state": attr.label(mandatory = True, allow_single_file = True)},
)
