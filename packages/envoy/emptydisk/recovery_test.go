package emptydisk

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/hubcompare"
)

func TestRecoveryPermissionWritesOneServerAndRemovesIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store := &permissionMemory{version: "v1", data: map[string]string{}}
	writer := RecoveryPermissions{Store: store}
	if err := writer.Permit(context.Background(), StartPermission{Server: "n1", Now: at, Expires: at.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	permission, err := DecodePermissions([]byte(store.data[PermissionDataKey]))
	if err != nil || len(permission.Servers) != 1 || !permission.Allows("n1", at) {
		t.Fatalf("permission=%v error=%v", permission, err)
	}
	if err := writer.PermitSecond(context.Background(), StartPermission{Server: "n2", Now: at, Expires: at.Add(time.Hour)}, "n0", hubcompare.Snapshot{Reading: hubcompare.Reading{Server: "n0", Start: at}, PendingEntries: new(uint64(0))}); err != nil {
		t.Fatal(err)
	}
	permission, err = DecodePermissions([]byte(store.data[PermissionDataKey]))
	if err != nil || len(permission.Servers) != 1 || !permission.Allows("n2", at) || permission.Allows("n1", at) {
		t.Fatalf("second permission=%v error=%v", permission, err)
	}
	if err := writer.Remove(context.Background(), "n2"); err != nil {
		t.Fatal(err)
	}
	permission, err = DecodePermissions([]byte(store.data[PermissionDataKey]))
	if err != nil || len(permission.Servers) != 0 {
		t.Fatalf("permission not removed: %v %v", permission, err)
	}
}

func TestRecoverySecondWaitsForExplicitSnapshotZero(t *testing.T) {
	t.Parallel()
	at := time.Now()
	for _, snapshot := range []hubcompare.Snapshot{
		{Reading: hubcompare.Reading{Server: "n0", Start: at}},
		{Reading: hubcompare.Reading{Server: "n0", Start: at}, PendingEntries: new(uint64(1))},
		{PendingEntries: new(uint64(0))},
		{Reading: hubcompare.Reading{Server: "other", Start: at}, PendingEntries: new(uint64(0))},
		{Reading: hubcompare.Reading{Server: "n0"}, PendingEntries: new(uint64(0))},
	} {
		store := &permissionMemory{version: "v1", data: map[string]string{}}
		err := (RecoveryPermissions{Store: store}).PermitSecond(context.Background(), StartPermission{Server: "n2", Now: at, Expires: at.Add(time.Hour)}, "n0", snapshot)
		if err == nil || store.writes != 0 {
			t.Fatalf("second server permitted without settled survivor: %v", err)
		}
	}
}

func TestRecoveryPermissionKeepsConcurrentWriteFailure(t *testing.T) {
	t.Parallel()
	store := &permissionMemory{version: "v1", data: map[string]string{}, conflict: true}
	at := time.Now()
	if err := (RecoveryPermissions{Store: store}).Permit(context.Background(), StartPermission{Server: "n1", Now: at, Expires: at.Add(time.Hour)}); err == nil {
		t.Fatal("concurrent ConfigMap change ignored")
	}
	if len(store.data) != 0 {
		t.Fatal("failed compare-and-set changed permission")
	}
}

type permissionMemory struct {
	version  string
	data     map[string]string
	writes   int
	conflict bool
}

func (m *permissionMemory) Read(context.Context) (map[string]string, string, error) {
	out := make(map[string]string, len(m.data))
	for k, v := range m.data {
		out[k] = v
	}
	return out, m.version, nil
}
func (m *permissionMemory) Write(_ context.Context, version string, data map[string]string) error {
	if version != m.version || m.conflict {
		return errors.New("resourceVersion conflict")
	}
	m.writes++
	m.data = data
	return nil
}

func TestRecoverySecondRequiresDistinctNamedSurvivor(t *testing.T) {
	t.Parallel()
	at := time.Now()
	for _, name := range []string{"", "n2"} {
		store := &permissionMemory{data: map[string]string{}}
		snapshot := hubcompare.Snapshot{Reading: hubcompare.Reading{Server: name, Start: at}, PendingEntries: new(uint64(0))}
		err := (RecoveryPermissions{Store: store}).PermitSecond(t.Context(), StartPermission{Server: "n2", Now: at, Expires: at.Add(time.Hour)}, name, snapshot)
		if err == nil || store.writes != 0 {
			t.Fatalf("second start accepted survivor %q: %v", name, err)
		}
	}
}
