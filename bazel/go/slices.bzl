"""go_sliced_test: a Go test whose shards run from several test binaries, each of a slice of the package's tests.

The shards of a go_test with `shards` (bazel/go/defs.bzl) run one binary, and Bazel reuses a shard's
result while that binary and its runtime files stay the same. So an edit to one test file reruns
every shard. Here //bazel/go/internal/testslices cuts the package's test files for each slice down to
the slice's tests and what these reach, and each slice is compiled and linked from its own cut files.
An edit changes the cut files of the slices that use what it edits. The other slices compile to the
binary that they were, and the results of their shards are reused.

A test's slice comes from its file's name, so a new test file needs no entry in any list. The cut
reads names alone. Where it leaves out a declaration that a kept one needs, the slice does not
compile, so the build fails and no test is lost. `<name>_slices_test` holds the slices to the
package's test files: each test is in one slice, or in `skip` and in none.

The slices are in families. A slice_family after the first names package-qualified functions in
`needs`, and takes the tests that reach one of them. Its `data` and `env` are for its shards alone, so
a change to them leaves the results of the other families.

The names are those of a go_test with `shards`: `<name>_shard_<n>`, the suite `<name>`, and
`<name>_inner`, the binary of the tests in `skip`, which a go_test_part with `of = <name>` and `shared`
runs. go_cut_test is a part with a binary of its own, for the tests of a build tag.

This macro is apart from bazel/go/defs.bzl because an edit of that file selects every Go test of the
repository in CI.
"""

load("@bazel_skylib//rules:common_settings.bzl", "BuildSettingInfo")
load("@rules_go//go:def.bzl", _go_test_binary = "go_test_binary")
load("@rules_itest//:itest.bzl", "service_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel/go:all_files.bzl", "all_files")
load("//bazel/go:defs.bzl", "anchored")
load("//bazel/go:services.bzl", "SERVICES", "service_data", "service_env", "service_test_tags")
load("//bazel/go:test_pipeline.bzl", "PART_OF", "go_case_cap", "part_names", "part_of")
load("//bazel/go:vet.bzl", "vet_twin")
load("//bazel/sh:defs.bzl", "harness_test", "service_deadline_test", "test_tags")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes")
load("//packages/envoy:test_tags.bzl", "envoy_test_tags")

_WRAPPER = "//bazel/go:wrapper.sh"
_SERVICE_RUN = "//bazel/go:service-test-run.sh"
_WITH_TOOLS = "//bazel/tools:with-tools.sh"

def _go_test_slice_impl(ctx):
    directory = ctx.label.name
    cut = [ctx.actions.declare_file("%s/%s" % (directory, src.basename)) for src in ctx.files.srcs]
    tests = ctx.actions.declare_file(directory + ".tests")
    args = ctx.actions.args()
    args.set_param_file_format("multiline")
    args.use_param_file("%s", use_always = True)
    args.add("-out", cut[0].dirname)
    args.add("-tests", tests)
    if ctx.attr.families:
        args.add("-slice", str(ctx.attr.slice))
        args.add("-seed=" + ctx.attr.seed)
        args.add_all(ctx.attr.families, before_each = "-slices")
    if ctx.attr.tagged:
        args.add("-tagged", ctx.attr.tagged)
    args.add_all(ctx.attr.only, before_each = "-only")
    args.add_all(ctx.attr._tags[BuildSettingInfo].value, before_each = "-tag")
    args.add_all(ctx.attr.skip, before_each = "-skip")
    args.add_all(ctx.files.srcs)
    ctx.actions.run(
        executable = ctx.executable._testslices,
        arguments = [args],
        inputs = ctx.files.srcs,
        outputs = cut + [tests],
        mnemonic = "GoTestSlice",
        progress_message = "Cutting the Go test files of %{label}",
    )
    return [
        DefaultInfo(files = depset(cut)),
        OutputGroupInfo(tests = depset([tests])),
    ]

go_test_slice = rule(
    implementation = _go_test_slice_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = ["_test.go"], mandatory = True, doc = "The package's test files."),
        "families": attr.string_list(doc = "The -slices argument of each family."),
        "only": attr.string_list(doc = "Without families, the tests of the binary."),
        "skip": attr.string_list(doc = "With families, the tests that other targets run."),
        "seed": attr.string(doc = "With families, the word that deals the files to the slices."),
        "slice": attr.int(doc = "With families, the slice, counted from 0 over all of them."),
        "tagged": attr.string(doc = "Without families, a build tag whose own tests the binary holds too."),
        "_tags": attr.label(default = "@rules_go//go/config:tags"),
        "_testslices": attr.label(default = "//bazel/go/internal/testslices", cfg = "exec", executable = True),
    },
    doc = "The package's test files, each cut down to what the tests of one binary need.",
)

