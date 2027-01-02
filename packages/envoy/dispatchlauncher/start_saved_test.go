package dispatchlauncher

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/launcherwire"
)

func startSavedReport(t *testing.T, dir, key, session, attempt string, launch, number int) {
	t.Helper()
	startWrite(t, dir, key+".json", fmt.Sprintf(`{"v":1,"key":%q,"kind":"report","method":"PUT","path":"/api/v2/issues/TASK-12/runs/%s/reports","body":"{\"summary\":\"Built widget\",\"launch\":%d,\"binding_id\":\"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb\"}","issue":"TASK-12","attempt":%q,"launch":%d,"binding_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","session":%q,"saved_at":"2027-01-01T15:00:01.001Z","number":%d}`,
		key, attempt, launch, attempt, launch, session, number))
}

func startSavedWait(t *testing.T, dir, key, session, attempt string, launch, number int) {
	t.Helper()
	startWrite(t, dir, key+".json", fmt.Sprintf(`{"v":1,"key":%q,"kind":"wait","method":"PUT","path":"/api/v2/issues/TASK-12/workflow/waits/%s","body":"{\"task_wait\":{\"task_key\":\"build\",\"attempt\":\"%s\",\"launch\":%d,\"binding_id\":\"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb\",\"session\":\"%s\",\"team_run\":\"cccccccc-cccc-4ccc-8ccc-cccccccccccc\",\"waiting_on\":\"task inputs\",\"wake_at\":\"2027-01-01T16:00:00Z\"}}","own_job":false,"issue":"TASK-12","attempt":%q,"launch":%d,"binding_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","session":%q,"saved_at":"2027-01-01T15:00:01.001Z","number":%d}`,
		key, key, attempt, launch, session, attempt, launch, session, number))
}

func startSavedAnswer(t *testing.T, dir, key string, status int, body string) {
	t.Helper()
	startWrite(t, dir, key+".answer.json", fmt.Sprintf(`{"status":%d,"body":%q,"at":"2027-01-01T15:01:00Z"}`, status, body))
}

func startAssertFailed(t *testing.T, data string, want launcherwire.TaskFailed) {
	t.Helper()
	state, err := launcherwire.DecodeTaskState([]byte(data))
	if err != nil || state != want {
		t.Errorf("task.json = %#v, %v, want %#v", state, err, want)
	}
}
