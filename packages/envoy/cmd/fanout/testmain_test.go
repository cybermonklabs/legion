package main

import (
	"os"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const childSetting = "FANOUT_TEST_CHILD"

var child func() int

func TestMain(m *testing.M) {
	if os.Getenv(childSetting) != "" && child != nil {
		os.Exit(child())
	}
	os.Exit(testwait.Run(m))
}

func freePort(t *testing.T) int {
	t.Helper()
	reservation, port, err := testport.Reserve(&syscall.SockaddrInet4{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(reservation) })
	return port
}
