//go:build !testhooks && !cistore_check_written

package cistore

func checkTaken(string, any, func() (any, error)) {}