def slice_family(slices, needs = [], data = [], env = {}):
    """A family of slices of a go_sliced_test.

    Args:
      slices: the count of its slices.
      needs: package-qualified names, such as testbuild.EnvoyBinary; the family takes each test that
        reaches one of them. The first family has none, and takes every other test.
      data: runtime files of this family's shards alone, beside the test's.
      env: variables of this family's shards alone, beside the test's.

    Returns:
      The family.
    """
    return struct(slices = slices, needs = needs, data = data, env = env)

def go_sliced_test(name, shards, families, srcs, services, deadline, tools, data = [], env = {}, tags = [], skip = [], seed = "", case_caps = None, size = None, **kwargs):
    """A Go test of `shards` shards, run from one test binary for each slice of its tests.

    Args:
      name: the suite of everything made from the test.
      shards: the count of its shards, a multiple of the count of slices.
      families: its slice_family values.
      srcs: the package's test files.
      services: the servers that each shard starts (bazel/go/services.bzl).
      deadline: each shard's hard outer deadline, in whole seconds.
      tools: the names of the tools that each shard runs (bazel/tools/defs.bzl).
      data: runtime files of every shard.
      env: variables of every shard.
      tags: the tags of every shard.
      skip: the tests that go_test_part targets run, from the binary `<name>_inner`.
      seed: the word that deals the test files to the slices. Another word can part long tests
        that share a shard.
      case_caps: the label of the test's case cap fragment.
      size: each shard's size.
      **kwargs: passed to each Go test binary.
    """
    if envoy_test_tags(native.package_name()):
        fail("%s: the Envoy module's test tags do not reach the cut of go_sliced_test" % name)
    if families[0].needs or [family for family in families[1:] if not family.needs]:
        fail("%s: the first family takes the tests that no other takes, so it alone names no needs" % name)
    count = len([None for family in families for _ in range(family.slices)])
    if shards % count:
        fail("%s: %d shards do not divide among %d slices" % (name, shards, count))
    each = shards // count
    all_files()
    vet_twin(name, kwargs | {"srcs": srcs})

    whole_data, whole_env = data, env
    for family in families:
        whole_data = merge_data(whole_data, family.data)
        whole_env = whole_env | family.env
    go_test_slice(
        name = name + "_named",
        testonly = True,
        srcs = srcs,
        only = skip,
        tags = ["manual"],
        visibility = ["//visibility:private"],
    )
    _go_test_binary(
        name = name + "_inner",
        srcs = [":" + name + "_named"],
        data = service_data(services, whole_data),
        env = whole_env,
        tags = ["ci-inner"],
        testonly = True,
        **kwargs
    )

    native.test_suite(name = name, tags = ["manual", PART_OF + name])
    shard_tags = tags + ["go-case-cap", PART_OF + name]
    args = ["-test.paniconexit0"] + (["-test.skip", anchored(skip)] if skip else [])
    names = part_names(name, shards)
    given = ["%d=%s" % (family.slices, ",".join(family.needs)) if family.needs else str(family.slices) for family in families]
    cuts = []
    for family in families:
        for _ in range(family.slices):
            number = len(cuts)
            cut = "%s_slice_%d" % (name, number + 1)
            cuts.append(cut)
            go_test_slice(
                name = cut,
                testonly = True,
                srcs = srcs,
                families = given,
                seed = seed,
                skip = skip,
                slice = number,
                tags = ["manual"],
                visibility = ["//visibility:private"],
            )
            family_data = service_data(services, merge_data(data, family.data))
            family_env = env | family.env
            _go_test_binary(
                name = cut + "_inner",
                srcs = [":" + cut],
                data = family_data,
                env = family_env,
                tags = ["ci-inner"],
                testonly = True,
                **kwargs
            )
            for index in range(each):
                _shard(
                    name = names[number * each + index],
                    inner = cut + "_inner",
                    shard = ["--shard", str(index), str(each)] if each > 1 else [],
                    args = args,
                    data = family_data,
                    env = family_env,
                    tags = shard_tags,
                    services = services,
                    deadline = deadline,
                    tools = tools,
                    case_caps = case_caps,
                    size = size,
                )

    native.filegroup(
        name = name + "_slice_tests",
        testonly = True,
        srcs = [":" + cut for cut in cuts],
        output_group = "tests",
        tags = ["manual"],
        visibility = ["//visibility:private"],
    )
    harness_test(
        name = name + "_slices_test",
        size = "small",
        src = "//bazel/go:test-slices-check.sh",
        args = ["$(rootpaths :%s_slice_tests)" % name, "--", native.package_name()] + skip,
        data = srcs + [":%s_slice_tests" % name],
        tags = ["block-network"],
    )

