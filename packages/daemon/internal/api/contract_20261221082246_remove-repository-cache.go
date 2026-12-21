package api

// 20261221082246 remove-repository-cache: Legion owns no repository cache, so state no longer
// carries cache entries, cache settings or the repository-cache-room capability at any contract.
// The older repository mapping still serves its non-cache keys. Upgrade plugins that require
// repositories.caches before deploying a daemon with this entry.
const removeRepositoryCacheContract = 20261221082246

func init() {
	registerEntry(contractEntry{id: removeRepositoryCacheContract, slug: "remove-repository-cache"})
}
