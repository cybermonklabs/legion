"""The shell test macros.

harness_test: one shell harness (a *.test.sh) as a test target. The target is named after the
harness's file, with each - and . as _ (check-workflow-files.test.sh is check_workflow_files_test),
in the BUILD.bazel of the harness's own directory. It holds //:bazel_pins in its data, as every test
target does; data holds the scripts and fixtures the harness reads.

The harness runs through a runner of this package, with the harness itself in data:
- harness.sh, by default: it copies the runfiles tree into real files under $TEST_TMPDIR and runs
  the harness by its own path there, so the harness reads its declared files alone and writes no
  link into the checkout; with parts = <the flag that lists its parts>, it runs each part,
  spread over the target's shard_count shards;
- checkout.sh, with checkout = True, for a harness that reads what no runfiles tree holds (git's
  index of the whole checkout, the node_modules that bun install wrote there): it runs from the
  checkout's root, outside the sandbox, and its data still names every file it reads.
A src that is a label of another package (//bazel/sh:python-unittest.sh) is the target's own src.

step_test: a command of a job that cannot run in the sandbox (a browser leg, the docs build, an
image build, the Lean build): its command, from its working directory of the checkout
(checkout.sh), on the runner with the services and tools the job's earlier steps set up. It is
tagged no-sandbox, and its data names every file the command reads, which is what
the tool hashes.

harness_test and step_test take tools = names of bazel/tools/defs.bzl's TOOLS: a target that names
tools is a with_tools_test of its name, which runs the sh_test `<name>_inner` with them, as the Go
macros do (bazel/tools/defs.bzl).

job_steps_test: //.github/ci/jobs:<job>_steps, the files a job's own steps read: the local
actions it uses, the scripts its steps run and the files those read in turn, each in data.
job-steps.sh checks each of them: an action parses and names files that exist, a shell script
passes bash -n, a Python script compiles.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/sh:tags.bzl", "test_tags")
load("//bazel/tools:defs.bzl", "INNER_TAGS", "RUN_ATTRS", "with_tools_test")

def _sh_test(name, srcs, data, args, tags, cacheable, tools, kwargs):
    """The sh_test name. Where tools names any, name is the with_tools_test that runs the sh_test
    `<name>_inner` with them: the wrapper takes the tags, the args and the run attributes of
    kwargs, and data, which its env and args may name; `<name>_inner` holds everything, keeps the
    run attributes too, and is tagged INNER_TAGS."""
    if not tools:
        sh_test(name = name, srcs = srcs, data = data, args = args, tags = test_tags(tags, cacheable = cacheable), **kwargs)
        return
    inner = name + "_inner"
    sh_test(name = inner, srcs = srcs, data = data, args = args, tags = INNER_TAGS, **kwargs)
    with_tools_test(
        name = name,
        test = ":" + inner,
        tools = tools,
        data = data,
        args = args,
        tags = tags,
        cacheable = cacheable,
        **{attr: kwargs[attr] for attr in RUN_ATTRS if attr in kwargs}
    )

def harness_test(name, src, data = [], checkout = False, parts = None, deadline = None, args = [], tags = [], cacheable = False, tools = [], **kwargs):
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
      cacheable: opt out of automatic external tagging for this target only.
      tools: the names of bazel/tools/defs.bzl's TOOLS the harness runs.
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
        _sh_test(name, [src], data + ["//:bazel_pins"], args, tags, cacheable, tools, kwargs)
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
    _sh_test(name, [runner], [src] + data + ["//:bazel_pins"], runner_args + args, tags, cacheable, tools, kwargs)

def step_test(name, command, directory = ".", data = [], tags = [], cacheable = False, tools = [], **kwargs):
    """A job's step, run from the checkout outside the sandbox.

    Args:
      name: what the step runs, in snake_case.
      command: the step's command and its arguments, run with directory as its working
        directory; checkout.sh's ${NAME} and @<path> arguments stand for a variable the unit passes
        and for the words of a file. Each word reaches checkout.sh as written: Bazel splits a
        test's args at their spaces as a Bourne shell does, so the macro quotes each word (a
        `bash -c` script is one word with spaces, which unquoted ran its first word alone, the
        next as its $0).
      directory: the step's working-directory, from the root.
      data: every file the command reads or runs.
      tags: the target's tags; no-sandbox among them.
      cacheable: opt out of automatic external tagging for this target only.
      tools: the names of bazel/tools/defs.bzl's TOOLS the command runs.
      **kwargs: passed to sh_test.
    """
    if "no-sandbox" not in tags:
        fail("%s: a step run in the checkout reads outside its runfiles, so it takes the tag no-sandbox" % name)
    _sh_test(
        name,
        ["//bazel/sh:checkout.sh"],
        data + ["//:bazel_pins"],
        ["--in", directory, "--"] + [shell.quote(word) for word in command],
        tags,
        cacheable,
        tools,
        kwargs,
    )

def job_steps_test(name, data, **kwargs):
    """//.github/ci/jobs:<job>_steps: the step files of the job of ci.yaml named <job>.

    Args:
      name: <ci.yaml job id>_steps, the id as ci.yaml writes it.
      data: each local action the job's steps use (its filegroup of what it reads), each script
        the steps run, and each file those read in turn.
      **kwargs: passed to sh_test.
    """
    sh_test(
        name = name,
        srcs = ["//bazel/sh:job-steps.sh"],
        data = data + ["//:bazel_pins"],
        **kwargs
    )
