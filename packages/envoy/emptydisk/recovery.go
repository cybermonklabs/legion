package emptydisk

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/hubcompare"
)

// PermissionStore reads PermissionConfigMap and writes its data against the resourceVersion read.
// Read returns empty data and an empty version for an absent ConfigMap; Write creates it in that case.
// A conflicting version must fail rather than replace another writer's permission.
type PermissionStore interface {
	Read(context.Context) (data map[string]string, resourceVersion string, err error)
	Write(ctx context.Context, resourceVersion string, data map[string]string) error
}

// StartPermission is the recovery's next empty server, after its required comparison has passed.
type StartPermission struct {
	Server  string
	Now     time.Time
	Expires time.Time
}

// RecoveryPermissions writes the shared init permission immediately before each ordered empty start.
type RecoveryPermissions struct{ Store PermissionStore }

// Permit grants exactly one server, replacing the previous ordered start's permission.
// The caller performs its shared comparison first, including the one-server replacement case.
func (r RecoveryPermissions) Permit(ctx context.Context, start StartPermission) error {
	if r.Store == nil {
		return errors.New("permission ConfigMap store is required")
	}
	if start.Server == "" || start.Now.IsZero() || !start.Expires.After(start.Now) || start.Expires.After(start.Now.Add(time.Hour)) {
		return errors.New("permission requires an exact server and expiry within one hour")
	}
	data, version, err := r.Store.Read(ctx)
	if err != nil {
		return err
	}
	if err := checkPermissionData(data); err != nil {
		return err
	}
	encoded, err := EncodePermissions(Permissions{Servers: map[string]time.Time{start.Server: start.Expires}})
	if err != nil {
		return err
	}
	return r.Store.Write(ctx, version, map[string]string{PermissionDataKey: string(encoded)})
}

// PermitSecond grants the second empty start only after the named survivor's
// successful JetStream reading reports explicit meta_cluster.snapshot.pending_entries zero.
func (r RecoveryPermissions) PermitSecond(ctx context.Context, start StartPermission, survivor string, snapshot hubcompare.Snapshot) error {
	if survivor == "" || survivor == start.Server || snapshot.Reading.Server != survivor || snapshot.Reading.Start.IsZero() || snapshot.PendingEntries == nil || *snapshot.PendingEntries != 0 {
		return errors.New("second empty server requires the named survivor's process identity and explicit meta_cluster.snapshot.pending_entries=0")
	}
	return r.Permit(ctx, start)
}

// Remove ends one server's permission after the recovery operation, preserving any other entries.
func (r RecoveryPermissions) Remove(ctx context.Context, server string) error {
	if r.Store == nil {
		return errors.New("permission ConfigMap store is required")
	}
	data, version, err := r.Store.Read(ctx)
	if err != nil {
		return err
	}
	if err := checkPermissionData(data); err != nil {
		return err
	}
	value, exists := data[PermissionDataKey]
	if !exists {
		return nil
	}
	permissions, err := DecodePermissions([]byte(value))
	if err != nil {
		return err
	}
	if _, exists := permissions.Servers[server]; !exists {
		return nil
	}
	delete(permissions.Servers, server)
	encoded, err := EncodePermissions(permissions)
	if err != nil {
		return err
	}
	return r.Store.Write(ctx, version, map[string]string{PermissionDataKey: string(encoded)})
}

func checkPermissionData(data map[string]string) error {
	for key, value := range data {
		if key != PermissionDataKey {
			return fmt.Errorf("%s has unknown key %q", PermissionConfigMap, key)
		}
		if _, err := DecodePermissions([]byte(value)); err != nil {
			return fmt.Errorf("%s/%s: %w", PermissionConfigMap, key, err)
		}
	}
	return nil
}
