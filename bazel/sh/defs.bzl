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
reaches neither). It names the images it starts in `images` (bazel/images: oci_load targets of
images MODULE.bazel pulls by digest), which with-tools.sh loads into Docker before the test, and
it is cached, since those images are inputs of its key. It starts each by the tag
bazel/images/tags.bzl gives its loader, which its target's env passes it. CI's runner gives it
the rest of the contract (.github/actions/setup-bazel/test-docker.sh): a Docker of its own that
cannot pull and whose containers reach no address outside its own networks, and, for the test and
every process it starts, no route but to that Docker's networks, where every container of the
job's requires-docker tests is, and, on loopback, to TCP ports of the local port range, where
Docker publishes them and where any other loopback listener of that range answers too
(test-docker.sh names them). A Go test (bazel/go/defs.bzl), a bun_test (bazel/bun/defs.bzl) and a
tool_harness_test (bazel/tools/defs.bzl) take images; docker_refusal says what such a test cannot
also be.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_itest//:itest.bzl", "service_test")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/go:services.bzl", "JOB_URLS", "SERVICES", "job_service_urls", "job_services_error", "service_data", "service_env", "service_test_tags", "with_job_urls", "without")
load("//bazel/images:tags.bzl", "IMAGE_TAGS")

# How long and how a test runs, which the service_test takes from the inner test.
_RUN_ATTRS = ["size", "timeout", "shard_count", "flaky"]

# The tag of a test that starts containers (the module docstring), the tags it cannot take beside
# it, and the variables it inherits: DOCKER_HOST where a developer's Docker is not the default, and
# the two CI's runner sets (.github/actions/setup-bazel/test-docker.sh), LEGION_TEST_DOCKER_HOST,
# the address of the Docker it gives such tests, which with-tools.sh makes DOCKER_HOST, and
# LEGION_TEST_NET_CGROUP, the cgroup whose egress the runner closes, which with-tools.sh joins.
# Being inherited, both values are in the test's key; each is the same on every runner of one
# image. IMAGE_TAG + <label> names each image such a test loads, as job-service= names a service
# owner's job services, so a part of it starts the same images (bazel/go/defs.bzl).
REQUIRES_DOCKER = "requires-docker"
_DOCKER_REFUSED = ["block-network", "local", "no-sandbox"]
DOCKER_ENV = ["DOCKER_HOST", "LEGION_TEST_DOCKER_HOST", "LEGION_TEST_NET_CGROUP"]
IMAGE_TAG = "image="

def _docker_tags_refusal(tags):
    """Why a requires-docker test may not carry these other tags, or "" where it may."""
    refused = [tag for tag in _DOCKER_REFUSED if tag in tags]
    if refused:
        return "%s runs in the sandbox, in the runner's network namespace, so it takes none of %s" % (REQUIRES_DOCKER, ", ".join(refused))
    return ""

def docker_refusal(tags, images = [], services = [], env = {}):
    """Why a test with these tags, images, services and env may not be declared, or "" where it may.

    A test that starts containers is tagged requires-docker and names each image it starts in
    images, and only such a test reaches Docker; it takes none of block-network, local and
    no-sandbox; it is no service owner, which runs under block-network, in a network namespace of
    its own, where Docker and the ports it publishes do not answer; each of its images is a loader
    of bazel/images/tags.bzl, which ties the loader to an oci.pull and the tag of its
    .github/ci-images.yaml row; and no value of its env is the tag of a loader its images do not
    name, since the requires-docker tests of a job share one image store. images are absolute
    labels. The macros fail with this reason, and bazel/go/testdata/wrapped/contract.bzl holds each
    refusal to it."""
    tags = tags or []
    docker = REQUIRES_DOCKER in tags
    if docker and services:
        return "a service owner runs under block-network, in a network namespace of its own, where Docker and the ports it publishes do not answer, so it takes no %s" % REQUIRES_DOCKER
    if docker != bool(images):
        return "requires-docker and images go together: a test that starts containers is tagged %s and names each image it starts in images (bazel/images)" % REQUIRES_DOCKER
    if not docker:
        return ""
    refused = _docker_tags_refusal(tags)
    if refused:
        return refused
    loaders = [str(Label(loader)) for loader in IMAGE_TAGS]
    loaded = [str(Label(image)) for image in images]
    for image in loaded:
        if image not in loaders:
            return "images names %s, which is no loader of bazel/images/tags.bzl: a requires-docker test starts only an image that table ties to an oci.pull and the tag of its .github/ci-images.yaml row" % image
    for variable, value in sorted((env or {}).items()):
        for loader, tag in IMAGE_TAGS.items():
            if value == tag and str(Label(loader)) not in loaded:
                return "env %s is the tag %s loads, and images do not name %s: every requires-docker test of a job shares one image store, so the test would start an image in none of its inputs" % (variable, loader, loader)
    return ""

