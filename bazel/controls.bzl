"""Build and test the live proofs' control patches.

go_control_test: one control patch of a driver, applied to a copy of the Go package it mutates and
compiled, with no run. A driver's control mutates a private copy of the tree and builds it before
it runs the mutant, so a patch that no longer applies, or a mutant that no longer compiles, ends the
driver's run at that control, after every step before it ran. This test makes the same apply and
compile in the build graph, so a merge group whose change touches the patch, its driver, the
package or anything the package's compile reads runs it, and fails, naming the control.

The patch applies to a copy of the package's sources and embedded files, each at its path from the
repository root, with `patch --batch --forward --fuzz=0 -p1`: no fuzz, as each driver applies its
controls, and no reversal of a patch the package already holds. A patch that names a file the
package does not hold, or that adds or removes a file, fails. The copy then compiles as the package
does: the library's own GoInfo with the copied files in place of its own, against the archives of
its dependencies that the graph already holds, so a run compiles the mutated package alone, not the
binary the driver links.

go_control_run_test: link a patched library into a test and its data binaries in a separate
configuration, then require the named test to run and fail with its expected assertion.

data_control_test: one control patch applied to a copy of the data file it mutates. The build fails
where the patch no longer applies; the test only reports that it applied. It gives its patch as
ControlPatchInfo too.

control_binary: link a patched library into a program, for a test that runs the program both ways.

ts_control_test: one TypeScript control, its patch applied in a bun_script_test's copy of the tree
and the mutant type-checked.

control_inventory_test: every patch under the control directories has one control test that
applies it, or a reason it has none. A test counts for the patch its apply step reads, which each
control rule gives as ControlPatchInfo, not for a patch its runfiles merely hold.

control_run_inventory_test: every patch under the control directories has a go_control_run_test
that runs its mutant; an apply or compile test alone does not count.

The rule classes are in bazel/control_rules.bzl, which loads only what they run. bazel-diff hashes
each control with control_rules.bzl and the files it loads, and with the text, not the loads, of
each macro file on its instantiation stack: this file for the go_control_test, go_control_run_test
and control_must_fail_test that it declares. So bazel/go/services.bzl and bazel/sh/defs.bzl, which
only these macros load, stay out of each control's own hash.
"""

load(
    "//bazel:control_rules.bzl",
    "ControlPatchInfo",
    _control_inventory_test = "control_inventory_test",
    _control_must_fail_test = "control_must_fail_test_rule",
    _control_run_inventory_test = "control_run_inventory_test",
    _data_control_test = "data_control_test",
    _go_control_run = "go_control_run_rule",
    _go_control_run_test = "go_control_run_test_rule",
    _go_control_test = "go_control_test_rule",
)
load("//bazel/go:services.bzl", "SERVICES", "external_job_env_inherit", "service_env", "service_test_tags")
load("//bazel/sh:defs.bzl", "deadline_timeout", "test_tags")

data_control_test = _data_control_test

control_inventory_test = _control_inventory_test

control_run_inventory_test = _control_run_inventory_test

def go_control_test(name, library, patch, driver, size = "small", **kwargs):
    """The build check `name` of the control patch `patch` of `driver` on `library`.

    Small, since its run prints one line, and visible to //scripts:e2e_control_patches, which holds
    every control patch to one such check."""
    _go_control_test(
        name = name,
        library = library,
        patch = patch,
        driver = driver,
        data = ["//:bazel_pins"],
        size = size,
        visibility = ["//scripts:__pkg__"],
        **kwargs
    )

