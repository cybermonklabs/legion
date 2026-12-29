package attributiontext_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/attributiontext"
)

func TestBodyInputsPreservesWireLists(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		inputs attributiontext.BodyInputs
		wire   string
		valid  bool
	}{
		{
			name: "populated lists",
			inputs: attributiontext.BodyInputs{
				Version:  attributiontext.Version,
				Keys:     []string{"ACME-9", "ACME-7"},
				Cites:    []string{"https://github.com/acme/widgets/issues/12"},
				Trailers: []string{"\tdIsPaTcH:\tACME-7\r"},
			},
			wire:  `{"version":1,"keys":["ACME-9","ACME-7"],"cites":["https://github.com/acme/widgets/issues/12"],"trailers":["\tdIsPaTcH:\tACME-7\r"]}`,
			valid: true,
		},
		{
			name: "empty lists are read inputs",
			inputs: attributiontext.BodyInputs{
				Version: attributiontext.Version, Keys: []string{}, Cites: []string{}, Trailers: []string{},
			},
			wire:  `{"version":1,"keys":[],"cites":[],"trailers":[]}`,
			valid: true,
		},
		{
			name:   "nil lists are unread inputs",
			inputs: attributiontext.BodyInputs{Version: attributiontext.Version},
			wire:   `{"version":1,"keys":null,"cites":null,"trailers":null}`,
		},
		{
			name: "empty and unread lists stay distinct",
			inputs: attributiontext.BodyInputs{
				Version: attributiontext.Version, Keys: []string{}, Trailers: []string{},
			},
			wire: `{"version":1,"keys":[],"cites":null,"trailers":[]}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.inputs.Encode(); got != row.wire {
				t.Errorf("Encode() = %s, want %s", got, row.wire)
			}
			encoded, err := json.Marshal(row.inputs)
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != row.wire {
				t.Errorf("json.Marshal(BodyInputs) = %s, want %s", encoded, row.wire)
			}
			got, ok := attributiontext.ParseBodyInputs(row.wire)
			if ok != row.valid {
				t.Fatalf("ParseBodyInputs(%s) = %+v, %v, want valid %v", row.wire, got, ok, row.valid)
			}
			want := attributiontext.BodyInputs{}
			if row.valid {
				want = row.inputs
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("ParseBodyInputs(%s) = %#v, want %#v", row.wire, got, want)
			}
		})
	}
}

func TestParseBodyInputsRefusesIncompleteOrOtherVersion(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		`{"version":2,"keys":["ACME-7"],"cites":[],"trailers":[]}`,
		`{"keys":["ACME-7"],"cites":[],"trailers":[]}`,
		`{"version":0,"keys":["ACME-7"],"cites":[],"trailers":[]}`,
		`{"version":null,"keys":["ACME-7"],"cites":[],"trailers":[]}`,
		`{"version":1,"cites":[],"trailers":[]}`,
		`{"version":1,"keys":["ACME-7"],"trailers":[]}`,
		`{"version":1,"keys":["ACME-7"],"cites":[]}`,
		`{"version":1,"keys":null,"cites":[],"trailers":[]}`,
		`{"version":1,"keys":["ACME-7"],"cites":null,"trailers":[]}`,
		`{"version":1,"keys":["ACME-7"],"cites":[],"trailers":null}`,
		`{"version":1,"keys":"ACME-7","cites":[],"trailers":[]}`,
		`{"version":1,"keys":["ACME-7"],"cites":[12],"trailers":[]}`,
		`{"version":1,"keys":[],"cites":[],"trailers":[]`,
		`null`,
		`[]`,
		``,
	} {
		if got, ok := attributiontext.ParseBodyInputs(text); ok || !reflect.DeepEqual(got, attributiontext.BodyInputs{}) {
			t.Errorf("ParseBodyInputs(%q) = %#v, %v, want no inputs", text, got, ok)
		}
	}
}

func TestReadBodyPreservesFirstSeenInputs(t *testing.T) {
	t.Parallel()
	const body = "ACME-9 and ACME-7, then ACME-9. Fixes #12.\n" +
		"See https://GitHub.COM/other/repo/issues/5, then github.com/acme/widgets/issues/12.\n" +
		"Ignore https://evilgithub.com/acme/widgets/issues/88 and https://github.com/acme/widgets/blob/main/docs/issues/99.\n" +
		"\tdIsPaTcH:\tACME-7 ACME-3\r\n" +
		"Dispatch: ACME-9\n" +
		"Dispatch: ACME-9\n"
	want := attributiontext.BodyInputs{
		Version: 1,
		Keys:    []string{"ACME-9", "ACME-7", "ACME-3"},
		Cites: []string{
			"https://github.com/acme/widgets/issues/12",
			"https://github.com/other/repo/issues/5",
		},
		Trailers: []string{"\tdIsPaTcH:\tACME-7 ACME-3\r", "Dispatch: ACME-9", "Dispatch: ACME-9"},
	}
	if got := attributiontext.ReadBody("acme/widgets", body); !reflect.DeepEqual(got, want) {
		t.Errorf("ReadBody() = %#v, want %#v", got, want)
	}
}

func TestReadBodyReturnsReadEmptyLists(t *testing.T) {
	t.Parallel()
	want := attributiontext.BodyInputs{Version: 1, Keys: []string{}, Cites: []string{}, Trailers: []string{}}
	if got := attributiontext.ReadBody("acme/widgets", "no attribution inputs"); !reflect.DeepEqual(got, want) {
		t.Errorf("ReadBody() = %#v, want %#v", got, want)
	}
}