def go_cut_test(name, of, srcs, args, services, deadline, tools, data = [], env = {}, tags = [], tagged = None, only = [], case_caps = None, size = None, **kwargs):
    """A part of the go_sliced_test `of`, run from a binary of its own that holds the tests it names.

    go_test_part with `of = <name>` and `shared`, and go_tagged_inner with `of = <name>`, take its binary.

    Args:
      name: the public test's name.
      of: the go_sliced_test whose package's tests it runs.
      srcs: the package's test files.
      args: the test's arguments.
      services: the servers that the test starts.
      deadline: the test's hard outer deadline, in whole seconds.
      tools: the names of the tools that the test runs.
      data: its runtime files.
      env: its variables.
      tags: its tags.
      tagged: a build tag of the binary, which then holds each test of a file that needs the tag.
      only: the tests that the binary holds beside these.
      case_caps: the label of its case cap fragment.
      size: its size.
      **kwargs: passed to the Go test binary.
    """
    base = native.existing_rule(of + "_inner")
    go_test_slice(
        name = name + "_cut",
        testonly = True,
        srcs = srcs,
        only = only,
        tagged = tagged,
        tags = ["manual"],
        visibility = ["//visibility:private"],
    )
    own_data = service_data(services, data)
    _go_test_binary(
        name = name + "_inner",
        srcs = [":" + name + "_cut"],
        data = own_data,
        embed = base["embed"],
        env = env,
        gotags = [tagged] if tagged else [],
        tags = ["ci-inner"],
        testonly = True,
        deps = base["deps"],
        **kwargs
    )
    _shard(
        name = name,
        inner = name + "_inner",
        shard = [],
        args = ["-test.paniconexit0"] + args,
        data = own_data,
        env = env,
        tags = tags + ["go-case-cap"] + part_of(of),
        services = services,
        deadline = deadline,
        tools = tools,
        case_caps = case_caps,
        size = size,
    )

def _shard(name, inner, shard, args, data, env, tags, services, deadline, tools, case_caps, size):
    """Declares one public shard, as bazel/go/test_pipeline.bzl declares one of a go_test with services and tools."""
    declared = go_case_cap(name, env, merge_data([":" + inner], data), case_caps)
    given = service_env("go_sliced_test //%s:%s" % (native.package_name(), name), services, declared.env)
    tooled = tool_attributes(tools)
    run_env = {
        "SERVICE_TEST_INNER": "$(rlocationpath %s)" % _WRAPPER,
        "SERVICE_TEST_TOOLS": "$(rlocationpath %s)" % _WITH_TOOLS,
    } | tooled.env
    run_data = merge_data([":" + inner, _WRAPPER, _SERVICE_RUN], declared.data)
    run_data = merge_data(run_data, tooled.data + [_WITH_TOOLS])
    sh_binary(
        name = name + "_run",
        testonly = True,
        srcs = [_SERVICE_RUN],
        data = run_data,
        env = run_env,
        tags = ["ci-service-inner"],
        visibility = ["//visibility:private"],
    )
    public_args = shard + ["$(rootpath :%s)" % inner] + args
    public_data = merge_data(declared.data, run_data)
    shard_env = {"LEGION_GO_TARGET_ARG_COUNT": str(len(args))} if shard else {}
    service_test_binary(
        name = name + "_service",
        testonly = True,
        args = public_args,
        data = public_data,
        env = {key: value for key, value in declared.env.items() if key not in run_env} | shard_env | given,
        services = [SERVICES[service].label for service in services],
        tags = ["ci-service-inner"],
        test = ":" + name + "_run",
    )
    service_deadline_test(
        name = name,
        size = size,
        args = public_args,
        data = public_data,
        deadline = deadline,
        service = ":" + name + "_service",
        tags = service_test_tags(test_tags(tags)),
    )
