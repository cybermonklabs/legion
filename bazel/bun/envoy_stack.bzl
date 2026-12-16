"""The data and env a test that starts a live Envoy, Dispatch or CI results stack takes."""

# //packages/envoy:envoy_stack_binaries holds the Go commands the live stacks start
# (STACK_COMMANDS in packages/envoy-client/test/envoy-stack.ts). A target that starts a stack
# takes both its data and its env from this one constant: ENVOY_STACK_BINARIES names the bundle's
# runfile, which the stack helpers and the role takeover smoke read under TEST_SRCDIR, and its
# BUN_RUNNER_RUNFILE_ONLY_ twin keeps bazel/bun/runner.sh from copying the bundle into the target's
# copy of the tree. The env without the data does not analyze ($(rlocationpath) names no
# prerequisite), and the data without the env fails at run time: under Bazel the helpers and the
# smoke refuse to build with go when ENVOY_STACK_BINARIES is unset. Merge the env with a target's
# own entries by keyword, as a BUILD file allows no **kwargs:
# `env = dict(ENVOY_STACK.env, LEGION_E2E_ENVOY_STACK = "1")`.
ENVOY_STACK = struct(
    data = ["//packages/envoy:envoy_stack_binaries"],
    env = {
        "BUN_RUNNER_RUNFILE_ONLY_ENVOY_STACK_BINARIES": "$(rlocationpath //packages/envoy:envoy_stack_binaries)",
        "ENVOY_STACK_BINARIES": "$(rlocationpath //packages/envoy:envoy_stack_binaries)",
    },
)
