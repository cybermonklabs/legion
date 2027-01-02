package eventstore

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

func ReaderConfig() string {
	return string(eventstoreaccess.ReaderNkeyConfig)
}

// ReaderTokenConfig is the reader's configuration for a sign-in through the auth service's NATS callout:
// the user that ReaderNATSUserEnv names and, as its password, the platform token that ReaderNATSPasswordEnv
// holds. The reader reads both once, when it starts, so what renews the token restarts the reader.
func ReaderTokenConfig() string {
	return string(eventstoreaccess.ReaderConfig)
}

func ReaderArgs() []string {
	return []string{"run", ReaderConfigDir + "/" + ReaderConfigFile}
}

type EnvVar struct{ Name, Value string }

const (
	ReaderNATSURLsEnv          = "LEGION_READER_NATS_URLS"
	ReaderNkeyFileEnv          = "LEGION_READER_NATS_NKEY_FILE"
	ReaderNATSUserEnv          = "LEGION_READER_NATS_USER"
	ReaderNATSPasswordEnv      = "LEGION_READER_NATS_PASSWORD"
	ReaderClickHouseAddressEnv = "LEGION_READER_CLICKHOUSE_ADDRESS"
	ReaderClickHouseUserEnv    = "LEGION_READER_CLICKHOUSE_USER"
	ReaderPasswordEnv          = "LEGION_READER_CLICKHOUSE_PASSWORD"
)

func ReaderEnv(natsURLs []string, nkeyFile, clickHouseAddress string) ([]EnvVar, error) {
	urls, err := readerURLs(natsURLs)
	if err != nil {
		return nil, err
	}
	return []EnvVar{
		{ReaderNATSURLsEnv, urls},
		{ReaderNkeyFileEnv, nkeyFile},
		{ReaderClickHouseAddressEnv, clickHouseAddress},
		{ReaderClickHouseUserEnv, BusWriterUser},
	}, nil
}

// ReaderTokenEnv is the environment of ReaderTokenConfig but for the two passwords: the reader signs in to
// NATS as natscred.ClickHouseUser, which the auth service admits with a platform token of the account that
// its clickhouse entry lists. That entry, clickhouse/-/*=<account> in BROKER_NATS_SERVICES, needs a broker
// that has the clickhouse service kind; an older one takes every password of user clickhouse for a NATS user
// JWT and refuses the token. The platform sets ReaderNATSPasswordEnv from that token and ReaderPasswordEnv
// from the ClickHouse password. It refuses a URL that holds @, which the NATS client would read as a user
// name or password and present in place of the token, and a URL with no host, which it would dial on the
// reader's own machine.
func ReaderTokenEnv(natsURLs []string, clickHouseAddress string) ([]EnvVar, error) {
	urls, err := readerURLs(natsURLs)
	if err != nil {
		return nil, err
	}
	for i, u := range natsURLs {
		if strings.Contains(u, "@") {
			return nil, core.InputErrorf("natsUrls", "natsUrls[%d] carries a user name or password, which the NATS client would present in place of the reader's token (not echoed): give the URL without it", i)
		}
		if parsed, err := url.Parse(natsurl.Named([]string{strings.TrimSpace(u)})[0]); err == nil && parsed.Hostname() == "" {
			return nil, core.InputErrorf("natsUrls", "natsUrls[%d] names no host, which the NATS client would dial on the reader's own machine: give the hub's host", i)
		}
	}
	return []EnvVar{
		{ReaderNATSURLsEnv, urls},
		{ReaderNATSUserEnv, natscred.ClickHouseUser},
		{ReaderClickHouseAddressEnv, clickHouseAddress},
		{ReaderClickHouseUserEnv, BusWriterUser},
	}, nil
}

func readerURLs(natsURLs []string) (string, error) {
	if len(natsURLs) == 0 {
		return "", core.InputErrorf("natsUrls", "natsUrls needs at least one URL")
	}
	for i, u := range natsURLs {
		switch {
		case bus.HoldsSeed(u):
			return "", core.InputErrorf("natsUrls", "%w", core.SeedRefusal(fmt.Sprintf("natsUrls[%d]", i)))
		case strings.TrimSpace(u) == "":
			return "", core.InputErrorf("natsUrls", "natsUrls[%d] is empty", i)
		case strings.Contains(u, ","):
			return "", core.InputErrorf("natsUrls", "natsUrls[%d] contains a comma, which separates URLs in %s", i, ReaderNATSURLsEnv)
		case strings.ContainsFunc(u, unicode.IsControl):
			return "", core.InputErrorf("natsUrls", "natsUrls[%d] contains a control character", i)
		}
	}
	return strings.Join(natsURLs, ","), nil
}
