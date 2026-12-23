package core_test

// calloutPingLines are the top-level lines a callout adds after the authorization block: the
// server closes a connection that has sent nothing for 40 to 80 s, so a hung replica of the auth
// service leaves the callout's queue group (nats_ping_live_test.go).
const calloutPingLines = "# a replica of the auth service that answers nothing is dropped from the callout's queue group within 80 s\n" +
	"ping_interval: \"20s\"\n" +
	"ping_max: 2\n"
