package contracts

import "testing"

func TestModeRefuserNamesTheSessionOfAModeRefusalAlone(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]string{
		ModeRefusal("s-1", "A title (with one) of its own", "steer"): "s-1",
		ModeRefusal("s-1", "", "aside"):                              "s-1",
		"session s-1 is stopped":                                     "",
		"no holder for role reviewer":                                "",
		"session of somebody (x) does not advertise steer":           "",
		"": "",
	} {
		if got := ModeRefuser(reason); got != want {
			t.Errorf("ModeRefuser(%q) is %q, want %q", reason, got, want)
		}
	}
}
