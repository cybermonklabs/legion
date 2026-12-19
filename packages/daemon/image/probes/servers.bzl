"""probe_server: a directory the probe runner serves on a container's loopback (run.sh --server)."""

def _probe_server_impl(ctx):
    outs = []
    for target, path in ctx.attr.files.items():
        files = target.files.to_list()
        if len(files) != 1:
            fail("%s gives %d files, and probe_server places one file a label" % (target.label, len(files)))
        file = files[0]
        out = ctx.actions.declare_file("%s/%s" % (ctx.label.name, path.format(dir = file.dirname.rpartition("/")[2], file = file.basename)))
        ctx.actions.symlink(output = out, target_file = file)
        outs.append(out)
    return [DefaultInfo(files = depset(outs), runfiles = ctx.runfiles(files = outs))]

probe_server = rule(
    implementation = _probe_server_impl,
    attrs = {
        "files": attr.label_keyed_string_dict(
            allow_files = True,
            mandatory = True,
            doc = "Each file, by its label, and its path in the directory, in which {file} is the " +
                  "file's name and {dir} the name of the directory that holds it: an http_file " +
                  "row's version folder, so the path follows the row and no BUILD line repeats it.",
        ),
    },
    doc = "The directory <package>/<name> of the runfiles, holding each file at its path, which a " +
          "container test of the image names to the probe runner as --server <name>=<that path>.",
)
