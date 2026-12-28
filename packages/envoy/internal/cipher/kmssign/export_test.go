package kmssign

import (
	"context"
	"sync/atomic"
	"time"

	"cloud.google.com/go/kms/apiv1/kmspb"
	gax "github.com/googleapis/gax-go/v2"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeKeyManagement struct {
	closed chan<- struct{}
	called func(context.Context)
}

func (f fakeKeyManagement) AsymmetricSign(ctx context.Context, _ *kmspb.AsymmetricSignRequest, _ ...gax.CallOption) (*kmspb.AsymmetricSignResponse, error) {
	f.called(ctx)
	return nil, status.Error(codes.Internal, "the fake Cloud KMS signs nothing")
}

func (f fakeKeyManagement) GetPublicKey(ctx context.Context, _ *kmspb.GetPublicKeyRequest, _ ...gax.CallOption) (*kmspb.PublicKey, error) {
	f.called(ctx)
	return nil, status.Error(codes.Internal, "the fake Cloud KMS holds no public key")
}

func (f fakeKeyManagement) Encrypt(ctx context.Context, _ *kmspb.EncryptRequest, _ ...gax.CallOption) (*kmspb.EncryptResponse, error) {
	f.called(ctx)
	return nil, status.Error(codes.Internal, "the fake Cloud KMS seals nothing")
}

func (f fakeKeyManagement) Decrypt(ctx context.Context, _ *kmspb.DecryptRequest, _ ...gax.CallOption) (*kmspb.DecryptResponse, error) {
	f.called(ctx)
	return nil, status.Error(codes.Internal, "the fake Cloud KMS opens nothing")
}

func (f fakeKeyManagement) Close() error {
	f.closed <- struct{}{}
	return nil
}

func FakeClientForTest(c *Client, stall bool) (closed <-chan struct{}, release func()) {
	closes := make(chan struct{}, 8)
	released := make(chan struct{})
	c.newClient = func(context.Context, ...option.ClientOption) (keyManagement, error) {
		if stall {
			<-released
		}
		return fakeKeyManagement{closed: closes, called: func(context.Context) {}}, nil
	}
	var once atomic.Bool
	return closes, func() {
		if once.CompareAndSwap(false, true) {
			close(released)
		}
	}
}

func DeadlineForTest(c *Client) (ofLastCall func() time.Time) {
	var deadline time.Time
	c.newClient = func(context.Context, ...option.ClientOption) (keyManagement, error) {
		return fakeKeyManagement{called: func(ctx context.Context) { deadline, _ = ctx.Deadline() }}, nil
	}
	return func() time.Time { return deadline }
}

func MakingForTest(c *Client) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.making
}
