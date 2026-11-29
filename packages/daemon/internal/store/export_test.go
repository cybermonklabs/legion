package store

import "testing"

// The tests of this package's external test package (store_test) run what a migration's rows do
// through the workflow, which imports this package, so they cannot live in it. They share these
// helpers of its own tests.

// EmptyStore is emptyStore: a store on a database of its own, with no schema.
func EmptyStore(t *testing.T) *Store { return emptyStore(t) }

// MigrateThrough is migrateThrough: every embedded migration up to and including version.
func MigrateThrough(t *testing.T, s *Store, version int) { migrateThrough(t, s, version) }

// OwnerStepsOfAnyRoleWayBack is ownerStepsOfAnyRoleWayBack: the statements of the way back of
// rule 8, with <PROJECT> for the project that rolls back.
func OwnerStepsOfAnyRoleWayBack(t *testing.T) string { return ownerStepsOfAnyRoleWayBack(t) }
