package main

// PROBE ONLY (INFRA-9347 twobuild phase stamps; never merged).

import "time"

func probeStamp() string { return time.Now().UTC().Format("15:04:05.000") }
