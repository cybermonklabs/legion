package stores

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	sessionMaxBytes  = 344_064
	replacedMaxBytes = 300_000
	listMaxBytes     = 258_048
	controlMaxBytes  = 4_096

	replacedMaxNames   = 1_000
	lookMaxAlso        = 16
	notedLostMaxRanges = 256
)

func checkRecordsSettings(config jetstream.StreamConfig) error {
	if config.Storage != jetstream.FileStorage || config.Replicas != 3 || config.MaxAge != 72*time.Hour ||
		config.MaxMsgsPerSubject != 1 || config.MaxMsgSize != topology.SessionRecordsMaxValueBytes || config.Discard != jetstream.DiscardNew ||
		config.AllowRollup || config.AllowMsgTTL || config.AllowAtomicPublish || config.AllowBatchPublish || config.AllowDirect ||
		config.Mirror != nil || len(config.Sources) != 0 || config.Retention != jetstream.LimitsPolicy || config.MaxMsgs != -1 || !config.DenyDelete {
		return ErrRecordsSettings
	}
	return nil
}

func recordKey(kind, session string) (string, error) {
	if !validSession(session) {
		return "", fmt.Errorf("stores: %q is not a native session id", session)
	}
	return kind + "." + session, nil
}

func keyKind(key, kind string) error {
	if !strings.HasPrefix(key, kind+".") {
		return errors.New("stores: reading belongs to another record kind")
	}
	return checkRecordSize(key, nil)
}

func checkRecordSize(key string, body []byte) error {
	kind, suffix, _ := strings.Cut(key, ".")
	limit, named := controlMaxBytes, false
	switch kind {
	case "session":
		limit, named = sessionMaxBytes, validSession(suffix)
	case "replaced":
		limit, named = replacedMaxBytes, validSession(suffix)
	case "list":
		limit, named = listMaxBytes, validSession(suffix)
	case "look":
		named = validSession(suffix)
	case "duty":
		named = suffix == "backlog" || suffix == "renewal" || suffix == "lists" || suffix == "looks"
	case "compare":
		named = suffix == "lists"
	}
	if !named {
		return fmt.Errorf("stores: %q is not a session record key", key)
	}
	if len(body) > limit {
		return fmt.Errorf("stores: %s would exceed %d bytes; no value was written", key, limit)
	}
	return nil
}

func validSession(session string) bool {
	return len(session) <= exchange.MaxSessionBytes && native.ValidNativeSessionID(session)
}
