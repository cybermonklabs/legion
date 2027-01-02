package topology

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	createWordPrefix = "create:"
	createWordAll    = "all"
)

// createWord is ENVOY_COPIED_BUCKET_REPAIR's create:<name>[,<name>]... or create:all: the stores and
// readers of the table that a run may make, empty. A bucket goes by its bucket name, a stream by its
// stream name and a reader by its durable name.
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

// storeName is the name by which a create word names store. A row can declare its bucket as a stream, for a
// setting that a bucket's own configuration lacks.
func storeName(store topology.Store) string {
	if store.Object != nil {
		return store.Object.Bucket
	}
	return strings.TrimPrefix(store.Name(), "KV_")
}

func declares(store topology.Store, name string) bool {
	return storeName(store) == name ||
		slices.ContainsFunc(store.Consumers, func(consumer topology.Consumer) bool { return consumer.Config.Durable == name })
}

func (w createWord) undeclared(stores []topology.Store) []string {
	return slices.DeleteFunc(slices.Clone(w.names), func(name string) bool {
		return slices.ContainsFunc(stores, func(store topology.Store) bool { return declares(store, name) })
	})
}

// ofRoleGroup reports whether stream is one of the role service's stores on the native servers. They are
// given up together, so create:all passes over them and only their names make them.
func ofRoleGroup(stream string) bool {
	servers, err := topology.ServersOf(stream)
	return err == nil && servers == topology.NativeServers && slices.Contains(natsgrant.RoleServiceStores(), stream)
}

// missingRepair is what a person does about a stream of stores that the hub lacks. No run can tell a store
// that its release has just added from one that is lost, so the text gives both.
func missingRepair(stores []topology.Store, stream string) string {
	if ofRoleGroup(stream) {
		return "it is one of the role service's stores, which are given up together: run envoy-role-service change-group --leases-lost --store-lost, which prints the value of " + bus.CopiedBucketRepairEnvVar + " that makes them"
	}
	name := stream
	if i := slices.IndexFunc(stores, func(store topology.Store) bool { return store.Name() == stream }); i >= 0 {
		name = storeName(stores[i])
	}
	return "if this release has just added it, name it in " + bus.CopiedBucketRepairEnvVar + " as " + createWordPrefix + name +
		"; if not, it is lost: bring it back from its copy, since " + createWordPrefix + " would make it empty (packages/envoy/infra/docs/nats-hub.md#recovery-of-the-hub)"
}

// created is the record's key of that name: what the runs of one word have made. A word that is done makes
// nothing again, so a store that is lost later under the same word is named as missing.
type created struct {
	Word string `json:"word"`
	// Made is each name before its create was sent, so that no store is made unnoted.
	Made []string `json:"made"`
	// Stood is each store of Made that the hub held when a run ended. One that is lost after that is named as
	// missing, also while the word still has another store to make.
	Stood []string `json:"stood,omitempty"`
	Done  bool     `json:"done,omitempty"`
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

// lostRun makes what the run's word names (reconcile.Lost), and notes each name in the record first.
type lostRun struct {
	word   createWord
	stores []topology.Store
	record *runRecord
	// stood is the record's Stood as the run found it.
	stood []string
}

func (l *lostRun) lost() *reconcile.Lost {
	return &reconcile.Lost{Covers: l.covers, Making: l.making}
}

func (l *lostRun) name(stream string) string {
	i := slices.IndexFunc(l.stores, func(store topology.Store) bool { return store.Name() == stream })
	return storeName(l.stores[i])
}

func (l *lostRun) covers(stream, consumer string) bool {
	if slices.Contains(l.stood, l.name(stream)) {
		return false
	}
	return l.word.all && !ofRoleGroup(stream) || slices.Contains(l.word.names, l.name(stream)) || consumer != "" && slices.Contains(l.word.names, consumer)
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

// after is what the record holds of the word once the run has ended so. A run that failed answers only for the
// stores that it made itself.
func (l *lostRun) after(ended outcome) created {
	word := l.record.created
	if word.Done = l.done(ended); word.Done {
		word.Stood = nil
		return word
	}
	for _, store := range l.stores {
		name := storeName(store)
		stands := !slices.Contains(ended.unmade, store.Name()) && (len(ended.failure) == 0 || slices.Contains(ended.made, store.Name()))
		if stands && slices.Contains(word.Made, name) && !slices.Contains(word.Stood, name) {
			word.Stood = append(word.Stood, name)
		}
	}
	return word
}

// done reports whether nothing that the word covers is missing after a run that ended so, except what
// waits for its byte limit.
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
