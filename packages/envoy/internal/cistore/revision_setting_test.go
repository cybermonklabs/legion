package cistore

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// ENVOY_CI_REVISIONS is on or off, and off when unset (R8, D4, D11). Each start reads its value,
// logs the start line "ci revisions setting" naming the setting, and records the setting in the
// publishing state at its revision loop's start. Any other value refuses the start, naming the
// variable. Over successive starts on one bucket, the first start makes the state with an epoch,
// turning the setting on starts a new epoch, a start with the setting unchanged keeps the epoch, and
// turning the setting off keeps it.
func TestTheRevisionsSettingIsOnOrOff(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	var epoch uint64
	for i, row := range []struct {
		value, want string
		newEpoch    bool
	}{
		{value: "", want: settingOff, newEpoch: true},
		{value: "on", want: settingOn, newEpoch: true},
		{value: "on", want: settingOn},
		{value: "off", want: settingOff},
		{value: "", want: settingOff},
		{value: "on", want: settingOn, newEpoch: true},
	} {
		on, err := CIRevisionsSetting(row.value)
		if err != nil || settingWord(on) != row.want {
			t.Fatalf("start %d: CIRevisionsSetting(%q) = %v, %v; want %s", i, row.value, on, err, row.want)
		}
		logs := &logtest.Buffer{}
		LogCIRevisionsSetting(logging.NewWithWriter("test", logs), on)
		if lines := loggedLines(logs, "ci revisions setting"); len(lines) != 1 || lines[0]["value"] != row.want {
			t.Fatalf("start %d with %q logged %v, want one start line naming %s:\n%s", i, row.value, lines, row.want, logs.String())
		}
		_, stop := r.startLoop(t, r.reopen(t), RevisionLoopConfig{Revisions: r.js, Send: on})
		state := r.publishing(t)
		if state.Setting != row.want || state.Epoch == 0 || (state.Epoch != epoch) != row.newEpoch || state.Epoch < epoch {
			t.Fatalf("start %d with %q left the publishing state %+v after epoch %d, want the setting %s and a new epoch %t", i, row.value, state, epoch, row.want, row.newEpoch)
		}
		epoch = state.Epoch
		stop()
	}
	for _, value := range []string{"1", "0", "true", "false", "ON", "On", "yes", "enabled", " on", "off "} {
		if on, err := CIRevisionsSetting(value); err == nil || on || !strings.Contains(err.Error(), CIRevisionsEnv) {
			t.Errorf("CIRevisionsSetting(%q) = %v, %v; want a refusal naming %s", value, on, err, CIRevisionsEnv)
		}
	}
}
