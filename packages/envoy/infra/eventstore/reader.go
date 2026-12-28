package eventstore

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

func ReaderConfig() string {
	return string(telemetry.ReaderNkeyConfig)
}

func ReaderArgs() []string {
	return []string{"run", ReaderConfigDir + "/" + ReaderConfigFile}
}

type EnvVar struct{ Name, Value string }

const (
	ReaderNATSURLsEnv          = "LEGION_READER_NATS_URLS"
	ReaderNkeyFileEnv          = "LEGION_READER_NATS_NKEY_FILE"
	ReaderClickHouseAddressEnv = "LEGION_READER_CLICKHOUSE_ADDRESS"
	ReaderClickHouseUserEnv    = "LEGION_READER_CLICKHOUSE_USER"
	ReaderPasswordEnv          = "LEGION_READER_CLICKHOUSE_PASSWORD"
)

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
