package consumernames

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nats-io/nats.go/jetstream"
)

const LogicalMetadataKey = "envoy.logical"

const StreamIdentityMetadataKey = "envoy_stream_id"

const NotificationStream = "ENVOY_NOTIFICATIONS"

func StreamIdentity(info *jetstream.StreamInfo) string {
	if info == nil {
		return ""
	}
	return info.Config.Metadata[StreamIdentityMetadataKey]
}

const (
	CutoverDone       = "done"
	CutoverRolledBack = "rolled_back"
)

type OpKind string

const (
	OpCreate  OpKind = "create"
	OpReplace OpKind = "replace"
	OpDelete  OpKind = "delete"
)

type Native string

const (
	NativeNew Native = "new"
	NativeAll Native = "all"
)

type Record struct {
	Key       string      `json:"key"`
	Current   string      `json:"current,omitempty"`
	Op        *Op         `json:"op,omitempty"`
	Start     uint64      `json:"start,omitempty"`
	LastFloor *Floor      `json:"last_floor,omitempty"`
	Retired   []string    `json:"retired,omitempty"`
	Abandoned []Abandoned `json:"abandoned,omitempty"`
	Restore   *Restore    `json:"restore,omitempty"`
}

type Abandoned struct {
	Name  string    `json:"name"`
	Until time.Time `json:"until"`
}

type Op struct {
	Kind          OpKind        `json:"kind"`
	Owner         string        `json:"owner,omitempty"`
	Candidate     string        `json:"candidate,omitempty"`
	Old           string        `json:"old,omitempty"`
	FloorRecorded bool          `json:"floor_recorded,omitempty"`
	StartPending  bool          `json:"start_pending,omitempty"`
	CreateWithin  time.Duration `json:"create_within,omitempty"`
	Native        Native        `json:"native,omitempty"`
	ReservedAt    time.Time     `json:"reserved_at"`
}

type Floor struct {
	Floor    uint64 `json:"floor"`
	Name     string `json:"name"`
	StreamID string `json:"stream_id"`
}

type Restore struct {
	Target string `json:"target"`
	Start  uint64 `json:"start"`
	Phase  string `json:"phase"`
}

func (r Record) clone() Record {
	c := r
	if r.Op != nil {
		op := *r.Op
		c.Op = &op
	}
	if r.LastFloor != nil {
		floor := *r.LastFloor
		c.LastFloor = &floor
	}
	if r.Restore != nil {
		restore := *r.Restore
		c.Restore = &restore
	}
	c.Retired = slices.Clone(r.Retired)
	c.Abandoned = slices.Clone(r.Abandoned)
	return c
}

func (r Record) retire(names ...string) Record {
	for _, name := range names {
		if name != "" && !slices.Contains(r.Retired, name) {
			r.Retired = append(slices.Clone(r.Retired), name)
		}
	}
	return r
}

func (r Record) abandon(candidate string, until time.Time) Record {
	if candidate == "" {
		return r
	}
	r = r.retire(candidate)
	r.Abandoned = append(slices.DeleteFunc(slices.Clone(r.Abandoned), func(a Abandoned) bool { return a.Name == candidate }),
		Abandoned{Name: candidate, Until: until})
	return r
}

func (r Record) DropRetired(name string, deleted bool, now time.Time) (Record, bool) {
	return r.dropRetired(name, deleted, now, defaultSettleAge)
}

func (r Record) dropRetired(name string, deleted bool, now time.Time, skew time.Duration) (Record, bool) {
	if !slices.Contains(r.Retired, name) {
		return r, false
	}
	if until, ok := r.abandonedUntil(name); ok && !deleted && now.Before(until.Add(skew)) {
		return r, false
	}
	r.Retired = slices.DeleteFunc(slices.Clone(r.Retired), func(retired string) bool { return retired == name })
	if len(r.Retired) == 0 {
		r.Retired = nil
	}
	r.Abandoned = slices.DeleteFunc(slices.Clone(r.Abandoned), func(a Abandoned) bool { return a.Name == name })
	if len(r.Abandoned) == 0 {
		r.Abandoned = nil
	}
	return r, true
}

