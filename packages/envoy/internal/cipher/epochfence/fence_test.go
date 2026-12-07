package epochfence_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/epochfence"
)

// TestParseRefusesAMalformedEpoch: Parse reads exactly <project>/<digits>, the project a whole
// Dispatch project key (contracts.ProjectKeyPattern) and the digits Dispatch's own epoch rule
// (no sign, no comma, no space, no leading zero) for a value from 1 to 2^63-1, and refuses every
// other value with ErrInput, which each fenced route answers 400 EPOCH_INPUT. FromHeader reads the
// header's field lines: none is no epoch, served as before; one is Parse's, an empty value
// included; two are ErrInput whatever each holds.
func TestParseRefusesAMalformedEpoch(t *testing.T) {
	t.Parallel()
	refused := []string{
		"",
		"INFRA",
		"INFRA/",
		"/1",
		"INFRA/0",
		"infra/1",
		"INFRA/-1",
		"INFRA/+1",
		"INFRA/9223372036854775808",
		"INFRA/12345678901234567890",
		"INFRA/01",
		"INFRA/1/2",
		"INFRA/1,INFRA/2",
		"INFRA/ 1",
		"INFRA/1 ",
		"INFRA/0x1",
	}
	for _, value := range refused {
		if got, err := epochfence.Parse(value); !errors.Is(err, epochfence.ErrInput) {
			t.Errorf("Parse(%q) = %+v, %v; want epochfence.ErrInput", value, got, err)
		}
		header := http.Header{}
		header.Add(epochfence.Header, value)
		if got, err := epochfence.FromHeader(header); !errors.Is(err, epochfence.ErrInput) {
			t.Errorf("FromHeader of the one field line %s: %q = %+v, %v; want epochfence.ErrInput", epochfence.Header, value, got, err)
		}
	}
	for value, want := range map[string]epochfence.Epoch{
		"INFRA/1":                   {Project: "INFRA", Value: 1},
		"INFRA/9223372036854775807": {Project: "INFRA", Value: 9223372036854775807},
	} {
		if got, err := epochfence.Parse(value); err != nil || got != want {
			t.Errorf("Parse(%q) = %+v, %v; want %+v", value, got, err, want)
		}
		header := http.Header{}
		header.Add(epochfence.Header, value)
		if got, err := epochfence.FromHeader(header); err != nil || got == nil || *got != want {
			t.Errorf("FromHeader of the one field line %s: %q = %+v, %v; want %+v", epochfence.Header, value, got, err, want)
		}
	}

	if got, err := epochfence.FromHeader(http.Header{}); got != nil || err != nil {
		t.Errorf("FromHeader of no %s field line = %+v, %v; want nil, nil: no epoch, served as before", epochfence.Header, got, err)
	}
	twice := http.Header{}
	twice.Add(epochfence.Header, "INFRA/1")
	twice.Add(epochfence.Header, "INFRA/1")
	if got, err := epochfence.FromHeader(twice); !errors.Is(err, epochfence.ErrInput) {
		t.Errorf("FromHeader of two %s field lines = %+v, %v; want epochfence.ErrInput", epochfence.Header, got, err)
	}
}
