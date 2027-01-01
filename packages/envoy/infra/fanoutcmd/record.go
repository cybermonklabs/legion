package fanoutcmd

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

// ownEntry is the key of the command's own entry, which names neither a server nor a store: so it marks a
// run that is not over, and no comparison may end it.
const ownEntry = topology.ByCompare + ".fanout-sign"

// record is topology.LackingServers in the hub's namespace. servers are those that an entry may name.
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

// read refuses a record that it cannot read or understand whole, since an entry that nobody understands
// can name any server.
func (r record) read(ctx context.Context) (entries, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	object, err := r.client.CoreV1().ConfigMaps(r.namespace).Get(ctx, topology.LackingServers, metav1.GetOptions{})
	if err != nil {
		return entries{}, fmt.Errorf("it is unknown which servers lack messages: read %s: %w", topology.LackingServers, kubeclient.WithoutAddress(err))
	}
	if _, err := topology.StopsRestarts(object.Data, r.servers); err != nil {
		return entries{}, fmt.Errorf("it is unknown which servers lack messages: %w", err)
	}
	found := entries{object: object, stand: map[string]topology.LackingEntry{}}
	for key, value := range object.Data {
		if key == topology.LackingPresenceKey {
			continue
		}
		entry, err := topology.ReadLackingEntry(value, r.servers)
		if err != nil {
			return entries{}, fmt.Errorf("it is unknown which servers lack messages: the entry %q: %w", key, err)
		}
		if entry.Explained == nil {
			found.stand[key] = entry
		}
	}
	return found, nil
}

// against gives the entries that count for the servers of s, and those of its servers that they name. An
// entry that names neither a server nor a store counts everywhere, and so does one with a store of which
// nobody knows where it stands.
func (e entries) against(s *side) (keys, named []string) {
	for _, key := range slices.Sorted(maps.Keys(e.stand)) {
		entry := e.stand[key]
		switch {
		case key == ownEntry:
			continue
		case entry.Server != "":
			if !slices.Contains(s.servers, entry.Server) {
				continue
			}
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
		if found.object.Data == nil {
			found.object.Data = map[string]string{}
		}
		found.object.Data[ownEntry] = value
		return true, nil
	})
}

// end takes the command's own entry out, and gives the record as it stood then.
func (r record) end(ctx context.Context) (last entries, err error) {
	err = r.change(ctx, func(found entries) (bool, error) {
		last = found
		_, stands := found.object.Data[ownEntry]
		delete(found.object.Data, ownEntry)
		return stands, nil
	})
	return last, err
}

func (r record) change(ctx context.Context, edit func(entries) (bool, error)) error {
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
			return fmt.Errorf("write %s: %w", topology.LackingServers, kubeclient.WithoutAddress(err))
		}
		return nil
	})
}

// declaredServers are the names of the servers of the hub's StatefulSet.
func declaredServers(ctx context.Context, client kubernetes.Interface, namespace, statefulSet string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	held, err := client.AppsV1().StatefulSets(namespace).Get(ctx, statefulSet, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read the StatefulSet %s: %w", statefulSet, kubeclient.WithoutAddress(err))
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