func (r Record) abandonedUntil(name string) (time.Time, bool) {
	for _, a := range r.Abandoned {
		if a.Name == name {
			return a.Until, true
		}
	}
	return time.Time{}, false
}

const (
	SessionFamily      = "session"
	DispatchFamily     = "dispatch"
	daemonFamilyPrefix = "daemon/"
)

func DaemonFamily(project string) (string, error) {
	family := daemonFamilyPrefix + project
	if err := CheckStoreFamily(family); err != nil {
		return "", err
	}
	return family, nil
}

func CheckStoreFamily(family string) error {
	if !storeFamily(family) {
		return fmt.Errorf("%w: %q is none of %s, %s or %s<project>, with a project that is not empty and holds no '/', white space or control character",
			ErrInvalidFamily, family, SessionFamily, DispatchFamily, daemonFamilyPrefix)
	}
	return nil
}

type StoreState struct {
	Key          string   `json:"key"`
	Family       string   `json:"family"`
	Cutover      string   `json:"cutover,omitempty"`
	Boundary     uint64   `json:"boundary,omitempty"`
	StreamID     string   `json:"stream_id,omitempty"`
	ReplayFrom   uint64   `json:"replay_from,omitempty"`
	Orphans      []string `json:"orphans,omitempty"`
	BackupSHA256 string   `json:"backup_sha256,omitempty"`
	Hold         string   `json:"hold,omitempty"`
}

func ownSentinel(state StoreState, key, family string) (StoreState, error) {
	switch state.Family {
	case "":
		state.Family = family
	case family:
	default:
		return StoreState{}, fmt.Errorf("%w: a sentinel of the family %q cannot be written as the %q store's", ErrSentinelFamily, state.Family, family)
	}
	state.Key = key
	return state, nil
}

func EncodeSentinel(state StoreState, key, family string) ([]byte, error) {
	state, err := ownSentinel(state, key, family)
	if err != nil {
		return nil, err
	}
	return json.Marshal(state)
}

type Store interface {
	State(ctx context.Context) (StoreState, error)
	Read(ctx context.Context, logical string) (Record, uint64, error)
	Write(ctx context.Context, logical string, record Record, revision uint64) (uint64, error)
}

type Server interface {
	Info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error)
	Delete(ctx context.Context, name string) (bool, error)
}

type Start struct {
	Seq    uint64
	Native Native
}

type CreateFunc func(ctx context.Context, name string, start Start) (*jetstream.ConsumerInfo, error)

var (
	ErrCutoverNotRun      = errors.New("consumer names: the cutover has not run")
	ErrNoStore            = errors.New("consumer names: the selection store is missing")
	ErrNoSentinel         = errors.New("consumer names: the selection store's sentinel is missing")
	ErrMalformedSentinel  = errors.New("consumer names: the selection store's sentinel key holds no sentinel of its own")
	ErrRecordDeleted      = errors.New("consumer names: the selection record was deleted")
	ErrMalformedRecord    = errors.New("consumer names: the key holds no selection record of its own")
	ErrNoRecord           = errors.New("consumer names: no selection record")
	ErrConflict           = errors.New("consumer names: the selection record changed under the write")
	ErrNoSafeStart        = errors.New("consumer names: no safe start is known")
	ErrNotFound           = errors.New("consumer names: no such consumer")
	ErrConsumerLimit      = errors.New("consumer names: the stream holds as many consumers as its max_consumers allows")
	ErrInvalidKey         = errors.New("consumer names: a logical name no consumer can be named after")
	ErrKeyTooLong         = errors.New("consumer name is too long, maximum allowed is 255")
	ErrBusy               = errors.New("consumer names: another process's operation is in flight")
	ErrSentinelFamily     = errors.New("consumer names: the sentinel names another store's family")
	ErrInvalidFamily      = errors.New("consumer names: no store keeps that family")
	ErrUnexpectedConsumer = errors.New("consumer names: the consumer is not as its family creates it")
)

