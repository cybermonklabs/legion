//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"
)

func EncodedForTest(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return encoded
}
