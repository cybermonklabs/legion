// Command environment reads CLITEST_ENVIRONMENT through serverentry's accessor in the one way
// its one word names: get, lookup or environ before parsing ends, or after-get, after-lookup or
// after-environ once it has ended. It prints what it read. Any other word exits 2.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/serverentry"
)

const variable = "CLITEST_ENVIRONMENT"

func main() {
	if len(os.Args) != 2 {
		os.Exit(serverentry.ExitBadUsage)
	}
	read, after := strings.CutPrefix(os.Args[1], "after-")
	if after {
		serverentry.EndParsing()
	}
	switch read {
	case "get":
		fmt.Println(serverentry.Getenv(variable))
	case "lookup":
		value, found := serverentry.Lookup(variable)
		fmt.Println(value, found)
	case "environ":
		for _, entry := range serverentry.Environ() {
			if strings.HasPrefix(entry, variable+"=") {
				fmt.Println(entry)
			}
		}
	default:
		os.Exit(serverentry.ExitBadUsage)
	}
}
