package main

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("healthPoolSize", healthPoolSize, "Maximum number of connections in the pool for the boot and /healthz probes (application_name=dispatch-health), which check whether Postgres answers and which schema it has."),
	oplimit.Count("connectionsPerProcess", connectionsPerProcess(), "Maximum number of Postgres connections one Dispatch process opens. The total includes every pool, the direct HNSW freeze connection and the most listener connections the process can hold at once."),
	oplimit.Count("2 * connectionsPerProcess", 2*connectionsPerProcess(), "Combined number of Postgres connections when two Dispatch processes each reach their connection ceiling."),
)
