//go:build testhooks

package testserver

import (
	"testing"
)

func (rig *LegionStatusRig) IssueStatus(t *testing.T, key string) string {
	t.Helper()
	var status string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, key).Scan(&status); err != nil {
		t.Fatalf("read the status of %s: %v", key, err)
	}
	return status
}
