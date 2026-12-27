package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var (
	// ErrNativeRemovalTimeout is an unfollow request that received no answer before its deadline.
	ErrNativeRemovalTimeout error = bus.ErrNativeRemovalTimeout
	// ErrNativeRemovalPermission is a permission refusal of the request subject or reply inbox.
	ErrNativeRemovalPermission error = bus.ErrNativeRemovalPermission
	// ErrTransferUnreadable is a subject its stream's leader lists but cannot read.
	ErrTransferUnreadable error = bus.ErrUnreadableSubject
)

// NativeRemovalClient owns a connection dedicated to Dispatch's native removal operations.
type NativeRemovalClient struct{ client *bus.NativeRemovalClient }

// ConnectNativeRemoval opens the connection in the background using environment's credentials.
// A nonempty inboxPrefix names its reply inboxes; an empty prefix keeps nats.go's default.
func ConnectNativeRemoval(name string, urls []string, environment func(string) (string, bool), inboxPrefix string) (*NativeRemovalClient, error) {
	options := []bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(environment), bus.WithConnectInBackground(), bus.WithSilentCutDetection()}
	if inboxPrefix != "" {
		options = append(options, bus.WithInboxPrefix(inboxPrefix))
	}
	client, err := bus.ConnectNativeRemoval(urls, options...)
	if err != nil {
		return nil, err
	}
	return &NativeRemovalClient{client: client}, nil
}

// Connected reports whether the client is connected to NATS now.
func (c *NativeRemovalClient) Connected() bool { return c.client.Connected() }

// ConnectionChanged is closed at the client's next connect or disconnect.
func (c *NativeRemovalClient) ConnectionChanged() <-chan struct{} {
	return c.client.ConnectionChanged()
}

// ProbeTransferRead makes the two requests of TransferState, for a subject no transfer record is
// stored on, and returns nil once each is answered, an error answer included.
func (c *NativeRemovalClient) ProbeTransferRead(ctx context.Context) error {
	return c.client.ProbeTransferRead(ctx)
}

// DispatchUnfollow sends one request under a request id it draws, without validating it, and returns
// its decoded answer.
func (c *NativeRemovalClient) DispatchUnfollow(ctx context.Context, identity string, request listenerwire.CatchupDispatchUnfollowRequest) (listenerwire.CatchupDispatchUnfollowAnswer, error) {
	return c.client.DispatchUnfollow(ctx, identity, request)
}

// TransferState returns the transfer state, or an empty state for no key, and whether its bucket exists.
func (c *NativeRemovalClient) TransferState(ctx context.Context, sid string) (native.TransferState, bool, error) {
	return c.client.TransferState(ctx, sid)
}

// TransferBucket returns the transfer stream's creation time, or absent.
func (c *NativeRemovalClient) TransferBucket(ctx context.Context) (time.Time, bool, error) {
	return c.client.TransferBucket(ctx)
}

// Close closes the connection.
func (c *NativeRemovalClient) Close() { c.client.Close() }
