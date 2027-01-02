//go:build testhooks

package apitest

func IssueStatePath(key string) string {
	return "/api/v2/issues/" + key + "/state"
}
