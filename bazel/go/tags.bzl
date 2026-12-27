"""The build tags of this repository's Go files.

A module's tag sets cover its files on the platforms its vets read (`<name>_tag_sets`, bazel/go/vet.bzl,
holds them to the files' constraints). The tags that only take a part out of cipher stand beside them.

OWN_TAGS holds them all. rules_go builds the packages of other modules without them
(patches/rules_go-own-tags.patch), so those packages are built once for every tag set, and
//bazel/go:own_tags_test fails when a file of another module names one. A tag that is not listed here
reaches every package.
"""

DAEMON_TAG_SETS = [
    "codex_child_sandbox,e2e,harnesslive,leancopy,legion_move_fixture,legion_prepush_fixture,legion_stagefault,simparts",
    "codex_child_sandbox,e2e,harnesslive,legion_move_fixture,legion_prepush_fixture",
]

ENVOY_TAG_SETS = [
    "basebuild,bazel,cipher_test_backoff,cipher_test_time_unit,e2e,envoy_observation_test,failover,farm,harnesslive,hubruletest,intake_image,memory,modellive,moto,multiprocess,natslive,onepasswordlive,recordproofs,serverchange,smoke,taskprogressroll,testhooks,twobuild",
    "basebuild,bazel,cipher_test_backoff,cipher_test_time_unit,e2e,envoy_observation_test,failover,farm,harnesslive,hubruletest,intake_image,memory,modellive,moto,multiprocess,natslive,recordproofs,serverchange,smoke,taskprogressroll,twobuild",
]

INFRA_TAG_SETS = ["clickhouselive,natslive,pulumilive"]

CIPHER_STORES = [
    "aws",
    "gcp",
    "memory",
    "onepassword",
]

CIPHER_IDENTITIES = [
    "github",
    "google",
    "kubernetes",
]

def cipher_without(part):
    """The tag that builds cipher without one of CIPHER_STORES or CIPHER_IDENTITIES."""
    return "cipher_no_" + part

OWN_TAGS = sorted({
    tag: None
    for tags in DAEMON_TAG_SETS + ENVOY_TAG_SETS + INFRA_TAG_SETS + [cipher_without(part) for part in CIPHER_STORES + CIPHER_IDENTITIES]
    for tag in tags.split(",")
})