// ErrWriteUnknown is a store's answer to a record's first write, at revision 0, when it refused the
// write and a read after the refusal finds no record. The write did not land, and no other writer
// is known to have won, so it never matches ErrConflict; the writer reads the record again.
var ErrWriteUnknown = errors.New("consumer names: the store refused the record's first write, and holds no record after it")

func IsSelectionStateLost(err error) bool {
	return errors.Is(err, ErrNoStore) || errors.Is(err, ErrNoSentinel) || errors.Is(err, ErrMalformedSentinel) ||
		errors.Is(err, ErrRecordDeleted) || errors.Is(err, ErrMalformedRecord)
}

func DecodeRecord(key string, data []byte) (Record, error) {
	var record Record
	if err := decodeStrict(data, &record); err != nil {
		return Record{}, fmt.Errorf("%w: %w", ErrMalformedRecord, err)
	}
	if err := record.check(key); err != nil {
		return Record{}, fmt.Errorf("%w: %w", ErrMalformedRecord, err)
	}
	return record, nil
}

func EncodeRecord(record Record) ([]byte, error) {
	if err := record.check(record.Key); err != nil {
		return nil, fmt.Errorf("%w: the record of %s is not written: %w", ErrMalformedRecord, record.Key, err)
	}
	return json.Marshal(record)
}

func DecodeSentinel(key, family string, data []byte) (StoreState, error) {
	var state StoreState
	if err := decodeStrict(data, &state); err != nil {
		return StoreState{}, fmt.Errorf("%w: %w", ErrMalformedSentinel, err)
	}
	if err := state.check(key, family); err != nil {
		return StoreState{}, fmt.Errorf("%w: %w", ErrMalformedSentinel, err)
	}
	return state, nil
}

func DecodeKVValue(key string, data []byte) (record Record, state StoreState, isSentinel bool, err error) {
	if key == SentinelKey {
		if state, err = DecodeSentinel(key, SessionFamily, data); err != nil {
			return Record{}, StoreState{}, true, fmt.Errorf("consumer names: the key %s: %w", key, err)
		}
		return Record{}, state, true, nil
	}
	if record, err = DecodeRecord(key, data); err != nil {
		return Record{}, StoreState{}, false, fmt.Errorf("consumer names: the key %s: %w", key, err)
	}
	return record, StoreState{}, false, nil
}

func decodeStrict(data []byte, v any) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("the value is no JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("the value holds more after its JSON object")
	}
	return nil
}

func consumerName(name string) bool {
	return name != "" && len(name) <= 255 && !refusedNameChars(name)
}

