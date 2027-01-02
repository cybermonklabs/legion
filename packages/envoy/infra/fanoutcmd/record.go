package fanoutcmd

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// ownEntry is the key of the command's own entry, which names neither a server nor a store: so it marks a
// run that is not over, and no comparison may end it.
const ownEntry = topology.ByCompare + ".fanout-sign"

// wrongEntry comes before a server's name in the key of the entry that the command writes for it. It is a
// person's entry: a comparison finds such a server equal to the others, since it compares no message. The
// key is not that of an entry which a person writes for the server's disk.
const wrongEntry = topology.ByPerson + ".fanout-sign."

// record is topology.LackingServers in the namespace of one set of servers. servers are those of the set,
// the only ones that an entry there may name. The zero record is for servers outside Kubernetes, where nobody
// reads one: it holds no entry and takes none.
type record struct {
	client    kubernetes.Interface
	namespace string
	servers   []string
}

// entries is one reading of the record, without the entries that are marked as explained.
type entries struct {
	object *corev1.ConfigMap
	stand  map[string]topology.LackingEntry
}

func (r record) String() string {
	return topology.LackingServers + " in the namespace " + r.namespace
}

// read refuses a record that it cannot read or understand whole, since an entry that nobody understands
// can name any server.
func (r record) read(ctx context.Context) (entries, error) {
	if r.client == nil {
		return entries{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	object, err := r.client.CoreV1().ConfigMaps(r.namespace).Get(ctx, topology.LackingServers, metav1.GetOptions{})
	if err != nil {
		return entries{}, fmt.Errorf("it is unknown which servers lack messages: read %s: %w", r, kubeclient.WithoutAddress(err))
	}
	if object.Data == nil {
		object.Data = map[string]string{}
	}
	if _, err := topology.StopsRestarts(object.Data, r.servers); err != nil {
		return entries{}, fmt.Errorf("it is unknown which servers lack messages, by %s: %w", r, err)
	}
	found := entries{object: object, stand: map[string]topology.LackingEntry{}}
	for key, value := range object.Data {
		if key == topology.LackingPresenceKey {
			continue
		}
		entry, err := topology.ReadLackingEntry(value, r.servers)
		if err != nil {
			return entries{}, fmt.Errorf("it is unknown which servers lack messages, by %s: the entry %q: %w", r, key, err)
		}
		if entry.Explained == nil {
			found.stand[key] = entry
		}
	}
	return found, nil
}

// against gives the entries of the record of s that count, and the servers that they name. One without a
// server counts unless all its stores stand on the other set.
func (e entries) against(s *side) (keys, named []string) {
	for _, key := range slices.Sorted(maps.Keys(e.stand)) {
		entry := e.stand[key]
		switch {
		case key == ownEntry:
			continue
		case entry.Server != "":
			named = append(named, entry.Server)
		case len(entry.Stores) != 0 && !slices.ContainsFunc(entry.Stores, s.mayHold):
			continue
		}
		keys = append(keys, key)
	}
	return keys, named
}

// begin writes the command's own entry. Where the entry of an interrupted run stands, it keeps the time
// since when it stands.
func (r record) begin(ctx context.Context, entry topology.LackingEntry) error {
	return r.change(ctx, func(found entries) (bool, error) {
		if own, stands := found.stand[ownEntry]; stands {
			entry.Since = own.Since
		}
		value, err := topology.WriteLackingEntry(entry, r.servers)
		if err != nil || found.object.Data[ownEntry] == value {
			return false, err
		}
		found.object.Data[ownEntry] = value
		return true, nil
	})
}

// end takes the command's own entry out where isOver says so of it, writes the entries of wrong in the same
// write, and gives the record as it stands then. An entry that stands for such a server gains the streams.
func (r record) end(ctx context.Context, isOver func(own topology.LackingEntry) bool, wrong []topology.LackingEntry) (last entries, err error) {
	err = r.change(ctx, func(found entries) (changed bool, err error) {
		last = found
		if own, stands := found.stand[ownEntry]; stands && isOver(own) {
			delete(found.object.Data, ownEntry)
			delete(found.stand, ownEntry)
			changed = true
		}
		for _, entry := range wrong {
			key := wrongEntry + entry.Server
			if old, stands := found.stand[key]; stands {
				entry.Since, entry.Stores = old.Since, withEach(old.Stores, entry.Stores...)
				entry.Note = strings.TrimPrefix(old.Note+"; "+entry.Note, "; ")
			}
			if found.object.Data[key], err = topology.WriteLackingEntry(entry, r.servers); err != nil {
				return false, err
			}
			found.stand[key], changed = entry, true
		}
		return changed, nil
	})
	return last, err
}

func (r record) change(ctx context.Context, edit func(entries) (bool, error)) error {
	if r.client == nil {
		return nil
	}
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		found, err := r.read(ctx)
		if err != nil {
			return err
		}
		if changed, err := edit(found); err != nil || !changed {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
		defer cancel()
		if _, err = r.client.CoreV1().ConfigMaps(r.namespace).Update(ctx, found.object, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("write %s: %w", r, kubeclient.WithoutAddress(err))
		}
		return nil
	})
}

// found is the command's line about server, which showed a wrong message where another showed the right one.
func (r record) found(server string) string {
	if r.client == nil {
		return server + " showed a wrong message where another server shows the right one: repair its store, then run the command again"
	}
	return fmt.Sprintf("%s: the entry %s%s names a server that showed a wrong message", r, wrongEntry, server)
}

// left adds to err, which kept a run from its end, that the command's own entry stays for it.
func (r record) left(err error) error {
	if r.client == nil || err == nil {
		return err
	}
	return fmt.Errorf("the entry %s stays in %s: %w", ownEntry, r, err)
}

// declaredServers are the names of the servers of a StatefulSet.
func declaredServers(ctx context.Context, client kubernetes.Interface, namespace, statefulSet string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	held, err := client.AppsV1().StatefulSets(namespace).Get(ctx, statefulSet, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read the StatefulSet %s in the namespace %s: %w", statefulSet, namespace, kubeclient.WithoutAddress(err))
	}
	first, count := kubeclient.DeclaredRange(held)
	return kubeclient.DeclaredServers(statefulSet, first, count), nil
}

func ownEntryAt(since, freezeEnds time.Time) topology.LackingEntry {
	entry := topology.LackingEntry{By: topology.ByCompare, Since: since.UTC().Truncate(time.Second), Note: "envoy-infra fanout sign lets the servers lead in turn"}
	if !freezeEnds.IsZero() {
		entry.Note += "; the operator's freeze ends at " + freezeEnds.UTC().Format(time.RFC3339)
	}
	return entry
}
