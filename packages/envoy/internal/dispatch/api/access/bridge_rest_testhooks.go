//go:build testhooks

package access

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CreatedProjectForTest = createdProject

var LockSessionMovesForTest = lockSessionMoves
