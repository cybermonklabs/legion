package contracts

import "testing"

func TestRefusingHolderNamesTheSessionOfAHoldersRefusalAlone(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]string{
		ModeRefusal("s-1", "A title (with one) of its own", "steer"):              "s-1",
		ModeRefusal("s-1", "", "aside"):                                           "s-1",
		"role reviewer holder s-1 lapsed; claim retained (last seen 42)":          "s-1",
		"role reviewer holder s-1 lapsed; claim retained (last seen unavailable)": "s-1",
		NoLiveSession + " s-1": "s-1",
		NoLiveSession + " s-1; this listener does not know when it last registered": "s-1",
		NoLiveSession:            "",
		NoRoleHolder("reviewer"): "",
		"session s-1 is stopped": "",
		"session of somebody (x) does not advertise steer": "",
		"": "",
	} {
		if got := RefusingHolder(reason); got != want {
			t.Errorf("RefusingHolder(%q) is %q, want %q", reason, got, want)
		}
	}
}
