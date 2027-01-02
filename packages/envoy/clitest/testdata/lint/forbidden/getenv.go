// Command forbidden is the negative control of clitest's forbidigo lint: it reads the
// environment without serverentry's accessor, in init, three ways.
package main

import (
	"fmt"
	"os"
)

func init() {
	fmt.Println(os.Getenv("HOME"))
	if _, ok := os.LookupEnv("XDG_CONFIG_HOME"); ok {
		fmt.Println("XDG_CONFIG_HOME is set")
	}
}

func main() {}
