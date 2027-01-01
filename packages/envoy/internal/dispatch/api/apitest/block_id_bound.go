//go:build testhooks

package apitest

import (
	"crypto/rand"
	"encoding/hex"
	"testing"
)

func RandomBlockID(t *testing.T, length int) string {
	t.Helper()
	raw := make([]byte, (length+1)/2)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)[:length]
}

func BoundCallout(id string) string {
	return ":::callout{#" + id + " kind=\"note\" title=\"\"}\nA note.\n:::\n"
}
