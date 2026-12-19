"""stamp_version_keys: the stamp_version_key each bun_output target names, as one file.

stamp_version_keys(name, targets) writes <name>.txt, a line of each target's label and the
stamp_version_key it names (bazel/bun/defs.bzl), the key its pack reads its version from under
--stamp; a target that names none gives its label alone.
"""

_StampVersionKeyInfo = provider(
    doc = "The stamp_version_key a bun_output target names.",
    fields = ["key"],
)

def _key_impl(_target, ctx):
    return [_StampVersionKeyInfo(key = ctx.rule.attr.stamp_version_key)]

_key = aspect(implementation = _key_impl)

def _stamp_version_keys_impl(ctx):
    keys = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.write(keys, "".join([
        "//%s:%s %s\n" % (target.label.package, target.label.name, target[_StampVersionKeyInfo].key)
        for target in ctx.attr.targets
    ]))
    return [DefaultInfo(files = depset([keys]), runfiles = ctx.runfiles([keys]))]

stamp_version_keys = rule(
    implementation = _stamp_version_keys_impl,
    attrs = {
        "targets": attr.label_list(mandatory = True, aspects = [_key], doc = "bun_output targets."),
    },
    doc = "A line of each target's label and the stamp_version_key it names.",
)
