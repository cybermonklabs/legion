package ohmypi_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func TestOhMyPiSaysThatItCannotSaveTheConversationAndWhenItIsSavedAgain(t *testing.T) {
	t.Parallel()
	program, write := inTheDatabase(t, nil)
	write(header)
	says := func(params string) {
		t.Helper()
		if signal := program.Extension("_omp/session/persistence", json.RawMessage(params)); !reflect.DeepEqual(signal, agentrun.Signal{}) {
			t.Errorf("%s gives the signal %+v, want none", params, signal)
		}
	}
	want := func(when, code string, began int64) {
		t.Helper()
		since, err := program.Unsaved()
		if told := since.UnixMilli(); began != 0 && told != began || began == 0 && !since.IsZero() {
			t.Errorf("%s the conversation is unsaved since %s, want %d", when, since, began)
		}
		switch {
		case code == "" && err != nil:
			t.Errorf("%s the conversation is unsaved: %v, want it saved", when, err)
		case code != "" && (err == nil || !strings.Contains(err.Error(), "("+code+")")):
			t.Errorf("%s the conversation is unsaved: %v, want the code %s", when, err, code)
		}
	}
	says(`{"sessionId":"` + conversation + `","failed":true,"error":"25006","since":1798862000000}`)
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	agent.Put(conversation, "before the restart")
	if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); err != nil {
		t.Fatal(err)
	}
	want("after a refusal that was told before the answer to the open", "25006", 1798862000000)
	says(`{"sessionId":"another","failed":false}`)
	want("after another conversation is saved", "25006", 1798862000000)
	says(`{"sessionId":"` + conversation + `","failed":false}`)
	want("after the store holds each row again", "", 0)
	says(`{"sessionId":"another","failed":true,"error":"ENOSPC"}`)
	want("after the store refuses another conversation", "", 0)
	says(`{"sessionId":7}`)
	want("after a notice that cannot be read", "", 0)
	says(`{"sessionId":"` + conversation + `","failed":true}`)
	want("after a second refusal, without a code and a time", "no code", 0)
}
