package main

import (
	"os"
	"testing"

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
