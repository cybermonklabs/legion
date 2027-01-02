package testdb

import "os"

// RefuseHookSetting ends a test process built without the testhooks tag when its environment sets
// name, a setting that only the tagged build honours: the process would otherwise pass without the
// condition it was asked for. It returns false, the setting's value in such a process.
func RefuseHookSetting(name string) bool {
	if value := os.Getenv(name); value != "" {
		panic(name + "=" + value + " needs a test binary built with -tags testhooks")
	}
	return false
}
