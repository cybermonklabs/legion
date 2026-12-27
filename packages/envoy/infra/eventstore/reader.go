package eventstore

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// ReaderConfig is the reader's configuration file, ReaderConfigDir/ReaderConfigFile:
// telemetry.ReaderNkeyConfig, Legion's own Redpanda Connect configuration with the reader's NATS
// credential an nkey seed file, so the reader runs exactly what Legion's store tests run.
func ReaderConfig() string {
	return string(telemetry.ReaderNkeyConfig)
}

// ReaderArgs are the reader container's arguments after the image's entrypoint, redpanda-connect:
// run ReaderConfig.
func ReaderArgs() []string {
	return []string{"run", ReaderConfigDir + "/" + ReaderConfigFile}
}

// EnvVar is one variable of a container's environment.
type EnvVar struct{ Name, Value string }

// The reader's variables (ReaderConfig's header and REFERENCE.md, "The reader").
// ReaderPasswordEnv holds legion_connect's password, a secret, which a cloud gives the container
// its own way, so ReaderEnv leaves it out.
const (
	ReaderNATSURLsEnv          = "LEGION_READER_NATS_URLS"
	ReaderNkeyFileEnv          = "LEGION_READER_NATS_NKEY_FILE"
	ReaderClickHouseAddressEnv = "LEGION_READER_CLICKHOUSE_ADDRESS"
	ReaderClickHouseUserEnv    = "LEGION_READER_CLICKHOUSE_USER"
	ReaderPasswordEnv          = "LEGION_READER_CLICKHOUSE_PASSWORD"
)

// ReaderEnv is the reader's environment but ReaderPasswordEnv, in this order: the NATS servers
// natsURLs, joined with commas; nkeyFile, the path of the file holding the reader's NATS nkey
// seed; clickHouseAddress, the server's native interface as host:port; and BusWriterUser. It sets
// no LEGION_READER_NATS_USER or LEGION_READER_NATS_PASSWORD, which ReaderConfig does not read, and
// no LEGION_READER_HTTP_ADDRESS, whose default is ReaderHTTPPort on every address.
//
// Redpanda Connect splits the URLs on commas, so a URL holding one, or nothing, is refused, by its
// index, and so is one holding a control character or an nkey seed. Each refusal is a
// core.InputError naming natsUrls, and none quotes the URL.
func ReaderEnv(natsURLs []string, nkeyFile, clickHouseAddress string) ([]EnvVar, error) {
	if len(natsURLs) == 0 {
		return nil, core.InputErrorf("natsUrls", "natsUrls needs at least one URL")
	}
	for i, u := range natsURLs {
		switch {
		case bus.HoldsSeed(u):
			return nil, core.InputErrorf("natsUrls", "%w", core.SeedRefusal(fmt.Sprintf("natsUrls[%d]", i)))
		case strings.TrimSpace(u) == "":
			return nil, core.InputErrorf("natsUrls", "natsUrls[%d] is empty", i)
		case strings.Contains(u, ","):
			return nil, core.InputErrorf("natsUrls", "natsUrls[%d] contains a comma, which separates URLs in %s", i, ReaderNATSURLsEnv)
		case strings.ContainsFunc(u, unicode.IsControl):
			return nil, core.InputErrorf("natsUrls", "natsUrls[%d] contains a control character", i)
		}
	}
	return []EnvVar{
		{ReaderNATSURLsEnv, strings.Join(natsURLs, ",")},
		{ReaderNkeyFileEnv, nkeyFile},
		{ReaderClickHouseAddressEnv, clickHouseAddress},
		{ReaderClickHouseUserEnv, BusWriterUser},
	}, nil
}
