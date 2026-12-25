package vwsclient

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

func TestStatusAnswersVwsdsState(t *testing.T) {
	t.Parallel()
	vwsd := vwstest.Serve(t, func(*vwsv1.Request) *vwsv1.Envelope {
		return vwstest.Status(vwsv1.StatusResult_UNAVAILABLE, "mknod /dev/fuse: operation not permitted")
	})
	status, err := New(vwsd.Run).Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if status.GetState() != vwsv1.StatusResult_UNAVAILABLE || status.GetReason() != "mknod /dev/fuse: operation not permitted" {
		t.Fatalf("Status = %v, want vwsd's UNAVAILABLE and its reason", status)
	}
	if sent := vwsd.Requests(); len(sent) != 1 || sent[0].GetStatus() == nil {
		t.Fatalf("vwsd read %v, want one status request", sent)
	}
}

func TestMountSendsItsRequestAndAnswersTheResult(t *testing.T) {
	t.Parallel()
	vwsd := vwstest.Serve(t, func(*vwsv1.Request) *vwsv1.Envelope {
		return vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_Mount{Mount: &vwsv1.MountResult{MountId: []byte("m1"), Files: 3}}})
	})
	want := &vwsv1.MountRequest{
		WorkspacePath: "/vws/workspaces/acme/widgets/widgets-42", Repo: "acme/widgets",
		CommitId: bytes.Repeat([]byte{0xab}, 20), Listing: vwsv1.Listing_LAZY, Uid: 1000, Gid: 1000, Workspace: "widgets-42",
	}
	mounted, err := New(vwsd.Run).Mount(t.Context(), want)
	if err != nil {
		t.Fatal(err)
	}
	if string(mounted.GetMountId()) != "m1" || mounted.GetFiles() != 3 {
		t.Fatalf("Mount = %v, want vwsd's result", mounted)
	}
	if sent := vwsd.Requests(); len(sent) != 1 || !proto.Equal(sent[0].GetMount(), want) {
		t.Fatalf("vwsd read %v, want one mount request %v", sent, want)
	}
}

func TestAnErrorAnswerIsTheCallsError(t *testing.T) {
	t.Parallel()
	vwsd := vwstest.Serve(t, func(*vwsv1.Request) *vwsv1.Envelope {
		return vwstest.Failure(vwsv1.Error_INVALID, "lazy listing is not served")
	})
	mounted, err := New(vwsd.Run).Mount(t.Context(), &vwsv1.MountRequest{Listing: vwsv1.Listing_LAZY})
	var answered *Error
	if !errors.As(err, &answered) || answered.Code != vwsv1.Error_INVALID || answered.Message != "lazy listing is not served" {
		t.Fatalf("Mount = %v, %v; want vwsd's INVALID error", mounted, err)
	}
	if !strings.Contains(err.Error(), "lazy listing is not served") {
		t.Errorf("the error %q does not carry vwsd's message", err)
	}
}

func TestAnAnswerOfAnotherMemberIsRefused(t *testing.T) {
	t.Parallel()
	vwsd := vwstest.Serve(t, func(*vwsv1.Request) *vwsv1.Envelope { return vwstest.Mounted("m1") })
	client := New(vwsd.Run)
	if status, err := client.Status(t.Context()); err == nil {
		t.Fatalf("Status took a mount result: %v", status)
	}
	if _, err := client.Mount(t.Context(), &vwsv1.MountRequest{}); err != nil {
		t.Fatalf("control: Mount refused its own member: %v", err)
	}
}

func TestAnOversizedFrameIsRefused(t *testing.T) {
	t.Parallel()
	vwsd := vwstest.ServeRaw(t, func() []byte { return []byte{0xff, 0xff, 0xff, 0xff} })
	_, err := New(vwsd.Run).Status(t.Context())
	if err == nil || !strings.Contains(err.Error(), "4294967295") {
		t.Fatalf("Status = %v, want a refusal naming the frame's length", err)
	}
}

func TestAMissingSocketFailsByItsPath(t *testing.T) {
	t.Parallel()
	run := testtmp.Dir(t, "admin/admin.sock")
	socket := filepath.Join(run, "admin", "admin.sock")
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the run directory already holds %s: %v", socket, err)
	}
	_, err := New(run).Status(t.Context())
	if err == nil || !strings.Contains(err.Error(), socket) {
		t.Fatalf("Status = %v, want a failure naming %s", err, socket)
	}
}

func TestRecordSocketIsInTheRunDirectory(t *testing.T) {
	t.Parallel()
	if got := New(RunDir).RecordSocket(); got != "/vws/run/record.sock" {
		t.Fatalf("RecordSocket = %q, want /vws/run/record.sock", got)
	}
}

func TestChangesUsesRecordSocketAndKeepsBytePaths(t *testing.T) {
	t.Parallel()
	const dir = "/vws/workspaces/acme/widgets/widgets-42"
	const session = "01234567-0123-4567-89ab-0123456789ab"
	want := &vwsv1.ChangesResult{Entries: []*vwsv1.ChangeEntry{
		{Path: []byte("sub/\xff"), Kind: vwsv1.ChangeEntry_FILE},
	}}
	vwsd := vwstest.Serve(t, func(request *vwsv1.Request) *vwsv1.Envelope {
		if request.GetChanges().GetWorkspacePath() != dir || request.GetSessionId() != session {
			return vwstest.Failure(vwsv1.Error_INVALID, "wrong workspace or session")
		}
		return vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_Changes{Changes: want}})
	})
	client := New(vwsd.Run)
	if _, err := client.Changes(t.Context(), dir, session); err == nil || !strings.Contains(err.Error(), "record.sock") {
		t.Fatalf("Changes without record socket: %v, want failure naming record.sock", err)
	}
	vwsd.ListenRecord(t)
	got, err := client.Changes(t.Context(), dir, session)
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("Changes = %v, %v; want %v", got, err, want)
	}
}
