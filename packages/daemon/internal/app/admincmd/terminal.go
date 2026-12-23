package admincmd

import (
	"os"

	"golang.org/x/term"
)

// stdinIsTerminal says whether this process's stdin is a terminal; a test replaces it.
var stdinIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
