"""The shell test macros.

harness_test: one shell harness (a *.test.sh) as a test target. The target is named after the
harness's file, with each - and . as _ (check-workflow-files.test.sh is check_workflow_files_test),
in the BUILD.bazel of the package that owns the harness. The root package owns the harnesses
under .github. The target holds //:bazel_pins and the scripts and fixtures the harness reads.

The harness runs through a runner of this package, with the harness itself in data:
- harness.sh, by default: it copies the runfiles tree into real files under $TEST_TMPDIR and runs
  the harness by its own path there, so the harness reads its declared files alone and writes no
  link into the checkout; with parts = <the flag that lists its parts>, it runs each part,
  spread over the target's shard_count shards;
- checkout.sh, with checkout = True, for a harness that reads what no runfiles tree holds (git's
  index of the whole checkout, the node_modules that bun install wrote there): it runs from the
  checkout's root, outside the sandbox, and its data still names every file it reads.
A src that is a label of another package (//bazel/sh:python-unittest.sh) is the target's own src.
With services, harness_test runs `<name>_inner` under a service_test that starts and healthchecks
the servers and supplies their URLs. The public label is that service_test, or a
timed_service_test around `<name>_service` when a deadline is set. The deadline bounds service
startup and cleanup too. The service_test owns the caller's env and the public test forwards args.
service_runner_test builds that wrapping around any shell runner and its args; bazel/bun/defs.bzl's
bun_test builds its service owners with it too.

step_test: a command of a job that cannot run in the sandbox (a browser leg, the docs build, an
image build, the Lean build): its command, from its working directory of the checkout
(checkout.sh), on the runner with the services and tools the job's earlier steps set up. It is
tagged no-sandbox, and its data names every file the command reads, which is what
the tool hashes.

A shell harness that starts containers is a tool_harness_test (bazel/tools/defs.bzl) with its
images, not a harness_test: with-tools.sh loads them before the harness runs.

deadline: each macro here, and those of bazel/go/defs.bzl and bazel/bun/defs.bzl, takes a hard
outer deadline in whole seconds. deadline.sh bounds setup, execution and cleanup, and the public
test carries deadline:<seconds> and the shortest Bazel timeout category that covers it.

requires-docker: the tag of a test that starts containers. It runs in the sandbox, with Bazel's
requires-network, so it shares the runner's network namespace, where Docker answers and publishes
the ports of the containers it starts (a network namespace of the test's own, block-network's,
reaches neither). It names the images it starts in `images`: a digest-pinned pull or a
Bazel-built OCI image, through its registered loader (bazel/images). with-tools.sh loads
those images before the test, and their bytes are inputs of its cache key. It starts each by
the tag bazel/images/tags.bzl gives its loader, which its target's env passes it.
CI starts the test's Docker with bazel/tools/test-docker.sh.
The daemon cannot pull, and its containers can reach only its own networks.
The test and its processes can reach those networks and the local loopback TCP ports
where Docker publishes containers and other listeners can also answer.
A Go test (bazel/go/defs.bzl), its service owners and their shared
parts among them, a bun_test or bun_script_test (bazel/bun/defs.bzl), and a tool_harness_test
(bazel/tools/defs.bzl) take images. A service owner runs in the runner's network namespace,
not under block-network (bazel/go/services.bzl's service_test_tags). docker_refusal says
what such a test cannot also be.

requires-docker, requires-userns and requires-ptrace tests run where the CI job itself runs, never
on a remote executor, which has no Docker, gives no unprivileged user namespace and can refuse
ptrace: test_tags adds no-remote-exec to each, so a new one cannot forget it, and to no other test.

deadline_test, service_deadline_test, test_tags and the deadline and tag helpers are in
deadline.bzl, and the rule class timed_service_test in timed_service.bzl; this file re-exports
them. bazel-diff hashes each target with the text, not the loads, of each .bzl file on its
instantiation stack, and with its rule class's .bzl file and every file that file loads. So the
targets that deadline.bzl's macros declare no longer take this file's text. A target still takes
this file when a macro here declares it (harness_test, service_runner_test, step_test), or through
a dependency whose rule class's file loads it, such as bazel/tools/defs.bzl's go_sdk_tool.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_itest//:itest.bzl", "service_test", "service_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel/go:services.bzl", "JOB_URLS", "SERVICES", "service_data", "service_env", "service_test_tags", "with_job_urls", "without")
load("//bazel/images:tags.bzl", "BUILT_IMAGE_LOADERS", "BUILT_IMAGE_REPOSITORY", "IMAGE_TAGS", "built_image_tag")
load(
    ":deadline.bzl",
    _NO_REMOTE_EXEC = "NO_REMOTE_EXEC",
    _REQUIRES_DOCKER = "REQUIRES_DOCKER",
    _REQUIRES_PTRACE = "REQUIRES_PTRACE",
    _REQUIRES_USERNS = "REQUIRES_USERNS",
    _RUN_ATTRS = "RUN_ATTRS",
    _deadline_of = "deadline_of",
    _deadline_test = "deadline_test",
    _deadline_timeout = "deadline_timeout",
    _docker_tags_refusal = "docker_tags_refusal",
    _service_deadline_test = "service_deadline_test",
    _test_tags = "test_tags",
)
load(":timed_service.bzl", _timed_service_test = "timed_service_test")

REQUIRES_DOCKER = _REQUIRES_DOCKER

REQUIRES_USERNS = _REQUIRES_USERNS

REQUIRES_PTRACE = _REQUIRES_PTRACE

NO_REMOTE_EXEC = _NO_REMOTE_EXEC

test_tags = _test_tags

deadline_timeout = _deadline_timeout

deadline_of = _deadline_of

deadline_test = _deadline_test

service_deadline_test = _service_deadline_test

timed_service_test = _timed_service_test

DOCKER_ENV = ["DOCKER_HOST", "LEGION_TEST_DOCKER_HOST", "LEGION_TEST_NET_CGROUP"]
IMAGE_TAG = "image="

_LOADER_TAGS = IMAGE_TAGS | {loader: built_image_tag(loader) for loader in BUILT_IMAGE_LOADERS}
_LOADER_LABELS = [str(Label(loader)) for loader in _LOADER_TAGS]

def docker_refusal(tags, images = [], env = {}):
    """Why a test with these tags, images and env may not be declared, or "" where it may.

    A test that starts containers is tagged requires-docker and names each image it starts in
    images, and only such a test reaches Docker; it takes none of block-network, local and
    no-sandbox. Each absolute image label names a registered loader in bazel/images/tags.bzl:
    a digest-pinned OCI pull or a locally built OCI image. No environment value names a loader's
    tag unless the test declares that loader, because the Docker tests of one job share an image
    store. A service owner may start containers: its tags allow network access
    (bazel/go/services.bzl's service_test_tags). The macros fail with this reason.
    """
    tags = tags or []
    docker = REQUIRES_DOCKER in tags
    if docker != bool(images):
        return "requires-docker and images go together: a test that starts containers is tagged %s and names each image it starts in images (bazel/images)" % REQUIRES_DOCKER
    if not docker:
        return ""
    refused = _docker_tags_refusal(tags)
    if refused:
        return refused
    loaded = [str(Label(image)) for image in images]
    for image in loaded:
        if image not in _LOADER_LABELS:
            return "images names %s, which is no loader of bazel/images/tags.bzl: a requires-docker test starts only a digest-pinned pull or a registered built image" % image
    for variable, value in sorted((env or {}).items()):
        for loader, tag in _LOADER_TAGS.items():
            if value == tag and str(Label(loader)) not in loaded:
                return "env %s is the tag %s loads, and images do not name %s: every requires-docker test of a job shares one image store, so the test would start an image in none of its inputs" % (variable, loader, loader)
        if value.startswith(BUILT_IMAGE_REPOSITORY) and value not in _LOADER_TAGS.values():
            return "env %s is %s, which has no declared image loader in bazel/images/tags.bzl" % (variable, value)
    return ""

def docker_images_check(target, tags, images, env = {}):
    """Fails target with docker_refusal's reason, where it gives one. images may be relative to
    the calling package."""
    reason = docker_refusal(tags, [str(native.package_relative_label(image)) for image in images], env)
    if reason:
        fail("%s: %s" % (target, reason))

def without_docker(tags):
    """Remove the Docker contract from a part that starts none of its base's images: requires-docker,
    and the requires-network and no-remote-exec it brought (test_tags); a part that still needs user
    namespaces or ptrace gets no-remote-exec back from test_tags."""
    if REQUIRES_DOCKER not in tags:
        return tags
    return without(tags, [REQUIRES_DOCKER, "requires-network", NO_REMOTE_EXEC])

def job_url_inherit(env_inherit, tags):
    """Only tests that cannot reuse results get the job's service URLs or PATH."""
    return with_job_urls(env_inherit or [], JOB_URLS + ["PATH"]) if "external" in tags else env_inherit or []

def harness_test(name, src, data = [], checkout = False, parts = None, deadline_variable = None, deadline = None, args = [], tags = [], cacheable = False, services = [], env = {}, **kwargs):
    """The harness src.

    Args:
      name: the harness's file name, - and . as _, without its .sh.
      src: the harness, a file of this package; or a label of another package, which runs as the
        target's own src.
      data: every file the harness reads or runs.
      checkout: run the checkout's copy of src from the checkout's root (checkout.sh); the
        target must be tagged no-sandbox.
      parts: the flag that makes src list its parts, one a line; each part is one call of src.
      deadline_variable: with parts, the variable each part reads its deadline from
        (harness.sh --deadline).
      deadline: the hard outer deadline of the whole run, in seconds (deadline_test).
      args: the harness's arguments.
      tags: the target's tags.
      cacheable: opt out of automatic external tagging for this target only.
      services: the servers the target starts for the harness (bazel/go/services.bzl); none by
        default.
      env: the harness's environment.
      **kwargs: passed to sh_test.
    """
    if checkout and parts:
        fail("%s: checkout and parts are two runners; a harness takes one" % name)
    if deadline_variable and not parts:
        fail("%s: deadline_variable is a part's, so it takes parts" % name)
    if parts and args:
        fail("%s: a harness run in parts takes no argument but its part" % name)
    if src.startswith("//"):
        if checkout or parts or services:
            fail("%s: checkout, parts and services take src as a file of this package" % name)
        deadline_test(
            name = name,
            src = src,
            deadline = deadline,
            data = data + ["//:bazel_pins"],
            args = args,
            env = env,
            env_inherit = job_url_inherit(kwargs.pop("env_inherit", None), test_tags(tags, cacheable = cacheable)),
            tags = tags,
            cacheable = cacheable,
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
        runner_args = (["--parts", parts] if parts else []) + (["--deadline", deadline_variable] if deadline_variable else []) + [path]
    if not services:
        deadline_test(
            name = name,
            src = runner,
            deadline = deadline,
            data = [src] + data + ["//:bazel_pins"],
            args = runner_args + args,
            env = env,
            env_inherit = job_url_inherit(kwargs.pop("env_inherit", None), test_tags(tags, cacheable = cacheable)),
            tags = tags,
            cacheable = cacheable,
            **kwargs
        )
        return
    service_runner_test(
        name = name,
        runner = runner,
        args = runner_args + args,
        data = [src, runner, "//:bazel_pins"] + data,
        env = env,
        tags = tags,
        deadline = deadline,
        services = services,
        caller = "harness_test //%s:%s" % (package, name),
        cacheable = cacheable,
        **kwargs
    )

def service_runner_test(name, runner, args, data, env, tags, deadline, services, caller, cacheable = False, inner_tags = [], **kwargs):
    """The shell script runner, with args, under a rules_itest service_test that starts services
    (bazel/go/services.bzl): harness_test's service owners, bazel/bun/defs.bzl's bun_test's and
    packages/envoy/scripts/defs.bzl's dispatch_build_test's.

    The `<name>_inner` executable holds the runner and data, with ci-service-inner and inner_tags.
    The service runner passes the arguments and server URLs. With a deadline the public
    test owns the private `<name>_service` launcher's runfiles. The owner runs under
    block-network unless service_test_tags says otherwise.
    test_tags comes first, so a target tagged with an exit keeps its external
    (bazel/go/services.bzl's service_test_tags says why). A requires-docker owner is refused: this
    runner loads no images, which a Go test's service owner does (bazel/go/defs.bzl).
    """
    if REQUIRES_DOCKER in (tags or []):
        fail("%s: a harness_test or bun_test with services runs its runner under service_runner_test, which loads no images, so it takes no %s; a Go test with services takes images (bazel/go/defs.bzl)" % (caller, REQUIRES_DOCKER))
    given = service_env(caller, services, env)
    data = {native.package_relative_label(label): label for label in service_data(services, data + [runner])}.values()
    env_inherit = kwargs.pop("env_inherit", [])
    run_attrs = {attr: kwargs[attr] for attr in _RUN_ATTRS + ["visibility", "target_compatible_with"] if attr in kwargs}
    runner_attrs = {key: value for key, value in kwargs.items() if key not in _RUN_ATTRS}
    sh_binary(
        name = name + "_inner",
        srcs = [runner],
        data = data,
        tags = ["ci-service-inner"] + inner_tags,
        testonly = True,
        **runner_attrs
    )
    public_tags = service_test_tags(test_tags(tags, cacheable = cacheable))
    service_name = name + "_service" if deadline != None else name
    service_rule = service_test if deadline == None else service_test_binary
    service_attrs = run_attrs if deadline == None else dict(
        {key: value for key, value in run_attrs.items() if key not in _RUN_ATTRS},
        testonly = True,
    )
    service_rule(
        name = service_name,
        test = ":" + name + "_inner",
        services = [SERVICES[service].label for service in services],
        env = env | given,
        data = data,
        args = args,
        env_inherit = env_inherit,
        tags = ["ci-service-inner"] if deadline != None else public_tags,
        **service_attrs
    )
    if deadline != None:
        service_deadline_test(
            name = name,
            service = ":" + service_name,
            deadline = deadline,
            args = args,
            data = data,
            tags = public_tags,
            **run_attrs
        )

def step_args(command, directory = "."):
    """checkout.sh's args for a step: command run from directory, each word quoted (step_test)."""
    return ["--in", directory, "--"] + [shell.quote(word) for word in command]

def step_test(name, command, directory = ".", data = [], tags = [], deadline = None, cacheable = False, **kwargs):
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
      deadline: the hard outer deadline of the step, in seconds (deadline_test).
      cacheable: opt out of automatic external tagging for this target only.
      **kwargs: passed to sh_test.
    """
    if "no-sandbox" not in tags:
        fail("%s: a step run in the checkout reads outside its runfiles, so it takes the tag no-sandbox" % name)
    deadline_test(
        name = name,
        src = "//bazel/sh:checkout.sh",
        deadline = deadline,
        data = data + ["//:bazel_pins"],
        args = step_args(command, directory),
        env = kwargs.pop("env", {}),
        env_inherit = job_url_inherit(kwargs.pop("env_inherit", None), test_tags(tags, cacheable = cacheable)),
        tags = tags,
        cacheable = cacheable,
        **kwargs
    )
