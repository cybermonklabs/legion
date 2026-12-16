"""An OCI image built by one cacheable Bazel action, from inputs Bazel declares and nothing else.

oci_context writes the build's main context as one tar (mnemonic OciContext): each source at its
path from its repository's root, filtered by a .dockerignore with the matcher buildx applies, and
each file's mode in its header (0755 for a source with an executable bit, else 0644). Bazel keys
no source mode: its remote action key marks every input executable, and its caches compare inputs
by content digest. The action is tagged no-cache, which keeps the remote and disk caches from
serving the tar, and a CI job starts from a fresh output base, so in CI the action always runs and
reads the modes. no-cache does not reach Bazel's local action cache: a warm local output base
serves the old tar after a chmod-only change, until a content edit to an input of that
oci_context or a `bazel clean`. It copies tens of MB in seconds.

oci_archive runs tools/oci/cmd/build-oci-archive (mnemonic OciArchive), which unpacks the tar with
its modes and runs `docker buildx build --network=none` on a builder it makes for the one build,
from BUILDKIT_IMAGE, with no network. Each entry of bases (keyed by the full FROM reference it
replaces) and of contexts (keyed by its context name) is first assembled into a directory by a
cacheable action of its own (mnemonic OciNamedContext): a label of one file puts it at its base
name, and a label of more puts each file at its path under its repository's context/. A base is
handed to buildx as <FROM reference>=oci-layout://<dir>@<digest>, a context as <name>=<dir>.

The archive action carries no-sandbox (it reaches the runner's Docker daemon) and no-remote-exec,
and no no-cache, no-remote-cache or requires-network: every byte that decides the archive is in
its key, through <name>.buildx.json and the declared inputs, and no host path is. The builder has
no network, so no RUN, ADD or frontend can read one. The action's environment is empty.

oci_archive_test is the test CI selects: it reads only the archive's metadata, an output of the
same action, so a hit serves both and downloads no archive.
"""

load("//bazel/sh:defs.bzl", "harness_test")

# The BuildKit image of every builder build-oci-archive makes: the mirror of the
# moby/buildkit:buildx-stable-1 row of .github/ci-images.yaml, which
# .github/scripts/check-ci-images.sh holds this constant to.
BUILDKIT_IMAGE = "ghcr.io/cybermonklabs/legion/ci@sha256:cec9f139f45e93c5c69c60f8b07cfad9f43f4ef6b6a6cd917527fea5ff2e3dea"

OciContextInfo = provider(
    doc = "A build's main context as one tar, written by oci_context.",
    fields = {
        "tar": "File, the context as one tar.",
        "strip_prefix": "The directory each source's path lost in the tar, \"\" for none.",
    },
)

OciArchiveInfo = provider(
    doc = "An OCI image layout archive and the metadata that names its bytes.",
    fields = {
        "archive": "The OCI image layout tar (File).",
        "metadata": "The archive's metadata JSON (File).",
    },
)

# The build arguments oci_archive gives itself, or refuses: build-oci-archive gives
# SOURCE_DATE_EPOCH from source_date_epoch, and BUILDKIT_SYNTAX names a frontend BuildKit would
# fetch.
_RESERVED_BUILD_ARGS = ["SOURCE_DATE_EPOCH", "BUILDKIT_SYNTAX"]

_FROM_PREFIX = "ghcr.io/cybermonklabs/legion/ci@sha256:"
_CONTEXT_KINDS = ["debs", "fetch", "gomod", "npm", "bun", "pip", "src"]
_HEX = "0123456789abcdef"
_NAME_CHARS = "abcdefghijklmnopqrstuvwxyz0123456789"

def _repository_path(file):
    """The file's path from its repository's root."""
    path = file.short_path
    if path.startswith("../"):
        # ../<repository>/<path>, a file of an external repository.
        parts = path.split("/", 2)
        if len(parts) < 3:
            fail("%s lies at the root of no repository" % file.path)
        return parts[2]
    return path

