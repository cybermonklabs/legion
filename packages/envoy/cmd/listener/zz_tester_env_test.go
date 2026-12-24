package main

import "os"

func init() {
	os.Setenv("ENVOY_SOCKET_CLEANUP_SITE", "budgetobserver")
	os.Setenv("ENVOY_SOCKET_CLEANUP_MODE", "never")
}
