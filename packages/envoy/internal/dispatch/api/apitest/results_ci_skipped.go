//go:build testhooks

package apitest

func CiRunIDOf(run map[string]any) int64 {
	return ciNumberOf(run["id"])
}
