package launcher

import (
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

func TestLauncherReadsFinalWorkspaceSaveFromTheRecordSocket(t *testing.T) {
	t.Parallel()
	const workspace = "/vws/workspaces/acme/widgets/widgets-42"
	for _, tc := range []struct {
		name    string
		enabled *bool
		save    *vwsv1.SaveResult
		want    string
	}{
		{name: "older or fresh sidecar", enabled: proto.Bool(true)},
		{name: "enabled field absent", save: &vwsv1.SaveResult{State: vwsv1.SaveResult_RECORDED}},
		{name: "disabled", enabled: proto.Bool(false), save: &vwsv1.SaveResult{State: vwsv1.SaveResult_RECORDED}},
		{name: "local", enabled: proto.Bool(true), save: &vwsv1.SaveResult{State: vwsv1.SaveResult_LOCAL}, want: "local"},
		{name: "recorded", enabled: proto.Bool(true), save: &vwsv1.SaveResult{State: vwsv1.SaveResult_RECORDED}, want: "recorded"},
		{
			name:    "recorded with a workspace path omitted",
			enabled: proto.Bool(true),
			save:    &vwsv1.SaveResult{State: vwsv1.SaveResult_RECORDED, NotCaptured: [][]byte{[]byte(".jj/op_heads/head")}},
			want:    "local",
		},
		{
			name:    "recorded but deadline omitted a workspace path",
			enabled: proto.Bool(true),
			save:    &vwsv1.SaveResult{State: vwsv1.SaveResult_RECORDED, Uncovered: [][]byte{[]byte("edit.txt")}},
			want:    "local",
		},
		{
			name:    "recorded without optional scratch",
			enabled: proto.Bool(true),
			save:    &vwsv1.SaveResult{State: vwsv1.SaveResult_RECORDED, ScratchNotSaved: true},
			want:    "recorded",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vwsd := vwstest.ServeRecord(t, func(*vwsv1.Request) *vwsv1.Envelope {
				status := &vwsv1.StatusResult{SaveEnabled: tc.enabled, Save: tc.save}
				return vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_Status{Status: status}})
			})
			state, err := workspaceSaveStatus(t.Context(), vwsclient.New(vwsd.Run), workspace)
			if state != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("final workspace save status = %q, %v, want %q", state, err, tc.want)
			}
			if sent := vwsd.Requests(); len(sent) != 1 || sent[0].GetStatus().GetSaveWorkspace() != workspace {
				t.Fatalf("record.sock read %v, want one save status request for %s", sent, workspace)
			}
		})
	}
}
