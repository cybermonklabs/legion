package jsonobject_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/jsonobject"
)

func TestDecodeKeepsTheTextOfEachField(t *testing.T) {
	fields, err := jsonobject.Decode([]byte(` {"b": { "x": 1 },"a":9007199254740993, "c":null} `))
	require.NoError(t, err)
	require.Equal(t, map[string]json.RawMessage{
		"a": json.RawMessage(`9007199254740993`),
		"b": json.RawMessage(`{ "x": 1 }`),
		"c": json.RawMessage(`null`),
	}, fields)
}

func TestDecodeIntoKeepsUnknownTextBesideModeledValues(t *testing.T) {
	var value struct {
		Seq uint64 `json:"seq"`
	}
	fields, err := jsonobject.DecodeInto([]byte(`{"seq":8,"future": [ 1, 2 ]}`), &value)
	require.NoError(t, err)
	require.Equal(t, uint64(8), value.Seq)
	require.Equal(t, `[ 1, 2 ]`, string(fields["future"]))
}

func TestDecodeRefusesWhatIsNotOneWholeObject(t *testing.T) {
	for name, body := range map[string]string{
		"nothing":                   ``,
		"null":                      `null`,
		"a list":                    `[1]`,
		"a repeated field":          `{"a":1,"a":2}`,
		"a repeated field, escaped": `{"a":1,"\u0061":2}`,
		"a second object":           `{"a":1} {"b":1}`,
		"a stray byte":              `{"a":1}x`,
		"an open object":            `{"a":1`,
		"a field without a value":   `{"a"}`,
		"a trailing comma":          `{"a":1,}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := jsonobject.Decode([]byte(body))
			require.Error(t, err)
			var into map[string]any
			_, err = jsonobject.DecodeInto([]byte(body), &into)
			require.Error(t, err)
		})
	}
}

func TestEncodeSortsTheFieldsAndChangesNoText(t *testing.T) {
	body, err := jsonobject.Encode(map[string]json.RawMessage{
		"b":  json.RawMessage(`{ "x": "<&>" }`),
		"a>": json.RawMessage(`9007199254740993`),
	})
	require.NoError(t, err)
	require.Equal(t, `{"a>":9007199254740993,"b":{ "x": "<&>" }}`, string(body))
	for _, value := range []string{``, `{`, `1 2`} {
		_, err := jsonobject.Encode(map[string]json.RawMessage{"a": json.RawMessage(value)})
		require.Error(t, err, value)
	}
}

func TestMergeKeepsUnknownFieldsWithoutReplacingKnownValues(t *testing.T) {
	known := map[string]json.RawMessage{"seq": json.RawMessage(`8`)}
	jsonobject.Merge(known, map[string]json.RawMessage{
		"seq":    json.RawMessage(`7`),
		"future": json.RawMessage(`{ "x": 1 }`),
	})
	require.Equal(t, map[string]json.RawMessage{
		"seq":    json.RawMessage(`8`),
		"future": json.RawMessage(`{ "x": 1 }`),
	}, known)
}
