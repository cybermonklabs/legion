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

// Status sends the status member on admin.sock and answers vwsd's StatusResult.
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

// Mount sends every field of its request and answers vwsd's MountResult.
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

// An Error answer is the call's error, with vwsd's code and message, and never a result.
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

// An answer whose member is not the request's is refused: a status request answered with a mount
// result is no status. The control is the same answer to the request it matches.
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

// A frame longer than any answer vwsd sends is refused by its length, before its body is read.
func TestAnOversizedFrameIsRefused(t *testing.T) {
	t.Parallel()
	vwsd := vwstest.ServeRaw(t, func() []byte { return []byte{0xff, 0xff, 0xff, 0xff} })
	_, err := New(vwsd.Run).Status(t.Context())
	if err == nil || !strings.Contains(err.Error(), "4294967295") {
		t.Fatalf("Status = %v, want a refusal naming the frame's length", err)
	}
}

// A run directory with no admin.sock, as a pod whose sidecar never served has, fails the call by
// the socket's path.
func TestAMissingSocketFailsByItsPath(t *testing.T) {
	t.Parallel()
	run := filepath.Dir(testtmp.Socket(t, "admin.sock"))
	if _, err := os.Stat(filepath.Join(run, "admin.sock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the run directory already holds admin.sock: %v", err)
	}
	_, err := New(run).Status(t.Context())
	if err == nil || !strings.Contains(err.Error(), filepath.Join(run, "admin.sock")) {
		t.Fatalf("Status = %v, want a failure naming %s", err, filepath.Join(run, "admin.sock"))
	}
}

// RecordSocket is record.sock in the run directory, the path jj's vws working copy reads changes
// from.
func TestRecordSocketIsInTheRunDirectory(t *testing.T) {
	t.Parallel()
	if got := New(RunDir).RecordSocket(); got != "/vws/run/record.sock" {
		t.Fatalf("RecordSocket = %q, want /vws/run/record.sock", got)
	}
}
