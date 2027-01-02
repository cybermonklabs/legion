// Command emptymain is the baseline whose system calls the contract-reads trace compares envoy's
// with. It imports net and os/user, the packages that decide whether envoy links the C runtime, so
// a build with envoy's flags has the same link mode, ELF interpreter and dynamic loader calls.
package main

import (
	_ "net"
	_ "os/user"
)

func main() {}
