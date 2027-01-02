// Command natsprobe links the NATS client so that the closure test can show it detects one.
package main

import (
	"os"

	"github.com/nats-io/nats.go"
)

func main() {
	if len(os.Args) > 1 {
		if conn, err := nats.Connect(os.Args[1]); err == nil {
			conn.Close()
		}
	}
}