func refusedNameChars(s string) bool {
	return strings.ContainsAny(s, `.*>/\`) || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

func (r Record) check(key string) error {
	if r.Key != key {
		return fmt.Errorf("its key is %q, not %q", r.Key, key)
	}
	if r.Current != "" && !consumerName(r.Current) {
		return fmt.Errorf("its current %q names no consumer", r.Current)
	}
	if r.Op != nil {
		if err := r.Op.check(); err != nil {
			return err
		}
	}
	if r.LastFloor != nil && !consumerName(r.LastFloor.Name) {
		return fmt.Errorf("its last floor's name %q names no consumer", r.LastFloor.Name)
	}
	for _, name := range r.Retired {
		if !consumerName(name) {
			return fmt.Errorf("its retired name %q names no consumer", name)
		}
	}
	for _, a := range r.Abandoned {
		if !slices.Contains(r.Retired, a.Name) || a.Until.IsZero() {
			return fmt.Errorf("its abandoned candidate %+v is no retired name with a time", a)
		}
	}
	if r.Restore != nil && (!consumerName(r.Restore.Target) || r.Restore.Phase == "") {
		return fmt.Errorf("its restore %+v names no target or no phase", *r.Restore)
	}
	return nil
}

func (op Op) check() error {
	switch {
	case op.ReservedAt.IsZero():
		return fmt.Errorf("its %s operation was reserved at no time", op.Kind)
	case op.Native != "" && op.Native != NativeNew && op.Native != NativeAll:
		return fmt.Errorf("its operation keeps the native policy %q, which is none", op.Native)
	case op.CreateWithin < 0:
		return fmt.Errorf("its operation's create bound %s is negative", op.CreateWithin)
	}
	switch op.Kind {
	case OpCreate:
		if !consumerName(op.Candidate) {
			return fmt.Errorf("its create's candidate %q names no consumer", op.Candidate)
		}
	case OpReplace:
		if !consumerName(op.Candidate) || !consumerName(op.Old) {
			return fmt.Errorf("its replace of %q by %q names no consumer", op.Old, op.Candidate)
		}
	case OpDelete:
		if !consumerName(op.Old) {
			return fmt.Errorf("its delete of %q names no consumer", op.Old)
		}
	default:
		return fmt.Errorf("its operation is of the kind %q, which is none", op.Kind)
	}
	return nil
}

func (s StoreState) check(key, family string) error {
	if s.Key != key {
		return fmt.Errorf("its key is %q, not %q", s.Key, key)
	}
	if !storeFamily(s.Family) {
		return fmt.Errorf("its family %q is none of %s, %s or %s<project>", s.Family, SessionFamily, DispatchFamily, daemonFamilyPrefix)
	}
	if s.Family != family {
		return fmt.Errorf("%w: it names the family %q, not %q", ErrSentinelFamily, s.Family, family)
	}
	if s.Cutover != "" && s.Cutover != CutoverDone && s.Cutover != CutoverRolledBack {
		return fmt.Errorf("its cutover marker %q is none", s.Cutover)
	}
	for _, name := range s.Orphans {
		if !consumerName(name) {
			return fmt.Errorf("its orphan %q names no consumer", name)
		}
	}
	return nil
}

func storeFamily(family string) bool {
	if family == SessionFamily || family == DispatchFamily {
		return true
	}
	project, ok := strings.CutPrefix(family, daemonFamilyPrefix)
	return ok && project != "" && !strings.ContainsFunc(project, func(r rune) bool { return r == '/' || unicode.IsSpace(r) || unicode.IsControl(r) })
}

func Admit(state StoreState) error {
	if state.Cutover != CutoverDone {
		return ErrCutoverNotRun
	}
	return nil
}

const maxFixedNameKey = 253

const durableKeyPrefix = "durable."

func DurableKey(durable string) string {
	var key strings.Builder
	key.WriteString(durableKeyPrefix)
	for i := range len(durable) {
		switch c := durable[i]; {
		case c == '-' || c == '_' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9'):
			key.WriteByte(c)
		default:
			fmt.Fprintf(&key, "=%02X", c)
		}
	}
	return key.String()
}

func CheckDurableKey(key string) error {
	if durable, ok := durableOfKey(key); !ok || durable == "" || DurableKey(durable) != key {
		return fmt.Errorf("%w: %q is no durable's key", ErrInvalidKey, key)
	}
	return nil
}

func CheckKey(logical string) error {
	if logical == "" || refusedNameChars(logical) {
		return fmt.Errorf("%w: %q", ErrInvalidKey, logical)
	}
	if len(logical) > maxFixedNameKey {
		return fmt.Errorf("create consumer s-%s: %w (10102)", logical, ErrKeyTooLong)
	}
	return nil
}

func FreshName(prefix string) string {
	return prefix + "~" + freshSuffix()
}

const freshAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

const FreshSuffixLength = 22

func freshSuffix() string {
	var suffix [FreshSuffixLength]byte
	var random [32]byte
	for n := 0; n < len(suffix); {
		_, _ = rand.Read(random[:])
		for _, b := range random {
			if b >= 4*byte(len(freshAlphabet)) {
				continue
			}
			suffix[n] = freshAlphabet[int(b)%len(freshAlphabet)]
			if n++; n == len(suffix) {
				break
			}
		}
	}
	return string(suffix[:])
}

func LogicalOf(physical string) string {
	if i := strings.LastIndexByte(physical, '~'); i >= 0 {
		return physical[:i]
	}
	return physical
}
