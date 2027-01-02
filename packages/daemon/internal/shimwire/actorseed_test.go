package shimwire

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestTheSeedFramesRoundTripTheirWireLines(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	for _, tc := range []struct {
		line  string
		frame Frame
	}{
		{`{"type":"launcher_seed","id":"s1","seq":0,"data":"aGVsbG8="}`, LauncherSeed{ID: "s1", Data: []byte("hello")}},
		{`{"type":"launcher_seed","id":"s1","seq":1,"last":true}`, LauncherSeed{ID: "s1", Seq: 1, Last: true}},
		{`{"type":"launcher_seed_result","id":"s1","ok":true,"sha256":"` + digest + `","files":2,"bytes":10240}`,
			LauncherSeedResult{ID: "s1", OK: true, SHA256: digest, Files: 2, Bytes: 10240}},
		{`{"type":"launcher_seed_result","id":"s1","error":"unpack: a device"}`, LauncherSeedResult{ID: "s1", Error: "unpack: a device"}},
	} {
		encoded, err := json.Marshal(tc.frame)
		if err != nil || string(encoded) != tc.line {
			t.Errorf("%T encodes as %s, %v, want %s", tc.frame, encoded, err, tc.line)
		}
		decoded, err := Decode([]byte(tc.line))
		if err != nil || !reflect.DeepEqual(decoded, tc.frame) {
			t.Errorf("%s decodes as %#v, %v, want %#v", tc.line, decoded, err, tc.frame)
		}
	}
}

func TestTheSeedFramesRefuseTheirMalformedForms(t *testing.T) {
	for name, tc := range map[string]struct {
		frame interface{ Validate() error }
		want  string
	}{
		"a part with no id":         {LauncherSeed{Last: true}, "no id"},
		"a negative sequence":       {LauncherSeed{ID: "s", Seq: -1}, "sequence number"},
		"a part over a chunk":       {LauncherSeed{ID: "s", Data: make([]byte, ChunkPayloadBytes+1)}, "limit"},
		"a result with no id":       {LauncherSeedResult{OK: true, SHA256: strings.Repeat("0", 64)}, "no id"},
		"an OK result with no hash": {LauncherSeedResult{ID: "s", OK: true}, "no sha256"},
		"a refusal with no error":   {LauncherSeedResult{ID: "s"}, "exactly when"},
		"an OK result with error":   {LauncherSeedResult{ID: "s", OK: true, SHA256: strings.Repeat("0", 64), Error: "x"}, "exactly when"},
	} {
		err := tc.frame.Validate()
		if !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want a malformed frame naming %q", name, err, tc.want)
		}
	}
}
