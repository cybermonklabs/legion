package ghroute

import (
	"fmt"
	"io"

	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

func Shown(value, place string) string {
	return place
}

func PrintRefusal(stderr io.Writer, err error) {
	fmt.Fprintf(stderr, "legion gh: %s\n", redact.URLCredentials(err.Error()))
}
