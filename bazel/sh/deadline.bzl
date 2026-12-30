"""deadline_test, service_deadline_test, test_tags and their helpers, which bazel/sh/defs.bzl
documents and re-exports.

They are apart from bazel/sh/defs.bzl because bazel-diff hashes each target with the text, not the
loads, of each .bzl file on its instantiation stack: the targets these macros declare then no
longer take the text of defs.bzl's harness, runner and step macros. Their rule class
timed_service_test is in timed_service.bzl, which loads only rules_itest, so the loads here stay
out of the rule class's hash.
"""

load("@rules_itest//:itest.bzl", "service_test", "service_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/go:services.bzl", "SERVICES", "service_data", "service_env", "service_test_tags", "without")
load(":command_result.bzl", "COMMAND_RESULT")
load(":timed_service.bzl", "timed_service_test")

_RUN_ATTRS = ["size", "timeout", "shard_count", "flaky"]
_DEADLINE = "//bazel/sh:deadline.sh"

REQUIRES_DOCKER = "requires-docker"

REQUIRES_USERNS = "requires-userns"

REQUIRES_PTRACE = "requires-ptrace"

NO_REMOTE_EXEC = "no-remote-exec"
_LOCAL_ONLY = [REQUIRES_DOCKER, REQUIRES_USERNS, REQUIRES_PTRACE]
_DOCKER_REFUSED = ["block-network", "local", "no-sandbox"]

def _docker_tags_refusal(tags):
    """Why a requires-docker test may not carry these other tags, or "" where it may."""
    refused = [tag for tag in _DOCKER_REFUSED if tag in tags]
    if refused:
        return "%s runs in the sandbox, in the runner's network namespace, so it takes none of %s" % (REQUIRES_DOCKER, ", ".join(refused))
    return ""

def test_tags(tags, cacheable = False):
    """tags, with external added to a target that reads the network or runs outside the sandbox,
    and no-remote-exec to a requires-docker, requires-userns or requires-ptrace target and to no
    other.

    requires-docker keeps requires-network for the runner's Docker ports and is never made
    external; its loaders are inputs of its key. Other requires-network tests stay external;
    cacheable lifts only the external added for no-sandbox or local.
    """
    tags = without(list(tags or []), [NO_REMOTE_EXEC])
    local_only = [NO_REMOTE_EXEC] if any([tag in tags for tag in _LOCAL_ONLY]) else []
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

def deadline_test(name, src, deadline = None, data = [], args = [], tags = [], timeout = None, size = None, cacheable = False, services = [], command_case = False, **kwargs):
    """An sh_test of src, run under //bazel/sh:deadline.sh when deadline is given.

    With a deadline, deadline.sh runs src (put in data) with args. It bounds setup and cleanup
    and fails naming the deadline when the run passes it. The test is tagged deadline:<seconds>,
    and its timeout is deadline_timeout's. A command case measures the public launcher through
    its exit. A deadline:<seconds> tag inherited from another target is dropped.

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
      size: the test's size; an omitted size keeps Bazel's medium size without widening a deadline's timeout.
      cacheable: opt out of automatic external tagging for this target only.
      services: the servers the target starts for src (bazel/go/services.bzl); none by default.
      command_case: report the whole command as a single timed case.
      **kwargs: passed to sh_test.
    """
    if REQUIRES_DOCKER in (tags or []) and not (kwargs.get("env") or {}).get("LEGION_TEST_IMAGES"):
        fail("%s: a %s test runs with-tools.sh, which loads its images before it; a Go test, a bun_test and a tool_harness_test take images" % (name, REQUIRES_DOCKER))
    if services:
        _deadline_service_test(name, src, deadline, data, args, tags, timeout, size, cacheable, services, command_case, kwargs)
        return
    tags = test_tags([tag for tag in tags or [] if not tag.startswith(_DEADLINE_TAG)], cacheable = cacheable)
    declared_size = "medium" if size == None else size
    if type(data) == "tuple":
        data = list(data)
    if deadline != None:
        if type(data) != "list" or src not in data:
            data = [src] + data
        args = [str(deadline), "$(rootpath %s)" % src] + list(args)
        src = _DEADLINE
        tags = tags + [_DEADLINE_TAG + str(deadline)]
        timeout = deadline_timeout(deadline, timeout, size)
        if command_case:
            env = kwargs.pop("env", {}) or {}
            kwargs["env"] = env | {"LEGION_COMMAND_CASE": "$(rlocationpath %s)" % COMMAND_RESULT}
            data = [COMMAND_RESULT] + data
    elif command_case:
        args = ["$(rlocationpath %s)" % src] + list(args)
        data = [src] + data
        src = COMMAND_RESULT
    sh_test(name = name, srcs = [src], data = data, args = args, tags = tags, timeout = timeout, size = declared_size, **kwargs)

def _deadline_service_test(name, src, deadline, data, args, tags, timeout, size, cacheable, services, command_case, kwargs):
    """Run src as `<name>_run`, leaving `<name>_inner` free for a caller's own executable."""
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
    outer = deadline != None
    service_name = name + "_service" if outer else name
    service_rule = service_test_binary if outer else service_test
    service_attrs = dict(run_attrs, timeout = timeout, size = size, command_case = command_case) if not outer else dict(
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
        tags = ["ci-service-inner"] if outer else public_tags,
        **service_attrs
    )
    if outer:
        service_deadline_test(
            name = name,
            service = ":" + service_name,
            deadline = deadline,
            args = args,
            data = data,
            tags = public_tags,
            timeout = timeout,
            size = size,
            command_case = command_case,
            **run_attrs
        )

def service_deadline_test(name, service, deadline, args, tags, data = [], timeout = None, size = None, command_case = False, **kwargs):
    """Run the service launcher with any outer deadline and report its final status."""
    if deadline != None:
        args = [str(deadline), "$(rootpath %s)" % service] + list(args)
        tags = [tag for tag in tags if not tag.startswith(_DEADLINE_TAG)] + [_DEADLINE_TAG + str(deadline)]
        timeout = deadline_timeout(deadline, timeout, size)
    timed_service_test(
        name = name,
        service = service,
        data = [service] + data,
        args = args,
        tags = tags,
        timeout = timeout,
        size = "medium" if size == None else size,
        deadline_runner = _DEADLINE if deadline != None else None,
        result_runner = COMMAND_RESULT if command_case and deadline != None else None,
        **kwargs
    )

RUN_ATTRS = _RUN_ATTRS

docker_tags_refusal = _docker_tags_refusal
