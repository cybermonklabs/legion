"""An OCI archive and its measured metadata, built with the job's named buildx builder.

oci_archive runs tools/oci/cmd/build-oci-archive from the execroot. The program finds the
real checkout through the declared .bazelrc marker, builds from context there, and checks
identity.json against the builder it measures. srcs names every other file the build reads;
the dockerfile, identity, checkout marker, tools with their runfiles, and optional base
outputs are already declared and hashed inputs.

identity.json and builder.json come from @image_runtime_inputs (bazel/tools/repositories.bzl),
which the job fills with --repo_env before Bazel looks the action up. The action runs without
the default shell environment: the program reaches docker by builder.json's absolute path, with an
environment it makes from builder.json alone, so no --action_env reaches this or any other action.

The action disables disk and remote caching, runs outside the sandbox and allows network
access. Producers also carry no-cache, no-sandbox and requires-network in their tags.
"""

OciArchiveInfo = provider(
    doc = "An OCI image layout archive and the metadata that verifies its bytes and build inputs.",
    fields = {
        "archive": "The OCI image layout tar (File).",
        "metadata": "The archive's measured metadata JSON (File).",
    },
)

def _input_name(file):
    name = file.short_path
    if name.startswith("../"):
        name = "external/" + name[3:]
    # A Bazel label's characters include no NUL, and build-oci-archive refuses one in a name.
    if "\n" in name or "\t" in name:
        fail("input %r has a logical name with newline or tab" % file.path)
    for part in name.split("/"):
        if part in ["", ".", ".."]:
            fail("input %r has no clean relative logical name: %r" % (file.path, name))
    return name

def _tool_inputs(target):
    """The executable, runfiles and repository mapping that a tool brings to the action.

    The runfiles manifest is left out: Bazel writes into it the absolute path of each runfile
    under the output base, so its bytes change with the host's paths while the files it names,
    which are listed here, do not. The action still receives it through tools.
    """
    info = target[DefaultInfo]
    tool = info.files_to_run
    files = [tool.executable]
    if tool.repo_mapping_manifest:
        files.append(tool.repo_mapping_manifest)
    transitive = []
    for runfiles in [info.default_runfiles, info.data_runfiles]:
        if runfiles:
            transitive.append(runfiles.files)
            for entry in runfiles.symlinks.to_list() + runfiles.root_symlinks.to_list():
                files.append(entry.target_file)
    return depset(direct = files, transitive = transitive)

