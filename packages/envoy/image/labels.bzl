"""image_labels: the labels file oci_image's `labels` reads, with the commit the image is built from.

Each entry of `labels` is written as it is given. The label `revision` names carries
STABLE_LEGION_COMMIT of the stable status file where the build stamps (a release's
--stamp --workspace_status_command=bazel/image/status-release.sh), and is empty otherwise. A stamped
build whose status has no such key, such as a test leg stamped with another status command, writes
it empty too, so its image is the unstamped one, as rules_go leaves a stamped x_defs value whose
key is missing unset.
"""

load("@aspect_bazel_lib//lib:stamping.bzl", "STAMP_ATTRS", "maybe_stamp")

def _image_labels_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".txt")
    fixed = "".join(["%s=%s\n" % (key, value) for key, value in sorted(ctx.attr.labels.items())])
    stamp = maybe_stamp(ctx)
    if not stamp:
        ctx.actions.write(out, fixed + ctx.attr.revision + "=\n")
        return [DefaultInfo(files = depset([out]))]
    ctx.actions.run_shell(
        command = 'printf "%s" "$1" >"$4" && awk -v label="$3" \'$1 == "STABLE_LEGION_COMMIT" { commit = $2 } END { print label "=" commit }\' "$2" >>"$4"',
        arguments = [fixed, stamp.stable_status_file.path, ctx.attr.revision, out.path],
        inputs = [stamp.stable_status_file],
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "ImageLabels",
        progress_message = "Writing the labels of %{label}",
    )
    return [DefaultInfo(files = depset([out]))]

image_labels = rule(
    implementation = _image_labels_impl,
    attrs = dict({
        "labels": attr.string_dict(doc = "The labels written as given."),
        "revision": attr.string(mandatory = True, doc = "The label that carries the stamped commit."),
    }, **STAMP_ATTRS),
    doc = "A labels file whose `revision` label is the stamped STABLE_LEGION_COMMIT, or empty.",
)
