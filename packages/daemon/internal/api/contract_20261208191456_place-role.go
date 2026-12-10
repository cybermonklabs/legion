package api

// State and issue records add optional placeRole, the actual worker role.
// Older strict clients receive no new key.
const placeRoleContract = 20261208191456

func init() {
	registerEntry(contractEntry{id: placeRoleContract, slug: "place-role",
		bands: []stateNarrowing{{contract: placeRoleContract, issue: withoutPlaceRole, dropped: "the issues' placeRole"}},
	})
}
