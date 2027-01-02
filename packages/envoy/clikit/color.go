package clikit

import (
	"io"

	"golang.org/x/term"
)

// Color reports whether output written to w may hold color: w is a terminal and noColor, the
// value of NO_COLOR, is empty. A NO_COLOR that holds any value removes color.
func Color(w io.Writer, noColor string) bool {
	file, ok := w.(interface{ Fd() uintptr })
	return ok && noColor == "" && term.IsTerminal(int(file.Fd()))
}

func bold(text string) string {
	return "\x1b[1m" + text + "\x1b[0m"
}