def go_control_run_test(name, library, patch, test, filter, message, test_args = None, run_line = None, data_override = None, data_override_env = "", tags = [], services = [], env = {}, env_inherit = [], deadline = None, size = None, timeout = None, cacheable = False, inner = False, **kwargs):
    """Run the named test against the mutant, accepting only its named failure.

    test is a go_test, a go_test_binary that no test run starts alone, an sh_test or a service test.

    message is the failure's line, or a list of lines the failing run must print each of. The test
    is visible to //scripts, whose control_run_inventory_test holds each patch to such a test."""
    messages = [message] if type(message) == "string" else message
    if not filter or not messages or not all(messages) or any(["\n" in line for line in messages]):
        fail("%s: filter and each message line must not be empty, and a message line holds no newline" % name)
    message = "\n".join(messages)
    if bool(data_override) != bool(data_override_env):
        fail("%s: set data_override and data_override_env together" % name)
    if data_override_env and (data_override_env[0].isdigit() or any([not c.isalnum() and c != "_" for c in data_override_env.elems()])):
        fail("%s: invalid data_override_env name" % name)
    if test_args == None:
        parts = filter.split("/")
        for part in parts:
            if not part or any([not c.isalnum() and c not in "_-" for c in part.elems()]):
                fail("%s: give exact test_args for a filter with non-identifier characters" % name)
        test_args = ["-test.run=" + "/".join(["^" + part + "$" for part in parts]), "-test.v", "-test.count=1"]
    if run_line == None:
        run_line = "=== RUN   " + filter
    test = native.package_relative_label(test)
    library = native.package_relative_label(library) if library else None
    if library == None and not data_override:
        fail("%s: name the library that the control patch mutates" % name)
    if library and library.workspace_name:
        fail("%s: a control can only patch a library in the main repository" % name)
    normalized_tags = test_tags(tags, cacheable = cacheable)
    service_labels = []
    if services:
        env = env | service_env(str(test), services, env)
        normalized_tags = service_test_tags(normalized_tags)
        service_labels = [str(Label(SERVICES[service].label)) for service in services]
    elif "no-test-services" not in tags:
        if "external" in normalized_tags:
            env_inherit = external_job_env_inherit(env_inherit or [], env)
        else:
            env_inherit = [key for key in env_inherit or [] if key not in env]
    if deadline != None:
        normalized_tags = normalized_tags + ["deadline:" + str(deadline)]
        timeout = deadline_timeout(deadline, timeout, size)
    runner = _go_control_run_test
    budget = {"size": size, "timeout": timeout}
    kwargs.setdefault("visibility", ["//scripts:__pkg__"])
    if inner:
        runner = _go_control_run
        if "manual" not in normalized_tags:
            normalized_tags = normalized_tags + ["manual"]
        budget = {"control_size": size, "control_timeout": timeout, "testonly": True}
    runner(
        name = name,
        library = "//%s:%s" % (library.package, library.name) if library else "",
        patch = patch,
        patch_label = str(native.package_relative_label(patch)),
        test = test,
        test_args = test_args,
        run_line = run_line,
        message = message,
        data_override = data_override,
        data_override_env = data_override_env,
        tags = normalized_tags,
        service_labels = service_labels,
        expected_env = env,
        expected_env_inherit = env_inherit,
        **(budget | kwargs)
    )

_LIBRARY_SETTING = "//bazel/control:library"
_PATCH_SETTING = "//bazel/control:patch"

def _mutant_binary_transition_impl(_settings, attr):
    return {_LIBRARY_SETTING: attr.library, _PATCH_SETTING: attr.patch_label}

_mutant_binary_transition = transition(
    implementation = _mutant_binary_transition_impl,
    inputs = [],
    outputs = [_LIBRARY_SETTING, _PATCH_SETTING],
)

def _control_binary_impl(ctx):
    target = ctx.attr.binary
    binary = (target[0] if type(target) == "list" else target)[DefaultInfo]
    out = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = out, target_file = binary.files_to_run.executable, is_executable = True)
    return [
        # Every transitioned Go binary uses the same executable runfile path as the stock
        # binary. Export the uniquely named alias so they can share a test's runfiles.
        DefaultInfo(executable = out, files = depset([out]), runfiles = ctx.runfiles(files = [out])),
        ControlPatchInfo(patch = ctx.file.patch),
    ]

_control_binary = rule(
    implementation = _control_binary_impl,
    attrs = {
        "binary": attr.label(mandatory = True, cfg = _mutant_binary_transition),
        "library": attr.string(mandatory = True),
        "patch": attr.label(mandatory = True, allow_single_file = [".patch"]),
        "patch_label": attr.string(mandatory = True),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    },
    executable = True,
)

def control_binary(name, binary, library, patch, **kwargs):
    """The go_binary `binary`, linked with `patch` applied to the go_library `library`.

    For a test that runs its control beside the unchanged program, in one run. The rule
    exports the executable alias. The test declares any runtime data alongside it. A library
    that `binary` does not link leaves it unchanged, so the test must require its control to fail."""
    library = native.package_relative_label(library)
    if library.workspace_name:
        fail("%s: a control can only patch a library in the main repository" % name)
    _control_binary(
        name = name,
        binary = binary,
        library = "//%s:%s" % (library.package, library.name),
        patch = patch,
        patch_label = str(native.package_relative_label(patch)),
        testonly = True,
        **kwargs
    )

def control_must_fail_test(name, control):
    """Expect refusal of a same-package control, with its original test budget and routing."""
    label = native.package_relative_label(control)
    inner = native.existing_rule(label.name)
    if label.package != native.package_name() or not inner:
        fail("%s: declare the wrapped control in this package first" % name)
    _control_must_fail_test(
        name = name,
        control = label,
        tags = [tag for tag in inner["tags"] if tag != "manual"],
        size = inner.get("control_size") or inner.get("size"),
        timeout = inner.get("control_timeout") or inner.get("timeout"),
    )
