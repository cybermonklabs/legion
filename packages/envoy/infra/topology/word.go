package topology

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const (
	createWordPrefix = "create:"
	createWordAll    = "all"
)

// createWord is ENVOY_COPIED_BUCKET_REPAIR's create:<name>[,<name>]... or create:all: the stores and
// readers of the table that a deployment calls lost for good. A bucket goes by its bucket name, a stream
// by its stream name and a reader by its durable name.
type createWord struct {
	text  string
	all   bool
	names []string
}

func readCreateWord(value string) (createWord, bool) {
	list, ok := strings.CutPrefix(value, createWordPrefix)
	switch {
	case !ok:
		return createWord{}, false
	case list == createWordAll:
		return createWord{text: value, all: true}, true
	}
	return createWord{text: value, names: strings.Split(list, ",")}, true
}

func storeName(store topology.Store) string {
	switch {
	case store.Bucket != nil:
		return store.Bucket.Bucket
	case store.Object != nil:
		return store.Object.Bucket
	}
	return store.Name()
}

func (w createWord) undeclared(stores []topology.Store) []string {
	return slices.DeleteFunc(slices.Clone(w.names), func(name string) bool {
		return slices.ContainsFunc(stores, func(store topology.Store) bool {
			return storeName(store) == name ||
				slices.ContainsFunc(store.Consumers, func(consumer topology.Consumer) bool { return consumer.Config.Durable == name })
		})
	})
}

// created is the record's key of that name: what the runs of one word have made. A word that is done makes
// nothing again, so a store that is lost later under the same word is named as missing.
type created struct {
	Word string `json:"word"`
	// Made is each name before its create was sent, so that no store is made unnoted.
	Made []string `json:"made"`
	Done bool     `json:"done,omitempty"`
}

func createdBy(data map[string]string, word createWord) (created, error) {
	held := created{}
	if text, ok := data[createdKey]; ok {
		if err := json.Unmarshal([]byte(text), &held); err != nil {
			return created{}, fmt.Errorf("the record's key %s: %w", createdKey, err)
		}
	}
	if held.Word != word.text {
		held = created{Word: word.text}
	}
	held.Made = append([]string{}, held.Made...)
	return held, nil
}

// lostRun makes again what the run's word names (reconcile.Lost), and notes each name in the record first.
type lostRun struct {
	word   createWord
	stores []topology.Store
	record *runRecord
	conn   func() *attempt
}

func (l *lostRun) lost() *reconcile.Lost {
	return &reconcile.Lost{Covers: l.covers, Making: l.making, Stands: l.stands}
}

func (l *lostRun) name(stream string) string {
	i := slices.IndexFunc(l.stores, func(store topology.Store) bool { return store.Name() == stream })
	return storeName(l.stores[i])
}

func (l *lostRun) covers(stream, consumer string) bool {
	return l.word.all || slices.Contains(l.word.names, l.name(stream)) || consumer != "" && slices.Contains(l.word.names, consumer)
}

func (l *lostRun) making(ctx context.Context, stream, consumer string) error {
	name := consumer
	if name == "" {
		name = l.name(stream)
	}
	if slices.Contains(l.record.created.Made, name) {
		return nil
	}
	if err := l.record.note(ctx, name); err != nil {
		return fmt.Errorf("%s is not made, since the record could not name it first: %w", name, err)
	}
	return nil
}

// stands writes the privacy answer into a store that a run of the word has made: a listener reads an empty
// one as open, and what was private before the loss may still be. An answer of Dispatch's stays.
func (l *lostRun) stands(ctx context.Context, stream string) error {
	if l.name(stream) != bus.PrivacyAnswerBucket || !slices.Contains(l.record.created.Made, bus.PrivacyAnswerBucket) {
		return nil
	}
	if err := writeRestricted(ctx, l.conn(), stream); err != nil {
		return fmt.Errorf("write %s into %s, made again after a loss: %w", bus.PrivacyAnswerRestricted, stream, err)
	}
	return nil
}

func writeRestricted(ctx context.Context, conn *attempt, stream string) error {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	subject := "$KV." + bus.PrivacyAnswerBucket + "." + bus.PrivacyAnswerKey
	answer, err := conn.RequestMsgWithContext(ctx, &nats.Msg{
		Subject: subject,
		Header:  nats.Header{nats.ExpectedLastSubjSeqHdr: {"0"}},
		Data:    []byte(bus.PrivacyAnswerRestricted),
	})
	if err != nil {
		return err
	}
	var stored struct {
		Stream string         `json:"stream"`
		Error  *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &stored); err != nil {
		return fmt.Errorf("decode the answer: %w", err)
	}
	switch {
	case stored.Error != nil:
		refusal := bus.ExpectedEmptyRefusal(stream, subject, stored.Error)
		if bus.IsCASConflict(refusal) {
			return nil
		}
		return refusal
	case stored.Stream != stream:
		return fmt.Errorf("the server answered %q", answer.Data)
	}
	return nil
}

// done reports whether nothing that the word covers is missing after a run that ended so, except what
// waits for its deny or its byte limit.
func (l *lostRun) done(ended outcome) bool {
	if len(ended.failure) > 0 {
		return false
	}
	return !slices.ContainsFunc(l.stores, func(store topology.Store) bool {
		name := store.Name()
		return slices.Contains(ended.unmade, name) && (l.covers(name, "") ||
			slices.ContainsFunc(store.Consumers, func(consumer topology.Consumer) bool { return l.covers(name, consumer.Config.Durable) }))
	})
}
