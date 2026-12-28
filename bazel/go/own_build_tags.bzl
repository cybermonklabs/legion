"""The build tags that only Go files of this repository name.

The lint of another module's package leaves them out of its command (patches/rules_go-nogo-tags.patch), so
one lint serves the builds of all our tag sets. //bazel/go:own_build_tags_test reads the other modules and
fails where a file names one of these. A tag that is not listed costs time and no finding: another module's
packages are then linted once more under it.
"""

OWN_BUILD_TAGS = [
    "basebuild",
    "bazel",
    "censusautomation",
    "cipher_no_aws",
    "cipher_no_gcp",
    "cipher_no_github",
    "cipher_no_google",
    "cipher_no_kubernetes",
    "cipher_no_memory",
    "cipher_no_onepassword",
    "cipher_test_backoff",
    "cipher_test_time_unit",
    "clickhouselive",
    "codex_child_sandbox",
    "conforacle",
    "e2e",
    "envoy_observation_test",
    "failover",
    "farm",
    "gcpautomation",
    "harnesslive",
    "hubruletest",
    "intake_image",
    "leancopy",
    "legion_move_fixture",
    "legion_prepush_fixture",
    "legion_stagefault",
    "memory",
    "modellive",
    "moto",
    "multiprocess",
    "natslive",
    "onepasswordlive",
    "pulumilive",
    "recordproofs",
    "sandbox_retained_role_init",
    "serverchange",
    "simparts",
    "smoke",
    "taskprogressroll",
    "testhooks",
    "twobuild",
]