def _only(text, chars):
    for c in text.elems():
        if c not in chars:
            return False
    return True

def _is_from_reference(key):
    digest = key[len(_FROM_PREFIX):]
    return key.startswith(_FROM_PREFIX) and len(digest) == 64 and _only(digest, _HEX)

def _is_context_name(key):
    parts = key.split("-")
    if len(parts) < 2 or parts[0] not in _CONTEXT_KINDS:
        return False
    for part in parts[1:]:
        if not part or not _only(part, _NAME_CHARS):
            return False
    return True

def _source_pair(file):
    return [_repository_path(file), file.path]

def _oci_context_impl(ctx):
    tar = ctx.actions.declare_file(ctx.label.name + ".tar")
    strip_prefix = ctx.attr.strip_prefix.strip("/")

    # A depset holds a file reached through two labels once.
    srcs = depset(ctx.files.srcs).to_list()
    command = ctx.actions.args()
    command.add("tar")
    args = ctx.actions.args()
    args.use_param_file("@%s", use_always = True)
    args.set_param_file_format("multiline")
    args.add("--out", tar)
    inputs = list(srcs)
    if ctx.file.dockerignore:
        args.add("--dockerignore", ctx.file.dockerignore)
        inputs.append(ctx.file.dockerignore)
    if strip_prefix:
        args.add("--strip-prefix", strip_prefix)
    args.add("--")
    args.add_all(srcs, map_each = _source_pair)
    ctx.actions.run(
        executable = ctx.attr._oci_context[DefaultInfo].files_to_run,
        arguments = [command, args],
        inputs = inputs,
        outputs = [tar],
        mnemonic = "OciContext",
        progress_message = "Writing the context tar %{output}",
        use_default_shell_env = False,
        # no-cache keeps the remote and disk caches from serving a tar of old modes (the module
        # doc says what it does not reach).
        execution_requirements = {"no-cache": "1"},
    )
    return [
        DefaultInfo(files = depset([tar])),
        OciContextInfo(tar = tar, strip_prefix = strip_prefix),
    ]

oci_context = rule(
    implementation = _oci_context_impl,
    doc = "A build's main context as one tar whose headers carry each file's mode.",
    attrs = {
        "srcs": attr.label_list(
            allow_files = True,
            doc = "Every file of the context, each at its path from its repository's root.",
        ),
        "dockerignore": attr.label(
            allow_single_file = True,
            doc = "A .dockerignore whose patterns leave paths out of the tar, as buildx applies one.",
        ),
        "strip_prefix": attr.string(
            doc = "A directory each source lies under, which its path in the tar loses.",
        ),
        "_oci_context": attr.label(
            default = Label("//tools/oci/cmd/oci-context"),
            executable = True,
            cfg = "exec",
        ),
    },
)

def _named_context(ctx, key, target):
    """The directory one entry of bases or contexts is assembled into, by its own action."""
    files = target[DefaultInfo].files.to_list()
    label = str(target.label)
    if not files:
        fail("%s, the named context %s, gives no file" % (label, key))
    if len(files) > 1:
        for file in files:
            if not _repository_path(file).startswith("context/"):
                fail("%s, the named context %s, gives %s, which lies outside its repository's context/: a named context is one file, or files under context/" % (label, key, file.short_path))
    directory = ctx.actions.declare_directory(
        "%s.contexts/%s" % (ctx.label.name, key.replace("/", "_").replace(":", "_").replace("@", "_")),
    )
    command = ctx.actions.args()
    command.add("tree")
    args = ctx.actions.args()
    args.use_param_file("@%s", use_always = True)
    args.set_param_file_format("multiline")
    args.add("--out", directory.path)
    args.add("--label", label)
    args.add("--")
    args.add_all(files, map_each = _source_pair)
    ctx.actions.run(
        executable = ctx.attr._oci_context[DefaultInfo].files_to_run,
        arguments = [command, args],
        inputs = files,
        outputs = [directory],
        mnemonic = "OciNamedContext",
        progress_message = "Assembling the named context %s of %%{label}" % key,
        use_default_shell_env = False,
    )
    return directory

