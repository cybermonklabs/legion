"""harness_test: one shell harness (a *.test.sh) as a test target (dispatch://INFRA-6699's plan, D8).

The target is named after the harness's file, with each - and . as _ (check-workflow-files.test.sh
is check_workflow_files_test), in the BUILD.bazel of the harness's own directory. It holds
//:bazel_pins in its data, as every test target does (D14); data holds the scripts and fixtures
the harness reads.

The harness runs through a runner of this package, with the harness itself in data:
- harness.sh, by default: it copies the runfiles tree into real files under $TEST_TMPDIR and runs
  the harness by its own path there, so the harness reads its declared files alone and writes no
  link into the checkout; with parts = <the flag that lists its parts>, it runs each part,
  spread over the target's shard_count shards;
- checkout.sh, with checkout = True, for a harness that reads what no runfiles tree holds (git's
  index of the whole checkout, the node_modules that bun install wrote there): it runs from the
  checkout's root, outside the sandbox, and its data still names every file it reads.
A src that is a label of another package (//bazel/sh:python-unittest.sh) is the target's own src.
"""

load("@rules_shell//shell:sh_test.bzl", "sh_test")

def harness_test(name, src, data = [], checkout = False, parts = None, deadline = None, args = [], tags = [], **kwargs):
    """The harness src.

    Args:
      name: the harness's file name, - and . as _, without its .sh.
      src: the harness, a file of this package; or a label of another package, which runs as the
        target's own src.
      data: every file the harness reads or runs.
      checkout: run the checkout's copy of src from the checkout's root (checkout.sh); the
        target must be tagged no-sandbox.
      parts: the flag that makes src list its parts, one a line; each part is one call of src.
      deadline: with parts, the variable each part reads its deadline from (harness.sh --deadline).
      args: the harness's arguments.
      tags: the target's tags.
      **kwargs: passed to sh_test.
    """
    if checkout and parts:
        fail("%s: checkout and parts are two runners; a harness takes one" % name)
    if deadline and not parts:
        fail("%s: deadline is a part's, so it takes parts" % name)
    if parts and args:
        fail("%s: a harness run in parts takes no argument but its part" % name)
    if src.startswith("//"):
        if checkout or parts:
            fail("%s: checkout and parts take src as a file of this package" % name)
        sh_test(
            name = name,
            srcs = [src],
            data = data + ["//:bazel_pins"],
            args = args,
            tags = tags,
            **kwargs
        )
        return
    package = native.package_name()
    path = package + "/" + src if package else src
    if checkout:
        if "no-sandbox" not in tags:
            fail("%s: a harness run in the checkout reads outside its runfiles, so it takes the tag no-sandbox" % name)
        runner = "//bazel/sh:checkout.sh"
        runner_args = [path]
    else:
        runner = "//bazel/sh:harness.sh"
        runner_args = (["--parts", parts] if parts else []) + (["--deadline", deadline] if deadline else []) + [path]
    sh_test(
        name = name,
        srcs = [runner],
        data = [src] + data + ["//:bazel_pins"],
        args = runner_args + args,
        tags = tags,
        **kwargs
    )
