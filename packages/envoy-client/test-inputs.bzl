load("//bazel/bun:defs.bzl", "API_GENERATED", "bun_test")

def _test_inputs_impl(ctx):
    files = {file.short_path: file for file in ctx.files.candidates + ctx.files.roots}
    reads = {}
    for entry in ctx.attr.reads:
        paths = entry[DefaultInfo].files.to_list()
        for file in paths:
            files[file.short_path] = file
        for reader in ctx.attr.reads[entry].split(" "):
            key = ctx.label.package + "/" + reader
            reads[key] = reads.get(key, []) + [file.short_path for file in paths]
    out = ctx.actions.declare_directory(ctx.label.name)
    spec = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(spec, json.encode({
        "files": {name: file.path for name, file in files.items()},
        "generated": [file.path for file in ctx.files.generated],
        "out": out.path,
        "packagePath": ctx.label.package,
        "reads": reads,
        "roots": [file.short_path for file in ctx.files.roots],
    }))
    ctx.actions.run(
        executable = ctx.file._bun,
        arguments = [ctx.file._walker.path, spec.path],
        inputs = depset([spec, ctx.file._walker] + files.values() + ctx.files.generated),
        outputs = [out],
        env = {"BUN_RUNTIME_TRANSPILER_CACHE_PATH": "0", "DO_NOT_TRACK": "1"},
        mnemonic = "EnvoyClientTestInputs",
    )
    return [DefaultInfo(files = depset([out]))]

_test_inputs = rule(
    implementation = _test_inputs_impl,
    attrs = {
        "candidates": attr.label_list(allow_files = True),
        "generated": attr.label_list(),
        "reads": attr.label_keyed_string_dict(allow_files = True),
        "roots": attr.label_list(allow_files = True),
        "_bun": attr.label(default = "@bun//:bun", cfg = "exec", allow_single_file = True),
        "_walker": attr.label(default = "//packages/envoy-client:scripts/test-inputs.ts", allow_single_file = True),
    },
)

def envoy_bun_test(name, srcs, candidates, reads, api = False, **kwargs):
    inputs = name + "_inputs"
    _test_inputs(
        name = inputs,
        candidates = candidates + ["package.json"],
        generated = [API_GENERATED] if api else [],
        reads = reads,
        roots = srcs,
        testonly = True,
    )
    bun_test(name = name, srcs = srcs, overlay = ":" + inputs, **kwargs)

def envoy_bun_test_shares(name, srcs, candidates, reads, shares, share_env, env = {}, tests = [], tags = [], **kwargs):
    """Plays one long test in shares, each a target of its own that no wildcard runs.

    A share is short enough for a small target, and the test_suite called name plays them all.

    Args:
      name: the test_suite. The target of a share is <name>_<number>.
      srcs: the test files. They play all rows whose place in the file belongs to their share.
      candidates: envoy_bun_test's.
      reads: envoy_bun_test's.
      shares: how many targets.
      share_env: the variable that names a target's share to the test, as <number>/<shares>.
      env: bun_test's, the same for every share.
      tests: other targets that the test_suite plays too.
      tags: bun_test's, beside manual.
      **kwargs: bun_test's, the same for every share.
    """
    inputs = name + "_inputs"
    _test_inputs(
        name = inputs,
        candidates = candidates + ["package.json"],
        reads = reads,
        roots = srcs,
        testonly = True,
    )
    for share in range(1, shares + 1):
        bun_test(
            name = "%s_%d" % (name, share),
            srcs = srcs,
            env = env | {share_env: "%d/%d" % (share, shares)},
            overlay = ":" + inputs,
            tags = tags + ["manual"],
            **kwargs
        )
    native.test_suite(
        name = name,
        tags = ["manual"],
        tests = [":%s_%d" % (name, share) for share in range(1, shares + 1)] + tests,
    )

def envoy_bun_test_parts(name, bun_args, parts, **kwargs):
    """Divides the rows of one envoy_bun_test among targets, so that each row runs in exactly one.

    A row runs in the first part whose pattern its title starts with, and in the target called
    name when no part takes it, so a new or renamed row always runs.

    Args:
      name: the target of the rows that no part takes. A part's target is <name>_<part>.
      bun_args: envoy_bun_test's, without -t.
      parts: (part, pattern) pairs, in order. A pattern is a regular expression for the start of a
        row's title: its describes' titles, then its own, joined by spaces. Bun looks for a -t
        expression anywhere in that title, so the macro adds the ^. Alternatives that make up a
        whole pattern go in parentheses, or the ^ binds the first one alone. The macro puts the
        pattern in double quotes, because Bazel splits a test's args at their spaces; a $ is
        written $$.
      **kwargs: envoy_bun_test's, the same for every target.
    """
    taken = ""
    for part, pattern in parts:
        envoy_bun_test(
            name = "%s_%s" % (name, part),
            bun_args = bun_args + ["-t", "\"^%s%s\"" % (taken, pattern)],
            **kwargs
        )
        taken += "(?!%s)" % pattern
    envoy_bun_test(name = name, bun_args = bun_args + ["-t", "\"^%s\"" % taken], **kwargs)