def _oci_archive_impl(ctx):
    for key in ctx.attr.bases:
        if not _is_from_reference(key):
            fail("bases key %r is no full FROM reference %s<64 hex>" % (key, _FROM_PREFIX), attr = "bases")
    for key in ctx.attr.contexts:
        if not _is_context_name(key):
            fail("contexts key %r is no context name: one of %s, then '-' and lower-case words" % (key, ", ".join(_CONTEXT_KINDS)), attr = "contexts")
    for name in ctx.attr.build_args:
        if name in _RESERVED_BUILD_ARGS or name in ctx.attr.build_arg_files:
            fail("build argument %s is not build_args' to give: %s" % (
                name,
                "build_arg_files gives it" if name in ctx.attr.build_arg_files else "build-oci-archive gives or refuses it",
            ), attr = "build_args")
    for name in ctx.attr.build_arg_files:
        if name in _RESERVED_BUILD_ARGS:
            fail("build argument %s is not build_arg_files' to give" % name, attr = "build_arg_files")

    variables = {}
    for target in ctx.attr.make_variables:
        variables.update(target[platform_common.TemplateVariableInfo].variables)
    build_args = {
        name: ctx.expand_make_variables("build_args", ctx.attr.build_args[name], variables)
        for name in sorted(ctx.attr.build_args)
    }

    context = ctx.attr.context[OciContextInfo]
    dockerfile = _repository_path(ctx.file.dockerfile)
    if context.strip_prefix:
        if not dockerfile.startswith(context.strip_prefix + "/"):
            fail("the Dockerfile %s lies outside the context's strip_prefix %s" % (dockerfile, context.strip_prefix), attr = "dockerfile")
        dockerfile = dockerfile[len(context.strip_prefix) + 1:]

    named = []
    directories = []
    for kind, entries in [("oci-layout", ctx.attr.bases), ("dir", ctx.attr.contexts)]:
        for key in sorted(entries):
            directory = _named_context(ctx, key, entries[key])
            directories.append(directory)
            named.append({"kind": kind, "name": key, "path": directory.path})

    arg_files = {}
    for name in sorted(ctx.attr.build_arg_files):
        files = ctx.attr.build_arg_files[name][DefaultInfo].files.to_list()
        if len(files) != 1:
            fail("build_arg_files %s gives %d files; a build argument is one file's text" % (name, len(files)), attr = "build_arg_files")
        arg_files[name] = files[0]

    buildx_json = ctx.actions.declare_file(ctx.label.name + ".buildx.json")
    ctx.actions.write(
        output = buildx_json,
        content = json.encode_indent({
            "build_arg_files": {name: arg_files[name].path for name in sorted(arg_files)},
            "build_args": build_args,
            "builder_image": BUILDKIT_IMAGE,
            "context_tar": context.tar.path,
            "contexts": named,
            "deadline_seconds": ctx.attr.deadline_seconds,
            "dockerfile": dockerfile,
            "dockerfile_input": ctx.file.dockerfile.path,
            "platform": ctx.attr.platform,
            "source_date_epoch": ctx.attr.source_date_epoch,
        }) + "\n",
    )

    args = ctx.actions.args()
    args.add("build")
    args.add("--config", buildx_json)
    args.add("--out", ctx.outputs.out)
    args.add("--metadata", ctx.outputs.metadata)
    ctx.actions.run(
        executable = ctx.attr._archive_builder[DefaultInfo].files_to_run,
        arguments = [args],
        inputs = [buildx_json, context.tar, ctx.file.dockerfile] + directories + arg_files.values(),
        outputs = [ctx.outputs.out, ctx.outputs.metadata],
        mnemonic = "OciArchive",
        progress_message = "Building the OCI archive %{output}",
        use_default_shell_env = False,
        env = {},
        execution_requirements = {
            "no-remote-exec": "1",
            "no-sandbox": "1",
        },
    )
    return [
        DefaultInfo(files = depset([ctx.outputs.out, ctx.outputs.metadata])),
        OciArchiveInfo(archive = ctx.outputs.out, metadata = ctx.outputs.metadata),
        OutputGroupInfo(build_inputs = depset(
            [buildx_json, context.tar, ctx.executable._archive_builder] + directories,
        )),
    ]

