//go:build testhooks

package apitest

func AskBlockMarkdown(block, question string) string {
	return ":::ask{#" + block + ` urgency="high" multiple="false"}` + "\n" + question + "\n:::\n"
}
