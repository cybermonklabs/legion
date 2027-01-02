package stores

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	replacedMaxNames   = 1_000
	lookMaxAlso        = 16
	notedLostMaxRanges = 256
	withheldMaxRanges  = 32

	// DutyMaxOpen is how many sessions a duty can name in Open.
	DutyMaxOpen = 100
)

// ErrRecordTooLarge refuses a value above the bound of its record kind, in each decoder and before each write.
var ErrRecordTooLarge = errors.New("stores: the value is too large for its record kind")

type recordKind struct {
	maxBytes int
	named    func(name string) bool
}

var recordKinds = map[string]recordKind{
	"session":  {maxBytes: 344_064, named: validSession},
	"replaced": {maxBytes: 300_000, named: validSession},
	"list":     {maxBytes: 258_048, named: validSession},
	"look":     {maxBytes: 4_096, named: validSession},
	"duty":     {maxBytes: 24_576, named: dutyName},
	"compare":  {maxBytes: 4_096, named: comparisonName},
}

func checkRecordsSettings(store bus.StreamInfo) error {
	config := store.Config
	oneCopyOfOneServer := config.Replicas == 1 && store.Cluster == ""
	if config.Storage != jetstream.FileStorage || config.Replicas != topology.Replicas && !oneCopyOfOneServer || config.MaxAge != 72*time.Hour ||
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
	kind, name, _ := strings.Cut(key, ".")
	if known, ok := recordKinds[kind]; !ok || !known.named(name) {
		return fmt.Errorf("stores: %q is not a session record key", key)
	}
	return checkKindSize(kind, body)
}

func checkKindSize(kind string, body []byte) error {
	if limit := recordKinds[kind].maxBytes; len(body) > limit {
		return fmt.Errorf("%w: %s value has %d bytes, limit %d", ErrRecordTooLarge, kind, len(body), limit)
	}
	return nil
}

func validSession(session string) bool {
	return len(session) <= exchange.MaxSessionBytes && native.ValidNativeSessionID(session)
}

func dutyName(name string) bool {
	return name == "backlog" || name == "renewal" || name == DutyLists || name == "looks"
}

func comparisonName(name string) bool { return name == DutyLists }