def _oci_archive_impl(ctx):
    if bool(ctx.attr.base) != bool(ctx.attr.base_name):
        fail("base_name must be nonempty exactly when base is set", attr = "base_name")
    for name in ["SOURCE_DATE_EPOCH", "DISPATCH_BUILD"]:
        if name in ctx.attr.build_args:
            fail("%s comes from identity.json and must not be set in build_args" % name, attr = "build_args")

    direct_inputs = [ctx.file.dockerfile, ctx.file.identity, ctx.file._checkout_marker] + ctx.files.srcs
    base = None
    if ctx.attr.base:
        base = ctx.attr.base[OciArchiveInfo]
        direct_inputs += [base.archive, base.metadata]
    action_inputs = depset(
        direct = direct_inputs,
        transitive = [_tool_inputs(ctx.attr._archive_builder), _tool_inputs(ctx.attr._runtimeids)],
    )

    named_inputs = {}
    # A depset deduplicates the same File reached through more than one label.
    for file in action_inputs.to_list():
        name = _input_name(file)
        if name in named_inputs:
            fail("duplicate input name %r for %s and %s" % (name, named_inputs[name].path, file.path))
        named_inputs[name] = file
    # The manifest is mechanically derived from these dependencies. Hashing the manifest
    # itself would require a circular self-hash, so it is left out of the list. So is builder.json:
    # it holds the runner's paths, and the list's hash enters the metadata, which consumers hold,
    # while builder.json may enter only this action's key.
    inputs = ctx.actions.declare_file(ctx.label.name + ".inputs.json")
    ctx.actions.write(
        output = inputs,
        content = json.encode([
            {"name": name, "path": named_inputs[name].path}
            for name in sorted(named_inputs)
        ]),
    )

    args = ctx.actions.args()
    args.add("--checkout-marker", ctx.file._checkout_marker)
    args.add("--dockerfile", ctx.file.dockerfile.short_path)
    args.add("--context", ctx.attr.context)
    args.add("--identity", ctx.file.identity)
    args.add("--runtimeids", ctx.executable._runtimeids)
    args.add("--builder-config", ctx.file.builder_config)
    for name in sorted(ctx.attr.build_args):
        args.add("--build-arg", name + "=" + ctx.attr.build_args[name])
    args.add("--inputs", inputs)
    args.add("--out", ctx.outputs.out)
    args.add("--metadata", ctx.outputs.metadata)
    if base:
        args.add("--base-archive", base.archive)
        args.add("--base-metadata", base.metadata)
        args.add("--base-name", ctx.attr.base_name)

    ctx.actions.run(
        executable = ctx.attr._archive_builder[DefaultInfo].files_to_run,
        arguments = [args],
        inputs = depset([inputs, ctx.file.builder_config], transitive = [action_inputs]),
        tools = [ctx.attr._runtimeids[DefaultInfo].files_to_run],
        outputs = [ctx.outputs.out, ctx.outputs.metadata],
        mnemonic = "OciArchive",
        use_default_shell_env = False,
        execution_requirements = {
            "no-cache": "1",
            "no-sandbox": "1",
            "requires-network": "1",
        },
    )
    return [
        DefaultInfo(files = depset([ctx.outputs.out, ctx.outputs.metadata])),
        OciArchiveInfo(archive = ctx.outputs.out, metadata = ctx.outputs.metadata),
    ]

oci_archive = rule(
    implementation = _oci_archive_impl,
    doc = "Build an OCI archive from the checkout and verify its builder, optional base and result.",
    attrs = {
        "dockerfile": attr.label(
            allow_single_file = True,
            mandatory = True,
            doc = "The Dockerfile in the real checkout, relative to its root.",
        ),
        "context": attr.string(
            mandatory = True,
            doc = "The build context directory from the checkout root, not this package.",
        ),
        "srcs": attr.label_list(
            allow_files = True,
            doc = "Every other file the build reads; distinct files must have distinct logical names.",
        ),
        "build_args": attr.string_dict(
            doc = "Build arguments; SOURCE_DATE_EPOCH and DISPATCH_BUILD come from identity.json.",
        ),
        "base": attr.label(
            providers = [OciArchiveInfo],
            doc = "An optional oci_archive whose archive and metadata supply the local base.",
        ),
        "base_name": attr.string(
            doc = "The Dockerfile's build-context name for base; nonempty exactly when base is set.",
        ),
        "identity": attr.label(
            allow_single_file = True,
            mandatory = True,
            doc = "identity.json with the build arguments and premeasured builder identities.",
        ),
        "builder_config": attr.label(
            allow_single_file = True,
            mandatory = True,
            doc = "builder.json: the job's named buildx builder, the docker client's absolute path, " +
                  "DOCKER_CONFIG and DOCKER_HOST; an input of this action alone, out of the inputs list.",
        ),
        "out": attr.output(
            mandatory = True,
            doc = "The OCI image layout tar.",
        ),
        "metadata": attr.output(
            mandatory = True,
            doc = "The measured metadata JSON written beside the archive.",
        ),
        "_archive_builder": attr.label(
            default = Label("//tools/oci/cmd/build-oci-archive"),
            executable = True,
            cfg = "exec",
        ),
        "_runtimeids": attr.label(
            default = Label("//tools/runtimeids:runtimeids"),
            executable = True,
            cfg = "exec",
        ),
        "_checkout_marker": attr.label(
            default = Label("//:.bazelrc"),
            allow_single_file = True,
        ),
    },
)
