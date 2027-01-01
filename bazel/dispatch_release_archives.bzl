"""Digest pins for the public Dispatch CI input bundle."""

DISPATCH_CI_ARCHIVE_ROOT = "https://github.com/cybermonklabs/legion/releases/download/dispatch-ci-inputs-699461539ace2862f0fed2e7127a8224b83f909e/"
DISPATCH_CI_ARCHIVE_FLOOR = "0fde2dcff6e4eb08a172d6fe7309151dabe011b1"

DISPATCH_CI_ARCHIVES = {
    "dispatch_base_release_source": struct(
        commit = "62110c253b58ea2c852b60b85a7cd371f4951eac",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "34d1d12fa8ac7a28bfb8c36cc09f95b9f069cff781fd4caf92bf3cb7205e322e",
            "linux-arm64": "f5b384a45933eb3027fffb8e8d5cdd666547b229e07eee038bed8dd5a2c3d575",
        },
    ),
    "dispatch_composed_source": struct(
        commit = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "1467812da1eb1020e6fc4b726c560124751eb25c62ddc13d36d49f2683763efc",
            "linux-arm64": "76fbc197de94051153682fa3cc1ee36cc45cdefbb6daeccdb488131bf6544502",
        },
    ),
    "dispatch_issue_create_source": struct(
        commit = "8d2eb38266121b187acf5710b430b5fb2e18a838",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "5e8953f5ec92cfe317e99b14c1d5d9116f3b37c3756b178414c81c5833b111d2",
            "linux-arm64": "2508e39902a3d9033b3f154638bf28040846e7269bda18ee6a38a4883c931903",
        },
    ),
    "dispatch_owner_source": struct(
        commit = "7e7470c1d1fd957c2e0db0681af8c98e9bfc1891",
        variant = "with-pi-shared",
        sha256 = {
            "linux-amd64": "5578dbe9a16e805814767232b562432233c65345d568cef3683c9925b007fa72",
            "linux-arm64": "17fe3b2344134534cf58f98d8c7a95205dab6bf740adefe24d647a42d16238da",
        },
    ),
    "dispatch_previous_release_source": struct(
        commit = "7b04cd31309fe3873449a0f2284199dc244c3742",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "a4e03228535e08e5a8ee706493cb0501fc28f8177c614fe2aa03d0d11a9fb7c5",
            "linux-arm64": "e75b78d15bb66c51a3d197d002cda296f4b00934ad7117688196ff5f50551a05",
        },
    ),
    "dispatch_rollback_floor_release_source": struct(
        commit = "d9a8040c67e03d302c1708da78c58fb7deea8205",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "235bb83413d46891a3ff68ab9a34fdd81295d18d8d23e4eff3d95b9f67b3a6c8",
            "linux-arm64": "e61b97889eb33a6fc880637c932ac391b290c5a460bbe2da855db2bb24303e37",
        },
    ),
}
