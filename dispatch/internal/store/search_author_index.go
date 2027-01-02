package store

// SearchAuthorIndex is the index of searchIndexes that a search filtered by an author starts from.
const SearchAuthorIndex = "search_items_author"

// LeavesOut is whether a search that reads around the set's indexes can answer without an item it
// would find or count with them. A search reads around SearchAuthorIndex alone with the same answer.
func (set SearchIndexSet) LeavesOut() bool {
	return set&^searchIndexBit(SearchAuthorIndex) != 0
}
