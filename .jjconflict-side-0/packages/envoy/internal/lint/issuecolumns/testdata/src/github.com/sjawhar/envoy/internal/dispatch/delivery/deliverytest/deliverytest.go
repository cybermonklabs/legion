// Package deliverytest is beside the fixture writer, and no writer.
package deliverytest

func Seed(exec func(string, ...any)) {
	exec("update issues set status = $2 where key = $1") // want `^issuecolumns: internal/dispatch/delivery/deliverytest/deliverytest\.go writes an issue's status, labels or parent`
}
