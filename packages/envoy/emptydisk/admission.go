// Package emptydisk admits a fresh JetStream metadata disk before nats-server starts.
package emptydisk

import (
	"context"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/sjawhar/envoy/hubcompare"
	"github.com/sjawhar/envoy/topology"
)

// PermissionConfigMap is the hub-namespace ConfigMap of temporary empty-disk permissions.
const PermissionConfigMap = "envoy-empty-disks"

// PermissionDataKey is the only permission ConfigMap data key, containing one Permissions object.
const PermissionDataKey = "permissions.json"

// InitContainerName distinguishes empty-disk admission from any other readiness failure.
const InitContainerName = "envoy-empty-disk"

// WaitingMessage is the fixed log message while an empty metadata disk is held outside the hub.
const WaitingMessage = "envoy_empty_disk_waiting"

// AlarmMessage is the fixed log message after an empty metadata disk has waited ten minutes.
const AlarmMessage = "envoy_empty_disk_alarm"

// Permissions grants each exact server name admission until its RFC3339 timestamp.
type Permissions struct {
	Servers map[string]time.Time `json:"servers"`
}

func (p Permissions) check() error {
	if p.Servers == nil {
		return errors.New("permissions requires a servers object")
	}
	for server, expiry := range p.Servers {
		if server == "" || expiry.IsZero() {
			return errors.New("permission requires a server name and expiry")
		}
	}
	return nil
}

// EncodePermissions serializes the shared permission contract for deployment and recovery writers.
func EncodePermissions(p Permissions) ([]byte, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	return json.Marshal(p, json.Deterministic(true))
}

// DecodePermissions refuses unknown fields, duplicate keys and invalid server expiries.
func DecodePermissions(data []byte) (Permissions, error) {
	var p Permissions
	if err := json.Unmarshal(data, &p, json.RejectUnknownMembers(true)); err != nil {
		return Permissions{}, err
	}
	if err := p.check(); err != nil {
		return Permissions{}, err
	}
	return p, nil
}

// Allows accepts only the named server's unexpired permission at most one hour ahead.
func (p Permissions) Allows(server string, now time.Time) bool {
	expiry, exists := p.Servers[server]
	return exists && expiry.After(now) && !expiry.After(now.Add(time.Hour))
}

