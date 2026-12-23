"""Runfiles used by the CLI test and its mutation controls."""

LEGION_TEST_ENV = {
    "LEGION_TEST_FIXTURE_CLI": "$(rlocationpath //packages/daemon/cmd/legion:legion_cli_fixture)",
    "LEGION_TEST_FIXTURE_GIT_CLOSER": "$(rlocationpath //packages/daemon/cmd/legion:git_closer_fixture)",
    "LEGION_TEST_FIXTURE_GIT_DESCRIPTOR": "$(rlocationpath //packages/daemon/cmd/legion:git_descriptor_fixture)",
    "LEGION_TEST_FIXTURE_GIT_HOST": "$(rlocationpath //packages/daemon/cmd/legion:git_host_fixture)",
    "LEGION_TEST_FIXTURE_INVALID_CONTRACT": "$(rlocationpath //packages/daemon/internal/api:legion_invalid_contract_fixture)",
    "LEGION_TEST_FIXTURE_RELEASE": "$(rlocationpath //packages/daemon/internal/api:legion_release_fixture)",
    "LEGION_TEST_FIXTURE_HARNESS": "$(rlocationpath //packages/daemon/cmd/legion-harness)",
}
