// Command offlinedial is the dial cmdtest.Offline runs through its network-namespace wrapper: it
// dials the TCP address its one argument names and prints one line about the dial. It exits 0
// when the dial connected, 3 when a network error refused it, and 1 otherwise (cmdtest's
// offlineDialRefused is the 3).
package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"time"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: offlinedial <host:port>")
		os.Exit(1)
	}
	conn, err := net.DialTimeout("tcp", os.Args[1], 10*time.Second)
	if err == nil {
		conn.Close()
		fmt.Printf("offlinedial: connected to %s\n", os.Args[1])
		os.Exit(0)
	}
	fmt.Printf("offlinedial: %v\n", err)
	var network *net.OpError
	if errors.As(err, &network) {
		os.Exit(3)
	}
	os.Exit(1)
}
