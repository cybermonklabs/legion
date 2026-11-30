package main

import "testing"

// Dispatch reads the verdict App's id under the name envconf.Renamed picks of
// DISPATCH_VERDICT_APP_ID and DISPATCH_REVIEWER_APP_ID, in that order (the table of which name
// wins is envconf's test), and a value that is no App id is refused naming the setting it was
// read from.
func TestOldVerdictAppSettingIsRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "the old name alone", env: map[string]string{"DISPATCH_REVIEWER_APP_ID": " 5341243 "}, want: "5341243"},
		{name: "both names", env: map[string]string{"DISPATCH_VERDICT_APP_ID": "5341240", "DISPATCH_REVIEWER_APP_ID": "5341243"}, want: "5341240"},
		{name: "neither name", env: nil, want: ""},
	} {
		if boot := resolveWith(t, c.env); boot.VerdictAppID != c.want {
			t.Errorf("%s: VerdictAppID = %q, want %q", c.name, boot.VerdictAppID, c.want)
		}
	}
	refusedWith(t, map[string]string{"DISPATCH_REVIEWER_APP_ID": "x"}, "DISPATCH_REVIEWER_APP_ID")
	refusedWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": "x", "DISPATCH_REVIEWER_APP_ID": "5341243"}, "DISPATCH_VERDICT_APP_ID")
}
