// Command ghshim is the gh the answer loop's proof names as the daemon's gh: it runs the real gh,
// sent to the stand-in GitHub's socket.
package main

import "os"

func main() {
	os.Stderr.WriteString("ghshim: not built yet\n")
	os.Exit(1)
}
