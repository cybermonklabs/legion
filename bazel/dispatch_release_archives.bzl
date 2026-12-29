"""Digest pins for the public Dispatch CI input bundle."""

DISPATCH_CI_ARCHIVE_ROOT = "https://github.com/cybermonklabs/legion/releases/download/dispatch-ci-inputs-3400c1efc933b089ba2666396cc27afbb74bb952/"
DISPATCH_CI_ARCHIVE_FLOOR = "0fde2dcff6e4eb08a172d6fe7309151dabe011b1"

DISPATCH_CI_ARCHIVES = {
    "dispatch_base_release_source": struct(
        commit = "62110c253b58ea2c852b60b85a7cd371f4951eac",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "396d1a9fbb6ced3f16ac32cf3e62a1fef4f3964f2492507df6ee593e7b8198a2",
            "linux-arm64": "c9aad7318a0352b5528f94873965943535909101e12f0b42121f5d09dba45ccc",
        },
    ),
    "dispatch_composed_source": struct(
        commit = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "bf1108d98b6300fb2f23c76d1974686dda171cd0871baaebfd8bf3d0ce4ae0e8",
            "linux-arm64": "7a329adeb60fe16e1e691cbd1892a8a3ea60352747a1759df2849510ab2a97e8",
        },
    ),
    "dispatch_issue_create_source": struct(
        commit = "8d2eb38266121b187acf5710b430b5fb2e18a838",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "6b36d9d9c2b8436389883d6e0780dcc19feb43b940860bffeb1fbc34421fd6a7",
            "linux-arm64": "6e60238f07c070b82e2380e046851e7773f156828f7ce1d6c7eaad6498604c11",
        },
    ),
    "dispatch_owner_source": struct(
        commit = "7e7470c1d1fd957c2e0db0681af8c98e9bfc1891",
        variant = "with-pi-shared",
        sha256 = {
            "linux-amd64": "a53c0fbf05f55ae69859b7b21bd14d65aadd7cef9b621d9afcd294c944beef09",
            "linux-arm64": "a26274c78db00cc28766781283f7028ab999dd24a13865e724b44c87a988920d",
        },
    ),
    "dispatch_previous_release_source": struct(
        commit = "5d31354332e46caf706d01c6787d93132781d175",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "b0b23c3d2a0a0f2cce83da89a88cd3c894aec0dae1748c4eeaabcb4001121eb5",
            "linux-arm64": "95f988286d5590025584e945ea23faa6763e85bc6a8a8b1bdc98a61410ae5f34",
        },
    ),
    "dispatch_rollback_floor_release_source": struct(
        commit = "91be99d7ce574e3befc05583bf6e5f4df7208314",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "b8e5054a3ace6d6f0137c41112102d7a4387cc6f4d6cabfe8948a66ee7fea815",
            "linux-arm64": "73422c47bccdee33cc90551020a583b45194c542905fff122537fc5b0f8b4b1a",
        },
    ),
}
