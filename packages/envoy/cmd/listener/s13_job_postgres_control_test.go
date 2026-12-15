package main

import (
	"net"
	"os"
	"testing"
	"time"
)

func TestS13JobPostgresControl(t *testing.T) {
	t.Parallel()
	address := os.Getenv("S13_JOB_POSTGRES_ADDRESS")
	if address == "" {
		t.Skip("control runs only when a job Postgres address is provided")
	}
	conn, err := net.DialTimeout("tcp", address, 2*time.Second)
	if err != nil {
		t.Fatalf("S13 control: job Postgres unreachable: %v", err)
	}
	_ = conn.Close()
}
