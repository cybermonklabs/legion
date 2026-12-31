// Command emptymain is the baseline whose system calls the help trace is compared with.
// It imports net so that it links the C runtime when envoy does, and its trace holds the
// same dynamic loader calls.
package main

import _ "net"

func main() {}
