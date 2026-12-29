//go:build testhooks

package apitest

func DescribeOptionalString(value *string) string {
	if value == nil {
		return "null"
	}
	return `"` + *value + `"`
}
