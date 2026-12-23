// Package textout writes command output while keeping the first write error.
package textout

import (
	"fmt"
	"io"
)

// Printer writes to W until a write fails. Err holds that first failure.
type Printer struct {
	W   io.Writer
	Err error
}

// Printf writes formatted text unless an earlier write failed.
func (p *Printer) Printf(format string, args ...any) {
	if p.Err != nil {
		return
	}
	_, p.Err = fmt.Fprintf(p.W, format, args...)
}
