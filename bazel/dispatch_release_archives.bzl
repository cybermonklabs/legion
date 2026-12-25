"""Digest pins for the public Dispatch CI input bundle."""

DISPATCH_CI_ARCHIVE_ROOT = "https://github.com/cybermonklabs/legion/releases/download/dispatch-ci-inputs-3f670058875b23225304324b64a540573f77a738/"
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
    "dispatch_first_rollout_release_source": struct(
        commit = "edb69e0d7588ec037847182e74a04a343a0664c9",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "a8eedc6f4aaaca466120b57d3e5b80d82ed36af09d2af029b546f9c0376fe918",
            "linux-arm64": "768ce3f373a1f781e49d8c65d44f72ccf8b0b3a1be96c16bed3d664d450398c8",
        },
    ),
    "dispatch_include_parent_release_source": struct(
        commit = "62dcd0c3176ca25911611e2bb32d07d3f7bd01de",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "9b6f7fe22d40ed919a5f8b6d8b65d5ad08028f7139de647da927474f03d365c5",
            "linux-arm64": "43569b0d722f4672b626de4a0fe10f101cc8895270fad703404ce4152989166f",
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
        commit = "854c264ee3aa8477c7c4077acd9e76796c06094d",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "2e415dfc724f22b9588e4df9e3a05aa685310fcb04d928b13860db7d88856bff",
            "linux-arm64": "d2f5580b849a98d902f88e5cdd5bfa93a55311856cb10d3855c07314913d738a",
        },
    ),
    "dispatch_rank_first_release_source": struct(
        commit = "4cf2bd80d2bb68ead8850588867fa1cc707a0461",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "f8dca3e7ced603b73bd19301d2f76532d39e69cd0be7160cd4a018eef96bddc3",
            "linux-arm64": "0cfc59688557eba5693e9589e4888d59537cd28bbf43bc69df90503873ab922f",
        },
    ),
    "dispatch_retry_rollback_release_source": struct(
        commit = "6cece6d2631cdcae657df24b08c873a9acc6e08d",
        variant = "without-pi-shared",
        sha256 = {
            "linux-amd64": "17e0f6b0d7367d6f8048ea8a217c50b412c9639888fa14a4d38568f06725fd87",
            "linux-arm64": "956c065adf30a987ad0a4b2550e919d1195637aa19f9badda27df296e8518f57",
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
