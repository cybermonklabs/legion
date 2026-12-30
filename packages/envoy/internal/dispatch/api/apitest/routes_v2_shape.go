//go:build testhooks

package apitest

func CmpOr(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
