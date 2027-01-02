package main

import "time"

const (
	clusterStateAnswered  = "start refused by the NATS cluster's state; retrying"
	streamGrantRefused    = "notification stream refused by the NATS grant; retrying"
	streamAccountRefused  = "notification stream refused by the NATS account's limits or the server's state; retrying"
	proofsGrantRefused    = "spent-proof bucket refused by the NATS grant; retrying"
	proofsAccountRefused  = "spent-proof bucket refused by the NATS account's limits or the server's state; retrying"
	connectLimitRefused   = "NATS connect refused by a connection limit; retrying"
	listenersGrant        = "infra/core ListenerPermissions"
	unansweredRetry       = "2s"
	refusedRetryMost      = 30 * time.Second
	unavailableWarnsUntil = 30 * time.Second
)
