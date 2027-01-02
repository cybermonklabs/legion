package settingsfields_test

import (
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/settingsfields"
)

func TestOfReadsJSONNames(t *testing.T) {
	got := settingsfields.Of(struct {
		A string `json:"a,omitempty"`
		B string `json:"b"`
	}{A: "x"})
	if want := map[string]string{"a": "x"}; !maps.Equal(got, want) {
		t.Fatalf("Of = %v, want %v", got, want)
	}
}

func TestOfPanicsOnANonStringField(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Of of a struct with an int field did not panic")
		}
	}()
	settingsfields.Of(struct {
		N int `json:"n"`
	}{N: 1})
}
