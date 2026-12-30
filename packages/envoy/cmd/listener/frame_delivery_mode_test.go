package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestFrameDeliveryModeSharedRows(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile("../../../contracts/fixtures/envoy-native/delivery-mode.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name    string  `json:"name"`
		Payload *string `json:"payload"`
		Nest    int     `json:"nest"`
		Mode    string  `json:"mode"`
		Refused bool    `json:"refused"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			if row.Nest > 0 {
				payload := strings.Replace(*row.Payload, "[]", strings.Repeat("[", row.Nest)+strings.Repeat("]", row.Nest), 1)
				row.Payload = &payload
			}
			mode, err := frameDeliveryMode(row.Payload)
			if (err != nil) != row.Refused {
				t.Fatalf("mode %q, error %v, want refused %v", mode, err, row.Refused)
			}
			if !row.Refused && mode != row.Mode {
				t.Fatalf("mode %q, want %q", mode, row.Mode)
			}
		})
	}
}
