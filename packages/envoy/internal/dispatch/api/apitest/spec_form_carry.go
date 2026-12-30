//go:build testhooks

package apitest

import (
	"fmt"
)

func CarryBlock(statement string) string {
	return fmt.Sprintf(":::ask{#which urgency=\"med\" multiple=\"false\"}\nWhich statement does this spec keep?\n\n"+
		"- **%s** `keep-comments` · under: `dispatch` · check: none\n- Keep it: The spec keeps the statement.\n:::\n", statement)
}

func CarrySpec(statement string) string {
	return "# Spec\n\n:::requirement{#keep}\n" + statement + "\n:::\n"
}