def docker_images_check(target, tags, images, services = [], env = {}):
    """Fails target with docker_refusal's reason, where it gives one. images may be relative to
    the calling package."""
    reason = docker_refusal(tags, [str(native.package_relative_label(image)) for image in images], services, env)
    if reason:
        fail("%s: %s" % (target, reason))

def without_docker(tags):
    """The tags of a part that starts none of its base's images (bazel/go/defs.bzl): without
    requires-docker, and without the requires-network that tag brought (test_tags), which would
    make the part external."""
    if REQUIRES_DOCKER not in tags:
        return tags
    return without(tags, [REQUIRES_DOCKER, "requires-network"])

def test_tags(tags, cacheable = False):
    """tags, with external added to a target that reads the network or runs outside the sandbox.

    requires-docker becomes requires-network and is never made external: the images it starts are
    inputs of its key, and CI's runner closes every other route (the module docstring). Any other
    requires-network always remains external: the network is not a keyed input. cacheable lifts
    only the external added for no-sandbox or local, not an explicitly supplied external tag.
    """
    tags = list(tags or [])
    if REQUIRES_DOCKER in tags:
        reason = _docker_tags_refusal(tags)
        if reason:
            fail("tags %r: %s" % (tags, reason))
        return without(tags, ["requires-network"]) + ["requires-network"]
    if "external" in tags:
        return tags
    if "requires-network" in tags or (("no-sandbox" in tags or "local" in tags) and not cacheable):
        return tags + ["external"]
    return tags

# The values that change on every run of a CI leg (.github/scripts/ci-leg.sh): the tested commit,
# the change base and the registry check's range. A test whose environment (env or env_inherit)
# names one holds it in its action key, so no run could reuse another run's result.
RUN_VALUES = ["GITHUB_SHA", "LEGION_BASE_SHA", "REGISTRY_BASE_SHA", "REGISTRY_HEAD_SHA"]

# The variable that names the leg's change-range file, through which a test reads the base and the
# tested commit when it runs (bazel/sh/checkout.sh, tools/moves/registry), outside its action key.
CHANGE_RANGE_FILE = "LEGION_CHANGE_RANGE_FILE"

def change_range_error(target, env_inherit, env, tags):
    """Why the target's environment cannot load, or None.

    A test may not name a run value of RUN_VALUES in its environment: it reads them from the file
    CHANGE_RANGE_FILE names. A test that names that file stays external: the file is no declared
    input, so the base and the tested commit are in no action key, and a cached result would be
    served across every base and range.

    Args:
      target: the target, as its macro names it in a refusal.
      env_inherit: the test's env_inherit.
      env: the test's env.
      tags: the public test's final tags (test_tags', and service_test_tags' for a service test).
    """
    names = list(env_inherit or []) + list((env or {}).keys())
    named = [name for name in RUN_VALUES if name in names]
    if named:
        return ("%s: its environment names %s, which change on every CI run, so its action key would too and no run could reuse " +
                "another's result: inherit %s and read them from that file when the test runs (bazel/sh/checkout.sh does it " +
                "for a step or a harness in the checkout)") % (target, ", ".join(named), CHANGE_RANGE_FILE)
    if CHANGE_RANGE_FILE in names and "external" not in tags:
        return ("%s: it reads the change range from the file %s names, which no target declares, so neither the base nor " +
                "the tested commit is in its action key, and a cached result would be served across every base and range: " +
                "it stays external (no cacheable = True) until it declares as data the base's bytes it compares (a " +
                "change_base repository, bazel/change_base.bzl) and, where it judges a merged range commit by commit, that " +
                "range's history") % (target, CHANGE_RANGE_FILE)
    return None

# Bazel's four timeout categories with their seconds (--test_timeout's defaults), shortest first,
# and the category each size implies when a test gives no timeout.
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

