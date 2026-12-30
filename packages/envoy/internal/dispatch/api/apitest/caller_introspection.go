//go:build testhooks

package apitest

const (
	IntrospectionDocument = "GET /api/v2/openapi"
	IntrospectionCheck    = "POST /api/v2/me/capability-checks"
)
