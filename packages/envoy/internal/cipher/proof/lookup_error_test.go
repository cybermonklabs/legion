package proof

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestAWrongKeyIsRefusedBeforeALookupsError: a lookup that answers its enrolled thumbprint with
// an error, as the broker's does for a person's pod its roster refuses, has the proof's key
// compared first. A proof by any other key is ErrInvalid and never sees the error, so a caller who
// holds only an enrollment id draws neither the error's answer nor its log line. The enrolled key
// gets the error. A lookup that answers no thumbprint with its error, as a store that cannot
// answer does, gives that error whatever the key, and so does the launcher hook.
func TestAWrongKeyIsRefusedBeforeALookupsError(t *testing.T) {
	enrolled, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	tp, err := Thumbprint(&enrolled.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the roster refuses this pod")
	const url = "https://secrets.test/v1/requests"
	for _, row := range []struct {
		name      string
		answerTP  string
		key       string
		launcher  bool
		want      error
		wantOther bool
	}{
		{"an enrollment, the enrolled key", tp, "enrolled", false, refused, false},
		{"an enrollment, another key", tp, "other", false, ErrInvalid, true},
		{"an enrollment, no thumbprint, another key", "", "other", false, refused, false},
		{"a launcher credential, the enrolled key", tp, "enrolled", true, refused, false},
		{"a launcher credential, another key", tp, "other", true, ErrInvalid, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			lookup := func(context.Context, string) (Enrollment, bool, error) {
				return Enrollment{Thumbprint: row.answerTP}, false, refused
			}
			lookupLauncher := func(context.Context, string) (string, bool, error) { return row.answerTP, false, refused }
			v := &Verifier{Skew: time.Minute, Lookup: lookup, LookupLauncher: lookupLauncher,
				Replay: func(context.Context, string, time.Time) (bool, error) { return true, nil }}
			key := enrolled
			if row.key == "other" {
				key = other
			}
			var compact string
			if row.launcher {
				compact, err = SignLauncher(key, "lid-1", "POST", url, time.Now())
			} else {
				compact, err = Sign(key, "enr-1", "POST", url, time.Now())
			}
			if err != nil {
				t.Fatal(err)
			}
			_, got := v.Verify(context.Background(), compact, "POST", url, time.Now())
			if !errors.Is(got, row.want) {
				t.Fatalf("Verify = %v, want %v", got, row.want)
			}
			if row.wantOther && errors.Is(got, refused) {
				t.Fatalf("Verify by another key = %v, which carries the lookup's error; want ErrInvalid alone", got)
			}
		})
	}
}
