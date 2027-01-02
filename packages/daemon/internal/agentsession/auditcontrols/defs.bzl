"""Route rebuilt end-to-end controls nightly and their compile checks through ordinary CI."""

load("//bazel:controls.bzl", "control_inventory_test", "data_control_test", "go_control_run_test", "go_control_test")
load("//bazel/tools:defs.bzl", "image_attributes")
load("//packages/daemon/internal/agentsession/credentialtest:defs.bzl", "CREDENTIAL_ENV", "CREDENTIAL_IMAGES")

_HARNESS = "//packages/daemon/internal/agentsession/"
_LEGION_HARNESS = "//packages/daemon/cmd/legion-harness"
_LEGION_TOOLWRAP = "//packages/daemon/cmd/legion-toolwrap"
_TOOLWRAP_ENV = {"LEGION_TEST_TOOLWRAP": "$(rlocationpath %s)" % _LEGION_TOOLWRAP}
_HARNESS_CLI_ATTRS = {"services": ["postgres"], "tags": ["cpu:2", "x86_64"], "env": _TOOLWRAP_ENV}
_E2E_ENV = {
    "LEGION_HARNESS_E2E_HARNESS": "$(rlocationpath %s)" % _LEGION_HARNESS,
    "LEGION_HARNESS_E2E_HISTORYFIXTURE": "$(rlocationpath %se2e/historyfixture)" % _HARNESS,
    "LEGION_HARNESS_E2E_HOOKFIXTURE": "$(rlocationpath %se2e/hookfixture)" % _HARNESS,
    "LEGION_HARNESS_E2E_MCPSERVER": "$(rlocationpath %smcpclient/testserver/mcptestserver)" % _HARNESS,
    "LEGION_HARNESS_E2E_MOCKMODEL": "$(rlocationpath %se2e/mockmodel)" % _HARNESS,
    "LEGION_HARNESS_E2E_TOOLWRAP": "$(rlocationpath %s)" % _LEGION_TOOLWRAP,
}
_TOOLUSER_ATTRS = {
    "env": _E2E_ENV | CREDENTIAL_ENV | {
        "LEGION_HARNESS_E2E_DEFAULT_CREDENTIAL_FIXTURES": "$(rlocationpath :testdata/credential-fixtures.json)",
        "LEGION_HARNESS_E2E_SCENARIO": "$(rlocationpath :testdata/scenario.yaml)",
        "LEGION_TEST_CREDENTIAL_GUEST": "$(rlocationpath :e2e_credential_guest)",
    },
    "services": ["postgres"],
    "tags": ["requires-docker", "x86_64"],
}

