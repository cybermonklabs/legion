// Package graphseedtest seeds for other packages' tests the rows the store's writers refuse.
package graphseedtest

// seedAuthorOnly writes a node reserved for its author straight into the store.
const seedAuthorOnly = "insert into graph_nodes (kind, id, visibility) values ($1, $2, 'author')" // allowed: graphseedtest's statements are not read
