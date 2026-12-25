package vwsclient

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"path/filepath"

	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

const RunDir = "/vws/run"

const maxFrame = 1 << 20

type Client struct {
	run string
}

func New(run string) *Client { return &Client{run: run} }

func (c *Client) RecordSocket() string { return filepath.Join(c.run, "record.sock") }

const AdminDir = "admin"

func (c *Client) adminSocket() string { return filepath.Join(c.run, AdminDir, "admin.sock") }

type Error struct {
	Code    vwsv1.Error_Code
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("vwsd answered %s: %s", e.Code, e.Message) }

func (c *Client) Status(ctx context.Context) (*vwsv1.StatusResult, error) {
	answer, err := c.call(ctx, &vwsv1.Request{Member: &vwsv1.Request_Status{Status: &vwsv1.StatusRequest{}}})
	if err != nil {
		return nil, err
	}
	status := answer.GetStatus()
	if status == nil {
		return nil, fmt.Errorf("vwsd answered a status request with %v", answer.GetMember())
	}
	return status, nil
}

func (c *Client) Mount(ctx context.Context, request *vwsv1.MountRequest) (*vwsv1.MountResult, error) {
	answer, err := c.call(ctx, &vwsv1.Request{Member: &vwsv1.Request_Mount{Mount: request}})
	if err != nil {
		return nil, err
	}
	mounted := answer.GetMount()
	if mounted == nil {
		return nil, fmt.Errorf("vwsd answered a mount request with %v", answer.GetMember())
	}
	return mounted, nil
}

func (c *Client) Unmount(ctx context.Context, workspace string) error {
	answer, err := c.call(ctx, &vwsv1.Request{Member: &vwsv1.Request_Unmount{Unmount: &vwsv1.UnmountRequest{WorkspacePath: workspace}}})
	if err != nil {
		return err
	}
	if answer.GetUnmount() == nil {
		return fmt.Errorf("vwsd answered an unmount request with %T", answer.GetMember())
	}
	return nil
}

func (c *Client) Changes(ctx context.Context, workspace, session string) (*vwsv1.ChangesResult, error) {
	request := &vwsv1.Request{
		Member:    &vwsv1.Request_Changes{Changes: &vwsv1.ChangesRequest{WorkspacePath: workspace}},
		SessionId: session,
	}
	answer, err := callSocket(ctx, c.RecordSocket(), request, maxRecordFrame)
	if err != nil {
		return nil, err
	}
	changes := answer.GetChanges()
	if changes == nil {
		return nil, fmt.Errorf("vwsd answered a changes request with %T", answer.GetMember())
	}
	return changes, nil
}

func (c *Client) call(ctx context.Context, request *vwsv1.Request) (*vwsv1.Response, error) {
	return callSocket(ctx, c.adminSocket(), request, maxFrame)
}

const maxRecordFrame = 128 << 20

func callSocket(ctx context.Context, socket string, request *vwsv1.Request, limit uint32) (*vwsv1.Response, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("dial vwsd at %s: %w", socket, err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	answer, err := exchange(conn, &vwsv1.Envelope{Body: &vwsv1.Envelope_Request{Request: request}}, limit)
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

func exchange(conn io.ReadWriter, envelope *vwsv1.Envelope, limit uint32) (*vwsv1.Envelope, error) {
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
	if length > limit {
		return nil, fmt.Errorf("the answer's length is %d bytes, more than the %d an answer may take", length, limit)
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
