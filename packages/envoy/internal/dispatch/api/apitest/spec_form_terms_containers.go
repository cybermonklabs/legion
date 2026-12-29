//go:build testhooks

package apitest

import (
	"fmt"
)

func OlderUnreadLine(document string, version int, issue string) string {
	return fmt.Sprintf("Dispatch cannot read %s version %d of %s, an older approved version of a document under the root. "+
		"So the list orders the definitions of that document as if that version held no term.", document, version, issue)
}
