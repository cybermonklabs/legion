// Package vwsclient is Legion's client of vwsd's pod sockets (lattice.vws.v1): the admin socket
// `workspace-init provision --virtual` asks for the sidecar's state and mounts the issue's
// workspace through, and the record socket jj reads changes and the shim mounts task copies through.
package vwsclient

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"

	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

// RunDir is the directory a virtual-mode pod's vwsd serves its sockets in, on the `vws` volume the
// sidecar, workspace-init and the roles mount at /vws.
const RunDir = "/vws/run"

// maxFrame bounds the length of an answer the client reads. A status answer lists one entry for
// each mount, and a mount answer is a few numbers, so no answer vwsd sends comes near it; a length
// past it is refused before a byte of its body is read.
const maxFrame = 1 << 20

// Client calls vwsd's pod sockets in one run directory, one request per connection, each message
// a 4-byte big-endian length and then an Envelope.
type Client struct {
	run string
}

// New is the client of the vwsd that serves its sockets in run (RunDir in a pod).
func New(run string) *Client { return &Client{run: run} }

// RecordSocket is the socket jj's vws working copy reads a workspace's record of changes from
// (`jj workspace add --vws-record`).
func (c *Client) RecordSocket() string { return filepath.Join(c.run, "record.sock") }

// AdminDir is the directory of the run directory that holds the admin socket, and nothing else:
// role-init hides that directory from every role (internal/launcher's hideAdminSocket), and a
// mount over the socket file itself would go when vwsd unlinks it on a restart.
const AdminDir = "admin"

func (c *Client) adminSocket() string { return filepath.Join(c.run, AdminDir, "admin.sock") }

// Error is an Error vwsd answered in place of a result.
type Error struct {
	Code    vwsv1.Error_Code
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("vwsd answered %s: %s", e.Code, e.Message) }

// Status is the sidecar's state: READY, or UNAVAILABLE with the first step of its start that
// failed.
func (c *Client) Status(ctx context.Context) (*vwsv1.StatusResult, error) {
	answer, err := c.call(ctx, c.adminSocket(), &vwsv1.Request{Member: &vwsv1.Request_Status{Status: &vwsv1.StatusRequest{}}})
	if err != nil {
		return nil, err
	}
	status := answer.GetStatus()
	if status == nil {
		return nil, fmt.Errorf("vwsd answered a status request with %v", answer.GetMember())
	}
	return status, nil
}

// Mount has vwsd mount request's workspace: the commit's tree as the lower layer, an empty upper
// directory, and the overlay at the workspace path.
func (c *Client) Mount(ctx context.Context, request *vwsv1.MountRequest) (*vwsv1.MountResult, error) {
	answer, err := c.call(ctx, c.adminSocket(), &vwsv1.Request{Member: &vwsv1.Request_Mount{Mount: request}})
	if err != nil {
		return nil, err
	}
	mounted := answer.GetMount()
	if mounted == nil {
		return nil, fmt.Errorf("vwsd answered a mount request with %v", answer.GetMember())
	}
	return mounted, nil
}

// MountTaskCopy asks the role-visible socket to mount a task beside the issue workspace.
func (c *Client) MountTaskCopy(ctx context.Context, request *vwsv1.MountTaskCopyRequest) (*vwsv1.MountTaskCopyResult, error) {
	answer, err := c.call(ctx, c.RecordSocket(), &vwsv1.Request{Member: &vwsv1.Request_MountTaskCopy{MountTaskCopy: request}})
	if err != nil {
		return nil, err
	}
	if mounted := answer.GetMountTaskCopy(); mounted != nil {
		return mounted, nil
	}
	return nil, fmt.Errorf("vwsd answered a task mount request with %v", answer.GetMember())
}

// UnmountTaskCopy leaves a busy task mounted and reports vwsd's refusal to its caller.
func (c *Client) UnmountTaskCopy(ctx context.Context, request *vwsv1.UnmountTaskCopyRequest) error {
	answer, err := c.call(ctx, c.RecordSocket(), &vwsv1.Request{Member: &vwsv1.Request_UnmountTaskCopy{UnmountTaskCopy: request}})
	if err != nil {
		return err
	}
	if answer.GetUnmountTaskCopy() == nil {
		return fmt.Errorf("vwsd answered a task unmount request with %v", answer.GetMember())
	}
	return nil
}

// call sends request on a connection of its own to socket and reads the one answer, a
// Response or an Error (Error). ctx ends the dial and, through the connection's close, any read or
// write it is waiting in.
func (c *Client) call(ctx context.Context, socket string, request *vwsv1.Request) (*vwsv1.Response, error) {
	request.SessionId = os.Getenv("LEGION_SESSION_ID")
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("dial vwsd at %s: %w", socket, err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	answer, err := exchange(conn, &vwsv1.Envelope{Body: &vwsv1.Envelope_Request{Request: request}})
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("call vwsd at %s: %w", socket, context.Cause(ctx))
		}
		return nil, fmt.Errorf("call vwsd at %s: %w", socket, err)
	}
	if failed := answer.GetError(); failed != nil {
		return nil, &Error{Code: failed.GetCode(), Message: failed.GetMessage()}
	}
	response := answer.GetResponse()
	if response == nil {
		return nil, fmt.Errorf("vwsd at %s answered neither a response nor an error", socket)
	}
	return response, nil
}

// exchange writes envelope as one frame on conn and reads one frame back.
func exchange(conn io.ReadWriter, envelope *vwsv1.Envelope) (*vwsv1.Envelope, error) {
	body, err := proto.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	frame := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(body)), uint32(len(body)))
	if _, err := conn.Write(append(frame, body...)); err != nil {
		return nil, fmt.Errorf("write the request: %w", err)
	}
	var size [4]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		return nil, fmt.Errorf("read the answer's length: %w", err)
	}
	length := binary.BigEndian.Uint32(size[:])
	if length > maxFrame {
		return nil, fmt.Errorf("the answer's length is %d bytes, more than the %d an answer may take", length, maxFrame)
	}
	answer := make([]byte, length)
	if _, err := io.ReadFull(conn, answer); err != nil {
		return nil, fmt.Errorf("read the answer: %w", err)
	}
	var decoded vwsv1.Envelope
	if err := proto.Unmarshal(answer, &decoded); err != nil {
		return nil, fmt.Errorf("decode the answer: %w", err)
	}
	return &decoded, nil
}

// MoveBase replaces the workspace's lower layer, carrying the named upper paths. BUSY leaves
// the old mount untouched and names its holder in Error.Message.
func (c *Client) MoveBase(ctx context.Context, request *vwsv1.MoveBaseRequest) (*vwsv1.MoveBaseResult, error) {
	answer, err := c.call(ctx, c.adminSocket(), &vwsv1.Request{Member: &vwsv1.Request_MoveBase{MoveBase: request}})
	if err != nil {
		return nil, err
	}
	moved := answer.GetMoveBase()
	if moved == nil {
		return nil, fmt.Errorf("vwsd answered a move request with %v", answer.GetMember())
	}
	return moved, nil
}
