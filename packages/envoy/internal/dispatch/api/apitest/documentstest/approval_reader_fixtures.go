//go:build testhooks

package documentstest

import (
	"regexp"
)

var ReaderTimePattern = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)

var ReaderEventIDsPattern = regexp.MustCompile(`"event_ids":\[([0-9,]+)\]`)
