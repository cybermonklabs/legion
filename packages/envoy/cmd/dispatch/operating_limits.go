package main

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("healthPoolSize", healthPoolSize, "Maximum number of active connections in the pool for the boot, /readyz, /healthz and shutdown probes (application_name=dispatch-health), which check whether Postgres answers and which schema it has."),
	oplimit.Count("healthRetirementAllowance", healthRetirementAllowance, "Maximum number of retired health connections allowed to finish closing on Postgres while the health pool opens a replacement."),
	oplimit.Count("listenerConnections", listenerConnections, "Maximum number of listener connections one Dispatch process can hold at once outside the shared Postgres pool in production. The delivery hub and event stream relay hold connections only while they have subscribers."),
	oplimit.Count("listenerConnections - 1", listenerConnections-1, "Maximum number of connections that can wait for Postgres notifications at once. The total excludes the connection that sends cursor notifications."),
	oplimit.Count("connectionsPerProcess", connectionsPerProcess(), "Maximum number of Postgres backends one Dispatch process opens. The total includes every pool, the health retirement allowance, the direct HNSW freeze connection and the most listener connections the process can hold at once."),
	oplimit.Count("2 * connectionsPerProcess", 2*connectionsPerProcess(), "Combined number of Postgres connections when two Dispatch processes each reach their connection ceiling."),
)