oci_archive = rule(
    implementation = _oci_archive_impl,
    doc = "Build an OCI archive with docker buildx --network=none on a network-less BuildKit.",
    attrs = {
        "context": attr.label(
            mandatory = True,
            providers = [OciContextInfo],
            doc = "The build's main context, an oci_context.",
        ),
        "dockerfile": attr.label(
            allow_single_file = True,
            mandatory = True,
            doc = "The Dockerfile, which the context must hold at its path from its repository's root.",
        ),
        "bases": attr.string_keyed_label_dict(
            allow_files = True,
            doc = "Base images, each keyed by the full FROM reference it replaces; each label's files " +
                  "are an OCI image layout of one manifest.",
        ),
        "contexts": attr.string_keyed_label_dict(
            allow_files = True,
            doc = "Named contexts, each keyed by its context name (debs-, fetch-, gomod-, npm-, bun-, " +
                  "pip- or src-<name>).",
        ),
        "build_args": attr.string_dict(
            doc = "Build arguments; each value is expanded with the Make variables of make_variables.",
        ),
        "make_variables": attr.label_list(
            providers = [platform_common.TemplateVariableInfo],
            doc = "Targets whose TemplateVariableInfo gives the Make variables build_args expand.",
        ),
        "build_arg_files": attr.string_keyed_label_dict(
            allow_files = True,
            doc = "Build arguments whose value is one file's text, without one trailing newline.",
        ),
        "platform": attr.string(
            default = "linux/amd64",
            doc = "The platform the image is built for.",
        ),
        "source_date_epoch": attr.string(
            default = "0",
            doc = "SOURCE_DATE_EPOCH, which every layer file's mtime is clamped to.",
        ),
        "deadline_seconds": attr.int(
            default = 3600,
            doc = "The action's own deadline: the build is stopped when it passes.",
        ),
        "out": attr.output(
            mandatory = True,
            doc = "The OCI image layout tar.",
        ),
        "metadata": attr.output(
            mandatory = True,
            doc = "The archive's metadata JSON.",
        ),
        "_archive_builder": attr.label(
            default = Label("//tools/oci/cmd/build-oci-archive"),
            executable = True,
            cfg = "exec",
        ),
        "_oci_context": attr.label(
            default = Label("//tools/oci/cmd/oci-context"),
            executable = True,
            cfg = "exec",
        ),
    },
)

def oci_archive_test(name, metadata, platform = "linux/amd64", tags = [], **kwargs):
    """The test of an oci_archive that CI selects: it holds the archive's metadata alone.

    It runs //bazel/oci:metadata-test.sh <metadata> <platform> <BUILDKIT_IMAGE>. Its data is the
    metadata file and nothing else, so under --remote_download_toplevel a hit downloads no
    archive, and no test can sit in its data.

    Args:
      name: the test's name.
      metadata: the label of the oci_archive's metadata output.
      platform: the platform the archive is built for.
      tags: the test's tags; image-inputs, oci-archive and x86_64 are added.
      **kwargs: passed to harness_test; data is refused.
    """
    if "data" in kwargs:
        fail("%s: oci_archive_test holds the metadata alone, so it takes no data" % name)
    harness_test(
        name = name,
        src = "//bazel/oci:metadata-test.sh",
        args = ["$(rootpath %s)" % metadata, platform, BUILDKIT_IMAGE],
        data = [metadata],
        tags = tags + [tag for tag in ["image-inputs", "oci-archive", "x86_64"] if tag not in tags],
        target_compatible_with = ["@platforms//os:linux", "@platforms//cpu:x86_64"],
        **kwargs
    )
