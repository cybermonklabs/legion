"""link_variant: a Go program linked again with one of its packages changed.

A test that runs this repository's program with a file edited (a migration added, a schema raised)
needs a second build of it. link_variant compiles the one package that holds the file and links the
program from that package and from the archives Bazel already keeps of every other one, so a variant
costs one compile and one link, and a change elsewhere in the program compiles only what it changes.

The packages that import the changed one are not compiled again. So the change must leave the
package's export data, what an importer's compile reads of it, as it was. Two kinds of change do:
another content of a file the package embeds, and a statement added inside a function the compiler
does not inline, on a line the file already has, so that no declaration moves. The linker holds
every variant to that: an archive records the fingerprint of the export data of each package it was
compiled against, and a link where the changed package's fingerprint is another one fails with
`fingerprint mismatch`.

Nothing imports the program's own package, so no fingerprint would show a change of it, and
link_variant refuses one. It also refuses a program whose go_binary gives gc_linkopts or static: the
program's archive does not name them, so the variant would be linked without them.

A rule that calls link_variant is made by go_variant_rule and builds in the configuration of its
gotags and race, which must be those of the program's go_binary, so that both read the same archives.
"""

load("@rules_go//go:def.bzl", "GoArchive", "GoInfo", "go_context", "go_rule")
load("@rules_go//go/private/rules:transition.bzl", "go_transition", "non_go_transition")

# The cfg of an attribute of a go_variant_rule whose target the program's tags and race do not reach.
WITHOUT_GO_SETTINGS = non_go_transition

_ProgramLinkInfo = provider(
    doc = "What a go_binary gives its link that its archive does not name.",
    fields = {"given": "Each such attribute that is not at its default, as <name> = <value>."},
)

_UNNAMED_LINK_ATTRS = {"gc_linkopts": [], "static": "auto"}

def _program_link_impl(_target, ctx):
    return [_ProgramLinkInfo(given = [
        "%s = %r" % (name, getattr(ctx.rule.attr, name))
        for name, default in _UNNAMED_LINK_ATTRS.items()
        if getattr(ctx.rule.attr, name) != default
    ])]

_program_link = aspect(
    _program_link_impl,
    doc = "Reads the attributes of a program's go_binary that link_variant refuses.",
)

def program_attr(doc, **kwargs):
    """The attribute of a go_variant_rule that names a program for link_variant.

    Args:
      doc: the attribute's documentation.
      **kwargs: passed to attr.label.

    Returns:
      The mandatory label attribute of a go_binary.
    """
    return attr.label(mandatory = True, providers = [GoArchive], aspects = [_program_link], doc = doc, **kwargs)

def go_variant_rule(implementation, attrs, **kwargs):
    """A rule whose implementation may call link_variant.

    Args:
      implementation: the rule's implementation.
      attrs: its attributes, beside gotags and race.
      **kwargs: passed to rule.

    Returns:
      The rule.
    """
    return go_rule(
        implementation,
        attrs = attrs | {
            "gotags": attr.string_list(doc = "The program's build tags, as its go_binary gives them."),
            "race": attr.string(default = "off", values = ["auto", "off", "on"], doc = "The program's race, as its go_binary gives it."),
            "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
            "_go_context_data": attr.label(default = "@rules_go//:go_context_data"),
        },
        cfg = go_transition,
        **kwargs
    )

def variant_path(ctx, name, path):
    """The path at which a rule declares its content of a file or directory of the changed package.

    Args:
      ctx: the rule's context.
      name: the variant's name, one of its own for each variant of the rule.
      path: the file's or the directory's path from the changed package.

    Returns:
      The path to declare, from the rule's package.
    """
    return "%s.%s/%s" % (ctx.label.name, name, path)

def link_variant(ctx, name, program, library, srcs = {}, embeds = {}):
    """Link program with library's package changed.

    Args:
      ctx: the context of a rule go_variant_rule made.
      name: the variant's name, as variant_path takes it.
      program: the go_binary target to link again, of an attribute program_attr made.
      library: the go_library target of the package to change.
      srcs: each Go source file to change, by its path from the package: the File to compile in
        its place, declared at variant_path.
      embeds: each embedded file or directory to change, by its path from the package: the File
        or the directory artifact to embed in its place, declared at variant_path.

    Returns:
      The linked executable.
    """
    go = go_context(ctx, importpath = library[GoInfo].importpath, importmap = library[GoInfo].importmap)
    main = program[GoArchive]
    if main.source.mode != go.mode:
        fail("%s: %s is built with the tags %s and race %s, and this rule with %s and %s: give the go_binary's gotags and race, and no other mode" % (ctx.label, program.label, main.source.mode.tags, main.source.mode.race, go.mode.tags, go.mode.race))
    if program[_ProgramLinkInfo].given:
        fail("%s: %s gives %s, which link_variant does not carry over to the variant's link" % (ctx.label, program.label, " and ".join(program[_ProgramLinkInfo].given)))
    changed = go.archive(go, _changed_source(ctx, name, library[GoInfo], srcs, embeds)).data
    if changed.importmap == main.data.importmap:
        fail("%s: %s is the package %s is the program of, and link_variant changes only a package it imports" % (ctx.label, library.label, program.label))
    packages = main.transitive.to_list()
    linked = [changed if package.importmap == changed.importmap else package for package in packages]
    if linked == packages:
        fail("%s: %s links no package %s" % (ctx.label, program.label, changed.importpath))
    executable = ctx.actions.declare_file(variant_path(ctx, name, "bin/" + program[DefaultInfo].files_to_run.executable.basename))
    go.link(
        go,
        archive = struct(
            data = main.data,
            direct = [struct(transitive = depset([package for package in linked if package.file != main.data.file]))],
            transitive = depset(linked),
            libs = depset([package.file for package in linked]),
            x_defs = main.x_defs,
            cgo_deps = main.cgo_deps,
            cgo_link_inputs = main.cgo_link_inputs,
            _buildinfo_link_inputs = depset([package._imports for package in linked] + [package._package_metadata for package in linked if package._package_metadata]),
        ),
        executable = executable,
        version_file = ctx.version_file,
        info_file = ctx.info_file,
    )
    return executable

def _changed_source(ctx, name, info, srcs, embeds):
    package = info.label.package + "/"
    own_srcs = [srcs.get(file.short_path.removeprefix(package), file) for file in info.srcs]
    own_embeds = []
    replaced = {}
    for file in info.embedsrcs:
        path = file.short_path.removeprefix(package)
        by = [changed for changed in embeds if path == changed or path.startswith(changed + "/")]
        replaced.update({changed: True for changed in by})
        if not by:
            own_embeds.append(file)
    unknown = [path for path, file in srcs.items() if file not in own_srcs] + [path for path in embeds if path not in replaced]
    if unknown:
        fail("%s: %s holds no %s" % (ctx.label, info.label, ", ".join(unknown)))
    fields = {field: getattr(info, field) for field in dir(info) if field not in ("to_json", "to_proto")}
    gc_goopts = list(info.gc_goopts)
    if srcs:
        directory = srcs.values()[0].path.removesuffix("/" + srcs.keys()[0])
        gc_goopts.append("-trimpath=%s=>%s" % (directory, info.label.package))
    fields.update(
        label = ctx.label,
        name = variant_path(ctx, name, info.name),
        srcs = own_srcs,
        embedsrcs = own_embeds + embeds.values(),
        gc_goopts = gc_goopts,
    )
    return GoInfo(**fields)
