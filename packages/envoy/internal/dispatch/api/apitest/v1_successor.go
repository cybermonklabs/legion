//go:build testhooks

package apitest

func SuccessorLinkOf(target string) string {
	return "<" + target + `>; rel="successor-version"`
}
