//go:build testhooks

package apitest

func PtrText(value *string) string {
	if value == nil {
		return "null"
	}
	return *value
}
