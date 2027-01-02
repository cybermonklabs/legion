//go:build testhooks

package store

import "fmt"

// ValueLockNamespace is the first key of the advisory locks on the values by which rows find a parent.
const ValueLockNamespace = 1397052244

// ValueLockKey renders the second key of the lock on value, by which rows find a row of parent.
func ValueLockKey(parent, value string) string {
	return "hashtext('" + parent + " ' || nullif(" + value + ", ''))"
}

func sharedValueLocks(keys string) string {
	return fmt.Sprintf("perform pg_advisory_xact_lock_shared(%d, named.key) from (%s) named;", ValueLockNamespace, keys)
}
