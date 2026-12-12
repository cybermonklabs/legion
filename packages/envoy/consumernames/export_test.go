package consumernames

// EmptyMemStore lets the external contract run, which must be external because consumernamestest
// imports this package, open the protocol rows' store.
func EmptyMemStore() *memStore { return emptyMemStore() }
