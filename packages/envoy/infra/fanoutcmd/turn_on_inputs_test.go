package fanoutcmd

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/turnon"
)

const (
	appliedCommit = "0123456789abcdef0123456789abcdef01234567"
	olderCommit   = "89abcdef0123456789abcdef0123456789abcdef"
)

// A committed input is <commit>:<value>, split at its first colon: a value with no commit and a
// commit that is not 40 lower-case hexadecimal digits are malformed, and a commit other than the
// applied one is refused as another commit.
func TestParseCommittedInputRefusesAnotherCommit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		raw       string
		value     string
		malformed bool
		another   bool
	}{
		{raw: appliedCommit + ":owner-serves-staging.json", value: "owner-serves-staging.json"},
		{raw: appliedCommit + ":gs://marks-on/stack", value: "gs://marks-on/stack"},
		{raw: appliedCommit + ":", value: ""},
		{raw: olderCommit + ":owner-serves-staging.json", another: true},
		{raw: "owner-serves-staging.json", malformed: true},
		{raw: ":owner-serves-staging.json", malformed: true},
		{raw: strings.ToUpper(appliedCommit) + ":owner-serves-staging.json", malformed: true},
		{raw: appliedCommit[:39] + ":owner-serves-staging.json", malformed: true},
		{raw: appliedCommit + "0:owner-serves-staging.json", malformed: true},
		{raw: "g" + appliedCommit[1:] + ":owner-serves-staging.json", malformed: true},
	} {
		value, err := ParseCommittedInput("--owner-serves", row.raw, appliedCommit)
		switch {
		case row.malformed:
			if err == nil || errors.Is(err, ErrAnotherCommit) || !strings.Contains(err.Error(), "--owner-serves") {
				t.Errorf("ParseCommittedInput(%q) = %q, %v; want a malformed input naming the flag", row.raw, value, err)
			}
		case row.another:
			if !errors.Is(err, ErrAnotherCommit) || !strings.Contains(err.Error(), olderCommit) {
				t.Errorf("ParseCommittedInput(%q) = %q, %v; want ErrAnotherCommit naming %s", row.raw, value, err, olderCommit)
			}
		default:
			if err != nil || value != row.value {
				t.Errorf("ParseCommittedInput(%q) = %q, %v; want %q", row.raw, value, err, row.value)
			}
		}
	}
}

// --population's file holds both figures; S may be fractional and is rounded up to a whole start.
func TestDecodePopulationRefusesAMissingFigure(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		raw  string
		want turnon.Population
	}{
		{`{"live": 4000, "starts_per_minute": 3}`, turnon.Population{Live: 4000, StartsPerMinute: 3}},
		{`{"live": 4000, "starts_per_minute": 0.4}`, turnon.Population{Live: 4000, StartsPerMinute: 1}},
		{`{"live": 0, "starts_per_minute": 2.0001}`, turnon.Population{Live: 0, StartsPerMinute: 3}},
		{`{"starts_per_minute": 0, "live": 12}`, turnon.Population{Live: 12, StartsPerMinute: 0}},
	} {
		got, err := DecodePopulation([]byte(row.raw))
		if err != nil || got != row.want {
			t.Errorf("DecodePopulation(%s) = %+v, %v; want %+v", row.raw, got, err, row.want)
		}
	}
	for _, raw := range []string{
		`{"live": 4000}`,
		`{"starts_per_minute": 3}`,
		`{}`,
		`{"live": null, "starts_per_minute": 3}`,
		`{"live": 4000, "starts_per_minute": -1}`,
		`{"live": 40.5, "starts_per_minute": 3}`,
		`{"live": "4000", "starts_per_minute": 3}`,
		`{"live": 4000, "starts_per_minute": 3, "owners": 2}`,
		`{"live": 4000, "starts_per_minute": 3} {}`,
		``,
	} {
		if got, err := DecodePopulation([]byte(raw)); err == nil {
			t.Errorf("DecodePopulation(%s) = %+v, want a refusal", raw, got)
		}
	}
}

// The owner-serves file's one form names the controller: state on gives it as the one expected
// owner, state off names it with no owner expected, and every other file is refused.
func TestDecodeOwnerServes(t *testing.T) {
	t.Parallel()
	controller := turnon.Owner{Key: "controller", Project: "example-project", Location: "us-west1", Cluster: "example-cluster", Namespace: "example-namespace", Deployment: "example-owner"}
	file := func(state string) string {
		return `{"controller": {"state": "` + state + `", "project": "example-project", "location": "us-west1", "cluster": "example-cluster", "namespace": "example-namespace", "deployment": "example-owner"}}`
	}
	on, err := DecodeOwnerServes([]byte(file("on")))
	if err != nil || !reflect.DeepEqual(on, turnon.Owners{{Owner: controller, On: true}}) || !reflect.DeepEqual(on.Expected(), []turnon.Owner{controller}) {
		t.Errorf("state on: %+v, %v; want the controller expected", on, err)
	}
	off, err := DecodeOwnerServes([]byte(file("off")))
	if err != nil || !reflect.DeepEqual(off, turnon.Owners{{Owner: controller}}) || len(off.Expected()) != 0 {
		t.Errorf("state off: %+v, %v; want the controller named and none expected", off, err)
	}
	entry := func(field string, value any) []byte {
		fields := map[string]any{"state": "on", "project": "example-project", "location": "us-west1", "cluster": "example-cluster", "namespace": "example-namespace", "deployment": "example-owner"}
		if value == nil {
			delete(fields, field)
		} else {
			fields[field] = value
		}
		raw, err := json.Marshal(map[string]any{"controller": fields})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, field := range []string{"state", "project", "location", "cluster", "namespace", "deployment"} {
		for what, value := range map[string]any{"no": nil, "an empty": "", "a number for its": 7} {
			if owners, err := DecodeOwnerServes(entry(field, value)); err == nil {
				t.Errorf("a file with %s %s: %+v, want a refusal", what, field, owners)
			}
		}
	}
	for name, raw := range map[string]string{
		"another state":                 file("paused"),
		"a state in another case":       file("On"),
		"an unknown field of the entry": strings.Replace(file("on"), `"state"`, `"replicas": 2, "state"`, 1),
		"a Legion daemon entry":         strings.Replace(file("on"), `{"controller"`, `{"legion-daemon": {"state": "on", "project": "p", "location": "l", "cluster": "c", "namespace": "n", "deployment": "d"}, "controller"`, 1),
		"no controller":                 `{}`,
		"a controller that is null":     `{"controller": null}`,
		"two documents":                 file("on") + file("on"),
		"no document":                   ``,
	} {
		if owners, err := DecodeOwnerServes([]byte(raw)); err == nil {
			t.Errorf("%s: %+v, want a refusal", name, owners)
		}
	}
}
