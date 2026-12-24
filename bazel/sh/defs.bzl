"""The shell test macros.

harness_test: one shell harness (a *.test.sh) as a test target. The target is named after the
harness's file, with each - and . as _ (check-workflow-files.test.sh is check_workflow_files_test),
in the package of the harness's own directory: its BUILD.bazel, or, for .github/scripts, the file of
.github/scripts/families that holds its script's family. It holds //:bazel_pins in its data, as
every test target does; data holds the scripts and fixtures the harness reads.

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
the tag bazel/images/tags.bzl gives its loader, which its target's env passes it. CI's runner gives it
the rest of the contract (.github/actions/setup-bazel/test-docker.sh): a Docker of its own that
cannot pull and whose containers reach no address outside its own networks, and, for the test and
every process it starts, no route but to that Docker's networks, where every container of the
job's requires-docker tests is, and, on loopback, to TCP ports of the local port range, where
Docker publishes them and where any other loopback listener of that range answers too
(test-docker.sh names them). A Go test (bazel/go/defs.bzl), its service owners and their shared
parts among them, a bun_test (bazel/bun/defs.bzl) and a tool_harness_test (bazel/tools/defs.bzl)
take images; a service owner among them runs in the runner's network namespace too, not under
block-network (bazel/go/services.bzl's service_test_tags). docker_refusal says what such a test
cannot also be.

requires-docker and requires-userns tests run where the CI job itself runs, never on a remote
executor, which has no Docker and gives no unprivileged user namespace: test_tags adds
no-remote-exec to each, so a new one cannot forget it, and to no other test.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_itest//:itest.bzl", "service_test", "service_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/go:services.bzl", "JOB_URLS", "SERVICES", "service_data", "service_env", "service_test_tags", "with_job_urls", "without")
load("//bazel/images:tags.bzl", "BUILT_IMAGE_LOADERS", "BUILT_IMAGE_REPOSITORY", "IMAGE_TAGS", "built_image_tag")

_RUN_ATTRS = ["size", "timeout", "shard_count", "flaky"]

REQUIRES_DOCKER = "requires-docker"

REQUIRES_USERNS = "requires-userns"

NO_REMOTE_EXEC = "no-remote-exec"
_DOCKER_REFUSED = ["block-network", "local", "no-sandbox"]
DOCKER_ENV = ["DOCKER_HOST", "LEGION_TEST_DOCKER_HOST", "LEGION_TEST_NET_CGROUP"]
IMAGE_TAG = "image="

_LOADER_TAGS = IMAGE_TAGS | {loader: built_image_tag(loader) for loader in BUILT_IMAGE_LOADERS}
_LOADER_LABELS = [str(Label(loader)) for loader in _LOADER_TAGS]

def _docker_tags_refusal(tags):
    """Why a requires-docker test may not carry these other tags, or "" where it may."""
    refused = [tag for tag in _DOCKER_REFUSED if tag in tags]
    if refused:
        return "%s runs in the sandbox, in the runner's network namespace, so it takes none of %s" % (REQUIRES_DOCKER, ", ".join(refused))
    return ""

def docker_refusal(tags, images = [], env = {}):
    """Why a test with these tags, images and env may not be declared, or "" where it may.

    A test that starts containers is tagged requires-docker and names each image it starts in
    images, and only such a test reaches Docker; it takes none of block-network, local and
    no-sandbox; each of its images is a registered loader of bazel/images/tags.bzl: a
    digest-pinned OCI pull or a locally built OCI image. No value of its env is the tag of a
    loader its images do not name, since the requires-docker tests of a job share one image
    store. A service owner may be one: it runs under requires-network rather than block-network
    (bazel/go/services.bzl's service_test_tags). images are absolute labels. The macros fail with
    this reason, and bazel/go/testdata/wrapped/contract.bzl holds each refusal to it."""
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
    namespaces gets no-remote-exec back from test_tags."""
    if REQUIRES_DOCKER not in tags:
        return tags
    return without(tags, [REQUIRES_DOCKER, "requires-network", NO_REMOTE_EXEC])

def test_tags(tags, cacheable = False):
    """tags, with external added to a target that reads the network or runs outside the sandbox,
    and no-remote-exec to a requires-docker or requires-userns target and to no other.

    requires-docker keeps requires-network for the runner's Docker ports and is never made
    external; its loaders are inputs of its key. Other requires-network tests stay external;
    cacheable lifts only the external added for no-sandbox or local.
    """
    tags = without(list(tags or []), [NO_REMOTE_EXEC])
    local_only = [NO_REMOTE_EXEC] if REQUIRES_DOCKER in tags or REQUIRES_USERNS in tags else []
    if REQUIRES_DOCKER in tags:
        reason = _docker_tags_refusal(tags)
        if reason:
            fail("tags %r: %s" % (tags, reason))
        return without(tags, ["requires-network"]) + ["requires-network"] + local_only
    if "external" in tags:
        return tags + local_only
    if "requires-network" in tags or (("no-sandbox" in tags or "local" in tags) and not cacheable):
        return tags + ["external"] + local_only
    return tags + local_only

_TIMEOUTS = [("short", 60), ("moderate", 300), ("long", 900), ("eternal", 3600)]
_SIZE_TIMEOUTS = {"small": "short", "medium": "moderate", "large": "long", "enormous": "eternal"}

_DEADLINE_TAG = "deadline:"

def deadline_timeout(deadline, timeout = None, size = None):
    """The Bazel timeout of a test with a hard deadline of `deadline` seconds.

    The category the test gives (its timeout, or else the one its size implies) when its seconds
    cover the deadline, and otherwise the shortest category whose seconds do. A deadline above
    3,600 s takes eternal, whose seconds .bazelrc's --test_timeout raises to cover it.

    Args:
      deadline: the deadline, in whole seconds above 0.
      timeout: the timeout the test gives, if any.
      size: the size the test gives, if any.
    """
    if type(deadline) != "int" or deadline <= 0:
        fail("deadline %r: a deadline is a whole number of seconds above 0" % (deadline,))
    seconds = dict(_TIMEOUTS)
    given = timeout or _SIZE_TIMEOUTS.get(size)
    if given and given not in seconds:
        fail("timeout %r is none of Bazel's categories %s" % (given, ", ".join(seconds.keys())))
    needed = "eternal"
    for category, limit in _TIMEOUTS:
        if limit >= deadline:
            needed = category
            break
    if given and seconds[given] >= seconds[needed]:
        return given
    return needed

def deadline_of(rule):
    """The deadline, in seconds, of a test written earlier in this package with one (its
    native.existing_rule), from its deadline:<seconds> tag; None for a test with none."""
    for tag in rule.get("tags") or []:
        if tag.startswith(_DEADLINE_TAG):
            return int(tag[len(_DEADLINE_TAG):])
    return None

def deadline_test(name, src, deadline = None, data = [], args = [], tags = [], timeout = None, size = None, cacheable = False, services = [], **kwargs):
    """An sh_test of src, run under //bazel/sh:deadline.sh when deadline is given.

    With a deadline, the test's src is deadline.sh, which runs src (put in data) with args,
    setup and cleanup included, and fails naming the deadline when the run passes it. The test is
    tagged deadline:<seconds>, and its timeout is deadline_timeout's. Without one, src is the
    test's src. Either way a deadline:<seconds> tag the test inherited (from a go_test_part's or a
    go_tagged_test's `of`) is dropped, so the tag always names the test's own deadline. Every
    other attribute is the test's own.

    With services, src is `<name>_run` under a service_test that starts and healthchecks the
    servers and gives src their URLs, as harness_test's services do; the deadline then bounds the
    servers' startup and cleanup too, and the public test takes service_test_tags' tags.

    Args:
      name: the test's name.
      src: the label of what the test runs: a script, or a test whose executable runs.
      deadline: the hard outer deadline, in whole seconds; None for none.
      data: the test's data.
      args: src's arguments.
      tags: the test's tags, passed through test_tags on this public test.
      timeout: the test's timeout, if it gives one.
      size: the test's size, if it gives one.
      cacheable: opt out of automatic external tagging for this target only.
      services: the servers the target starts for src (bazel/go/services.bzl); none by default.
      **kwargs: passed to sh_test.
    """
    if REQUIRES_DOCKER in (tags or []) and not (kwargs.get("env") or {}).get("LEGION_TEST_IMAGES"):
        fail("%s: a %s test runs with-tools.sh, which loads its images before it; a Go test, a bun_test and a tool_harness_test take images" % (name, REQUIRES_DOCKER))
    if services:
        _deadline_service_test(name, src, deadline, data, args, tags, timeout, size, cacheable, services, kwargs)
        return
    tags = test_tags([tag for tag in tags or [] if not tag.startswith(_DEADLINE_TAG)], cacheable = cacheable)
    if deadline == None:
        sh_test(name = name, srcs = [src], data = data, args = args, tags = tags, timeout = timeout, size = size, **kwargs)
        return
    if type(data) == "tuple":
        data = list(data)
    if type(data) != "list" or src not in data:
        data = [src] + data
    sh_test(
        name = name,
        srcs = ["//bazel/sh:deadline.sh"],
        data = data,
        args = [str(deadline), "$(rootpath %s)" % src] + list(args),
        tags = tags + [_DEADLINE_TAG + str(deadline)],
        timeout = deadline_timeout(deadline, timeout, size),
        size = size,
        **kwargs
    )

def _deadline_service_test(name, src, deadline, data, args, tags, timeout, size, cacheable, services, kwargs):
    """deadline_test with services: src as `<name>_run`, the test of a service_test, the
    service_test under deadline.sh when a deadline is given (service_deadline_test). The runner is
    named as go_test's service path names its own, so a package's `<name>_inner` stays free."""
    target = "deadline_test //%s:%s" % (native.package_name(), name)
    env = kwargs.pop("env", {})
    given = service_env(target, services, env)
    data = {native.package_relative_label(label): label for label in [src] + service_data(services, list(data))}.values()
    env_inherit = kwargs.pop("env_inherit", [])
    run_attrs = {attr: kwargs.pop(attr) for attr in ["shard_count", "flaky", "visibility", "target_compatible_with"] if attr in kwargs}
    sh_binary(
        name = name + "_run",
        srcs = [src],
        data = data,
        tags = ["ci-service-inner"],
        testonly = True,
        **kwargs
    )
    public_tags = service_test_tags(test_tags([tag for tag in tags or [] if not tag.startswith(_DEADLINE_TAG)], cacheable = cacheable))
    service_name = name + "_service" if deadline != None else name
    service_rule = service_test if deadline == None else service_test_binary
    service_attrs = dict(run_attrs, timeout = timeout, size = size) if deadline == None else dict(
        {key: value for key, value in run_attrs.items() if key not in _RUN_ATTRS},
        testonly = True,
    )
    service_rule(
        name = service_name,
        test = ":" + name + "_run",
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
            timeout = timeout,
            size = size,
            **run_attrs
        )

def job_url_inherit(env_inherit, tags):
    """Only tests that cannot reuse results get the job's service URLs or PATH."""
    return with_job_urls(env_inherit or [], JOB_URLS + ["PATH"]) if "external" in tags else env_inherit or []

def _timed_service_impl(ctx):
    ctx.actions.symlink(output = ctx.outputs.executable, target_file = ctx.executable._deadline)
    service = ctx.attr.service
    env = service[RunEnvironmentInfo]
    runfiles = ctx.runfiles(files = [ctx.executable.service]).merge(service[DefaultInfo].default_runfiles)
    runfiles = runfiles.merge(ctx.attr._deadline[DefaultInfo].default_runfiles)
    return [DefaultInfo(runfiles = runfiles), RunEnvironmentInfo(
        environment = env.environment,
        inherited_environment = env.inherited_environment,
    )]

timed_service_test = rule(
    implementation = _timed_service_impl,
    test = True,
    attrs = {
        "service": attr.label(mandatory = True, executable = True, cfg = "target"),
        "data": attr.label_list(allow_files = True),
        "_deadline": attr.label(default = "//bazel/sh:deadline.sh", executable = True, cfg = "target", allow_single_file = True),
    },
)

def service_deadline_test(name, service, deadline, args, tags, data = [], timeout = None, size = None, **kwargs):
    """Run a service_test and all its startup and cleanup under the hard deadline."""
    timed_service_test(
        name = name,
        service = service,
        data = [service] + data,
        args = [str(deadline), "$(rootpath %s)" % service] + list(args),
        tags = [tag for tag in tags if not tag.startswith(_DEADLINE_TAG)] + [_DEADLINE_TAG + str(deadline)],
        timeout = deadline_timeout(deadline, timeout, size),
        size = size,
        **kwargs
    )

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

def _label_set(labels):
    """labels, each written whole and sorted, so two ways of writing one label compare equal."""
    return sorted([str(native.package_relative_label(label)) for label in labels])

def service_runner_test(name, runner, args, data, env, tags, deadline, services, caller, cacheable = False, inner_tags = [], inner = None, **kwargs):
    """The shell script runner, with args, under a rules_itest service_test that starts services
    (bazel/go/services.bzl): harness_test's service owners, bazel/bun/defs.bzl's bun_test's and
    packages/envoy/scripts/defs.bzl's dispatch_build_test's.

    The `<name>_inner` executable holds the runner and data, with ci-service-inner and inner_tags.
    inner names it instead: owners of this package that run one runner over the same data, each
    with its own args, env, services and run attributes, name one inner, which the first of them
    declares and the rest run. An owner whose runner, data or inner tags differ from the declared
    inner's is refused.
    The service runner passes the arguments and server URLs. With a deadline it is a
    `<name>_service` executable; the timed test is the only test target. The owner runs
    under block-network unless service_test_tags says otherwise.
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
    holder = inner or name + "_inner"
    holder_tags = ["ci-service-inner"] + inner_tags
    declared = native.existing_rule(inner) if inner else None
    if declared == None:
        sh_binary(
            name = holder,
            srcs = [runner],
            data = data,
            tags = holder_tags,
            testonly = True,
            **runner_attrs
        )
    elif [_label_set(declared["srcs"]), _label_set(declared["data"]), sorted(declared["tags"])] != [_label_set([runner]), _label_set(data), sorted(holder_tags)]:
        fail("%s: inner %s, declared earlier in this package, holds another runner, data or tags than this owner gives it" % (caller, inner))
    public_tags = service_test_tags(test_tags(tags, cacheable = cacheable))
    service_name = name + "_service" if deadline != None else name
    service_rule = service_test if deadline == None else service_test_binary
    service_attrs = run_attrs if deadline == None else dict(
        {key: value for key, value in run_attrs.items() if key not in _RUN_ATTRS},
        testonly = True,
    )
    service_rule(
        name = service_name,
        test = ":" + holder,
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