_TESTS = {
    "agentdef": struct(label = _HARNESS + "agentdef:agentdef_test", attrs = {}),
    "compact": struct(label = _HARNESS + "compact:compact_test", attrs = {"size": "small", "env": {"LEGION_HARNESS_E2E_MOCKMODEL": _E2E_ENV["LEGION_HARNESS_E2E_MOCKMODEL"]}}),
    "driver": struct(label = _HARNESS + "driver:driver_test", attrs = {"services": ["postgres"], "env": _TOOLWRAP_ENV}),
    "driver_executor": struct(label = _HARNESS + "driver:driver_executor_test", attrs = {"services": ["postgres"], "env": _TOOLWRAP_ENV}),
    "driver_fork_history": struct(label = _HARNESS + "driver:driver_fork_history_test", attrs = {"services": ["postgres"], "env": _TOOLWRAP_ENV}),
    "e2e": struct(label = _HARNESS + "e2e:e2e_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_btw_withdrawal": struct(label = _HARNESS + "e2e:e2e_fork_btw_run_mock_model_plain_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_compaction": struct(label = _HARNESS + "e2e:e2e_compaction_run_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_fork_remote_anthropic": struct(label = _HARNESS + "e2e:e2e_fork_remote_anthropic_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_fork_remote_responses": struct(label = _HARNESS + "e2e:e2e_fork_remote_responses_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_fork_new_window": struct(label = _HARNESS + "e2e:e2e_fork_new_window_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_fork_snapcompact": struct(label = _HARNESS + "e2e:e2e_fork_snapcompact_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_fork_reload": struct(label = _HARNESS + "e2e:e2e_fork_committed_run_kill_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_fork_refusal": struct(label = _HARNESS + "e2e:e2e_fork_refusal_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_recovery": struct(label = _HARNESS + "e2e:e2e_recovery_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_recovery_continue": struct(label = _HARNESS + "e2e:e2e_recovery_continue_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_smoke": struct(label = _HARNESS + "e2e:e2e_smoke_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_turns": struct(label = _HARNESS + "e2e:e2e_turns_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_memory_turns_run": struct(label = _HARNESS + "e2e:e2e_memory_turns_run_test", attrs = {"services": ["postgres"], "tags": ["cpu:16", "exclusive-if-local", "x86_64"], "env": _E2E_ENV}),
    "e2e_memory_turns_split": struct(label = _HARNESS + "e2e:e2e_memory_turns_split_test", attrs = {"services": ["postgres"], "tags": ["cpu:16", "exclusive-if-local", "x86_64"], "env": _E2E_ENV}),
    "e2e_memory_idle_release_run": struct(label = _HARNESS + "e2e:e2e_memory_idle_release_run_test", attrs = {"services": ["postgres"], "tags": ["cpu:16", "exclusive-if-local", "x86_64"], "env": _E2E_ENV}),
    "e2e_memory_idle_release_split": struct(label = _HARNESS + "e2e:e2e_memory_idle_release_split_test", attrs = {"services": ["postgres"], "tags": ["cpu:16", "exclusive-if-local", "x86_64"], "env": _E2E_ENV}),
    "e2e_steps": struct(label = _HARNESS + "e2e:e2e_steps_test", attrs = {"services": ["postgres"], "tags": ["x86_64"], "env": _E2E_ENV}),
    "e2e_tooluser": struct(label = _HARNESS + "e2e:e2e_tooluser_test", attrs = _TOOLUSER_ATTRS, images = CREDENTIAL_IMAGES),
    "e2e_tooluser_files": struct(label = _HARNESS + "e2e:e2e_tooluser_files_test", attrs = _TOOLUSER_ATTRS, images = CREDENTIAL_IMAGES),
    "executor_recovery": struct(label = _HARNESS + "executor:executor_recovery_test", attrs = {"services": ["postgres"], "env": _TOOLWRAP_ENV}),
    "filetool": struct(label = _HARNESS + "filetool:filetool_test", attrs = {}),
    "gateway": struct(label = _HARNESS + "gateway:gateway_test", attrs = {"services": ["postgres"]}),
    "gateway_frame": struct(label = _HARNESS + "gateway:gateway_test", attrs = {"services": ["postgres"]}),
    "leancopy": struct(label = "//packages/daemon/internal/core/agentsession/leancopy:leancopy_test", attrs = {}),
    "legion_harness_config": struct(label = _LEGION_HARNESS + ":harness_cli_config_test", attrs = _HARNESS_CLI_ATTRS),
    "legion_harness_runtime": struct(label = _LEGION_HARNESS + ":legion-harness_test", attrs = _HARNESS_CLI_ATTRS),
    "sessionlog": struct(label = _HARNESS + "sessionlog:sessionlog_test", attrs = {"services": ["postgres"], "tags": ["x86_64"]}),
    "sim": struct(label = _HARNESS + "sim:sim_test", attrs = {"tags": ["block-network", "x86_64"]}),
}

def audit_control(name, library, test, filter, message, patch = None, **kwargs):
    target = _TESTS[test]
    patch = patch or name.removeprefix("control_audit_").replace("_", "-") + ".patch"
    attrs = target.attrs | kwargs
    if getattr(target, "images", []):
        image = image_attributes(target.images)
        attrs["env_inherit"] = image.env_inherit
        attrs["tags"] = attrs["tags"] + image.tags

    if attrs.get("outer_deadline") == None:
        attrs.update(size = "small", deadline = 55 if test.startswith("legion_harness_") else 60)
    if test.startswith("e2e"):
        if test != "e2e_compaction":
            attrs["tags"] = attrs["tags"] + ["nightly-harness-control"]
        check = "check_" + patch.removesuffix(".patch").replace("-", "_")
        if not native.existing_rule(check):
            if library:
                go_control_test(
                    name = check,
                    library = library,
                    patch = patch,
                    driver = "//bazel:control_run.sh",
                    size = "small",
                    tags = ["x86_64"],
                )
            else:
                data_control_test(
                    name = check,
                    patch = patch,
                    source = attrs["data_override"],
                    size = "small",
                    tags = ["x86_64"],
                )
    go_control_run_test(
        name = name,
        library = library,
        patch = patch,
        test = target.label,
        filter = filter,
        message = message,
        **attrs
    )

def audit_inventory():
    controls = {}
    for name, target in sorted(native.existing_rules().items()):
        if name.startswith("control_audit_"):
            controls.setdefault(str(native.package_relative_label(target["patch"])), ":" + name)
    control_inventory_test(
        name = "audit_control_inventory_test",
        controls = controls.values(),
        patches = native.glob(["*.patch"], allow_empty = False),
        roots = [native.package_name() + "/"],
        size = "small",
    )
