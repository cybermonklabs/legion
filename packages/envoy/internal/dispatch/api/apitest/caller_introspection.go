//go:build testhooks

package apitest

const (
	IntrospectionDocument   = "GET /api/v2/openapi"
	IntrospectionInvocation = "GET /api/v2/me/invocations/{id}"
)
