//go:build testhooks

package apitest

type historicalTreeMember struct {
	class  string
	shape  string
	list   bool
	reason string
}

type historicalTreeShape struct {
	members map[string]historicalTreeMember
	arms    []string
}
