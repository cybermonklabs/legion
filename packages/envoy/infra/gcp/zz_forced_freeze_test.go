//go:build natslive

package gcp_test

import "os"

// The forcing of dispatch://INFRA-8440 (plan task t-5061, step 6), a commit of its side branches
// only (ci-force.patch), with the relay freeze of internal/testnats/relay.go (relay-freeze.patch):
// TestTheHubsScrapeKeepsTheFindIndexConsumersSeriesAloneOnEveryRender's server is testnats.Start's,
// behind the package's relay, and the freeze holds the first create of exporterTestStream in the
// process, serveExporter's js.AddStream, the first request on its changed JetStream context, for
// 6 s: past nats.go's 5 s default wait, which fails the create's require.NoError, and within the
// test's deadline, which testnats.MaxWait(t) waits to. CI sets no TESTNATS_FREEZE_ variable, so
// the test binary sets them before any test runs; the relay reads them once, when a client first
// connects to a server's client port. The trigger fires once and prints "testnats forced hold:
// froze the relay 6s at PUB $JS.API.STREAM.CREATE.LIVE_LIMITED match 1" to stdout.
func init() {
	for name, value := range map[string]string{
		"TESTNATS_FREEZE_SUBJECT":  "$JS.API.STREAM.CREATE." + exporterTestStream,
		"TESTNATS_FREEZE_CONTAINS": `"name":"` + exporterTestStream + `"`,
		"TESTNATS_FREEZE_NTH":      "1",
		"TESTNATS_FREEZE_FOR":      "6s",
	} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
}