// HasMetadata checks NATS's persisted metadata peer state under its configured store root.
// NATS appends jetstream and places metadata under its system account's _js_/_meta_ directory.
func HasMetadata(storeRoot string) (bool, error) {
	accounts, err := os.ReadDir(filepath.Join(storeRoot, "jetstream"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, account := range accounts {
		if !account.IsDir() {
			continue
		}
		file, err := os.Open(filepath.Join(storeRoot, "jetstream", account.Name(), "_js_", "_meta_", "peers.idx"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		var header [8]byte
		_, readErr := io.ReadFull(file, header[:])
		state, statErr := file.Stat()
		closeErr := file.Close()
		if readErr != nil {
			continue
		}
		if err := errors.Join(statErr, closeErr); err != nil {
			return false, err
		}
		peers := uint64(binary.LittleEndian.Uint32(header[4:]))
		if state.Mode().IsRegular() && uint64(state.Size()) >= 8+8*peers {
			return true, nil
		}
	}
	return false, nil
}

// Evidence is one permission, lacking-server and peer-monitor reading.
// A nil Lacking map means that the external object was not readable.
type Evidence struct {
	Permissions Permissions
	Lacking     map[string]string
	Peers       []hubcompare.Snapshot
}

// Source reads the mounted admission objects and each peer's own monitoring endpoints.
type Source interface {
	Read(context.Context) (Evidence, error)
}

// Admission retains current-group and local-store passes for the same two peer processes.
type Admission struct {
	comparison hubcompare.Comparison
	current    hubcompare.Current
}

// Reset cancels every accumulated pass.
func (a *Admission) Reset() { a.comparison.Reset(); a.current.Reset() }

// Observe permits an exact temporary permission, or two healthy, whole and current peer disks.
func (a *Admission) Observe(now time.Time, server string, servers []string, evidence Evidence) []string {
	if evidence.Permissions.Allows(server, now) {
		return nil
	}
	if len(servers) != 3 || !slices.Contains(servers, server) {
		a.Reset()
		return []string{"three hub server names including this server are required"}
	}
	peers := make([]string, 0, 2)
	for _, name := range servers {
		if name != server && !slices.Contains(peers, name) {
			peers = append(peers, name)
		}
	}
	if len(peers) != 2 {
		a.Reset()
		return []string{"hub server names must be distinct"}
	}
	if evidence.Lacking == nil {
		a.Reset()
		return []string{topology.LackingServers + " is unavailable"}
	}
	var unmet []string
	for key, value := range evidence.Lacking {
		entry, err := topology.ReadLackingEntry(value, servers)
		if err != nil {
			unmet = append(unmet, fmt.Sprintf("%s entry %s: %v", topology.LackingServers, key, err))
			continue
		}
		if entry.Explained == nil && slices.Contains(peers, entry.Server) {
			unmet = append(unmet, entry.Server+": named by "+topology.LackingServers+"/"+key)
		}
	}
	if len(unmet) != 0 {
		a.Reset()
		slices.Sort(unmet)
		return unmet
	}
	if len(evidence.Peers) != 2 {
		a.Reset()
		return []string{"both other servers' monitoring is required"}
	}
	byName := make(map[string]hubcompare.Snapshot, 2)
	for _, snapshot := range evidence.Peers {
		byName[snapshot.Reading.Server] = snapshot
	}
	left, haveLeft := byName[peers[0]]
	right, haveRight := byName[peers[1]]
	if !haveLeft || !haveRight {
		a.Reset()
		return []string{"monitor readings do not name both other servers"}
	}
	unmet = append(unmet, a.current.Observe(evidence.Peers, peers)...)
	unmet = append(unmet, hubcompare.UnmetText(a.comparison.Observe(now, left.Reading, right.Reading))...)
	slices.Sort(unmet)
	return unmet
}

// Gate runs before nats-server and changes no disk, permission or Kubernetes object.
type Gate struct {
	StoreDir string
	Server   string
	Servers  []string
	Source   Source
	Log      *slog.Logger
	Now      func() time.Time
	Sleep    func(context.Context, time.Duration) error
}

// Run returns only for a whole disk, satisfied admission, cancellation or a local setup error.
// After ten minutes it raises a named alarm and continues waiting for a person's decision.
func (g Gate) Run(ctx context.Context) error {
	whole, err := HasMetadata(g.StoreDir)
	if err != nil {
		return fmt.Errorf("read metadata disk: %w", err)
	}
	if whole {
		return nil
	}
	if g.Source == nil || g.Log == nil {
		return errors.New("empty-disk source and logger are required")
	}
	now := g.Now
	if now == nil {
		now = time.Now
	}
	sleep := g.Sleep
	if sleep == nil {
		sleep = func(ctx context.Context, d time.Duration) error {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		}
	}
	began := now()
	var admission Admission
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		evidence, err := g.Source.Read(ctx)
		at := now()
		if evidence.Permissions.Allows(g.Server, at) {
			return nil
		}
		var unmet []string
		if err != nil {
			admission.Reset()
			unmet = []string{err.Error()}
		} else {
			unmet = admission.Observe(at, g.Server, g.Servers, evidence)
		}
		if len(unmet) == 0 {
			return nil
		}
		message := WaitingMessage
		if at.Sub(began) >= 10*time.Minute {
			message = AlarmMessage
		}
		g.Log.Log(ctx, slog.LevelWarn, message, "server", g.Server, "unmet", unmet, "waited", at.Sub(began))
		if err := sleep(ctx, 5*time.Second); err != nil {
			return err
		}
	}
}
