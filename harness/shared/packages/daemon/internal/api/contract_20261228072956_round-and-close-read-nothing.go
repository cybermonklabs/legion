package api

const roundAndCloseReadNothingContract = 20261228072956

func init() {
	registerEntry(contractEntry{
		id: roundAndCloseReadNothingContract, slug: "round-and-close-read-nothing",
		removedRoutes: map[string]int{
			"POST /legion/v1/issues/pod-release-confirmation":          roundAndCloseReadNothingContract,
			"GET /legion/v1/issues/pod-release-records":                roundAndCloseReadNothingContract,
			"POST /legion/v1/operator/issues/pod-release-confirmation": roundAndCloseReadNothingContract,
			"GET /legion/v1/operator/issues/pod-release-records":       roundAndCloseReadNothingContract,
		},
	})
}