def deadline_test(name, src, deadline = None, data = [], args = [], tags = [], timeout = None, size = None, cacheable = False, services = [], job_services = [], **kwargs):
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
      job_services: services of bazel/go/services.bzl whose servers the job runs and src also
        reads, as go_test's: their URLs are inherited, and the target stays external.
      **kwargs: passed to sh_test.
    """
    if REQUIRES_DOCKER in (tags or []) and not (kwargs.get("env") or {}).get("LEGION_TEST_IMAGES"):
        fail("%s: a %s test runs with-tools.sh, which loads its images before it; a Go test, a bun_test and a tool_harness_test take images" % (name, REQUIRES_DOCKER))
    if services or job_services:
        _deadline_service_test(name, src, deadline, data, args, tags, timeout, size, cacheable, services, job_services, kwargs)
        return
    tags = test_tags([tag for tag in tags or [] if not tag.startswith(_DEADLINE_TAG)], cacheable = cacheable)
    error = change_range_error("deadline_test //%s:%s" % (native.package_name(), name), kwargs.get("env_inherit"), kwargs.get("env"), tags)
    if error:
        fail(error)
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

def _deadline_service_test(name, src, deadline, data, args, tags, timeout, size, cacheable, services, job_services, kwargs):
    """deadline_test with services: src as `<name>_run`, the test of a service_test, the
    service_test under deadline.sh when a deadline is given (service_deadline_test). The runner is
    named as go_test's service path names its own, so a package's `<name>_inner` stays free."""
    target = "deadline_test //%s:%s" % (native.package_name(), name)
    error = job_services_error(target, services, job_services)
    if error:
        fail(error)
    env = kwargs.pop("env", {})
    given = service_env(target, services, env)
    service_env(target, job_services, env)
    data = {native.package_relative_label(label): label for label in [src] + service_data(services, list(data))}.values()
    env_inherit = with_job_urls(kwargs.pop("env_inherit", []), job_service_urls(job_services))
    run_attrs = {attr: kwargs.pop(attr) for attr in ["shard_count", "flaky", "visibility", "target_compatible_with"] if attr in kwargs}
    sh_test(
        name = name + "_run",
        srcs = [src],
        data = data,
        tags = ["manual", "ci-service-inner"],
        **kwargs
    )
    # test_tags first: a target tagged with a sandbox exit stays external unless it is cacheable,
    # and service_test_tags then drops only the exits (bazel/go/services.bzl says why).
    public_tags = service_test_tags(test_tags([tag for tag in tags or [] if not tag.startswith(_DEADLINE_TAG)], cacheable = cacheable), job_services)
    error = change_range_error(target, env_inherit, env, public_tags)
    if error:
        fail(error)
    service_name = name + "_service" if deadline != None else name
    service_test(
        name = service_name,
        test = ":" + name + "_run",
        services = [SERVICES[service].label for service in services],
        env = env | given,
        data = data,
        args = args,
        env_inherit = env_inherit,
        tags = ["manual", "ci-service-inner"] if deadline != None else public_tags,
        timeout = None if deadline != None else timeout,
        size = None if deadline != None else size,
        **run_attrs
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
    """External tests alone inherit the job's service URLs."""
    return with_job_urls(env_inherit or [], JOB_URLS) if "external" in tags else env_inherit or []

def _timed_service_impl(ctx):
    ctx.actions.symlink(output = ctx.outputs.executable, target_file = ctx.executable._deadline)
    service = ctx.attr.service
    env = service[RunEnvironmentInfo]

    # The test takes its service's environment under its own tags, which service_deadline_test and
    # a direct caller set, so no check of a macro saw the two together.
    error = change_range_error("timed_service_test " + str(ctx.label), env.inherited_environment, env.environment, ctx.attr.tags)
    if error:
        fail(error)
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

def service_runner_test(name, runner, args, data, env, tags, deadline, services, caller, cacheable = False, inner_tags = [], **kwargs):
    """The shell script runner, with args, under a rules_itest service_test that starts services
    (bazel/go/services.bzl): harness_test's service owners and bazel/bun/defs.bzl's bun_test's.

    The manual `<name>_inner` sh_test, tagged ci-service-inner and inner_tags (a tag a graph check
    reads off every test whose src is runner), holds the runner and data. The
    service_test (with a deadline, the manual `<name>_service`, which the public timed_service_test
    `<name>` bounds) carries args, env with each server's URL beside it (service_env, whose refusal
    names caller), the run attributes and the public tags: the owner runs in the sandbox under
    block-network, without the sandbox exits, but for the one exception service_test_tags names.
    test_tags comes first, so a target tagged with an exit keeps its external
    (bazel/go/services.bzl's service_test_tags says why). A requires-docker owner is refused
    (docker_images_check): block-network's namespace of its own cannot reach Docker.
    """
    docker_images_check(caller, tags, [], services)
    given = service_env(caller, services, env)
    data = {native.package_relative_label(label): label for label in service_data(services, data + [runner])}.values()
    env_inherit = kwargs.pop("env_inherit", [])
    sh_test(
        name = name + "_inner",
        srcs = [runner],
        data = data,
        tags = ["manual", "ci-service-inner"] + inner_tags,
        **kwargs
    )
    public_tags = service_test_tags(test_tags(tags, cacheable = cacheable), [])
    error = change_range_error(caller, env_inherit, env, public_tags)
    if error:
        fail(error)
    run_attrs = {attr: kwargs[attr] for attr in _RUN_ATTRS + ["visibility", "target_compatible_with"] if attr in kwargs}
    service_name = name + "_service" if deadline != None else name
    service_test(
        name = service_name,
        test = ":" + name + "_inner",
        services = [SERVICES[service].label for service in services],
        env = env | given,
        data = data,
        args = args,
        env_inherit = env_inherit,
        tags = ["manual", "ci-service-inner"] if deadline != None else public_tags,
        **run_attrs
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
        args = ["--in", directory, "--"] + [shell.quote(word) for word in command],
        env = kwargs.pop("env", {}),
        env_inherit = job_url_inherit(kwargs.pop("env_inherit", None), test_tags(tags, cacheable = cacheable)),
        tags = tags,
        cacheable = cacheable,
        **kwargs
    )
