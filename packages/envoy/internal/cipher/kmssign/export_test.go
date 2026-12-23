package kmssign

import (
	"context"
	"sync/atomic"

	"cloud.google.com/go/kms/apiv1/kmspb"
	gax "github.com/googleapis/gax-go/v2"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeKeyManagement fails every call but Close, each of which it signals on closed.
type fakeKeyManagement struct{ closed chan<- struct{} }

func (fakeKeyManagement) AsymmetricSign(context.Context, *kmspb.AsymmetricSignRequest, ...gax.CallOption) (*kmspb.AsymmetricSignResponse, error) {
	return nil, status.Error(codes.Internal, "the fake Cloud KMS signs nothing")
}

func (fakeKeyManagement) GetPublicKey(context.Context, *kmspb.GetPublicKeyRequest, ...gax.CallOption) (*kmspb.PublicKey, error) {
	return nil, status.Error(codes.Internal, "the fake Cloud KMS holds no public key")
}

func (fakeKeyManagement) Encrypt(context.Context, *kmspb.EncryptRequest, ...gax.CallOption) (*kmspb.EncryptResponse, error) {
	return nil, status.Error(codes.Internal, "the fake Cloud KMS seals nothing")
}

func (fakeKeyManagement) Decrypt(context.Context, *kmspb.DecryptRequest, ...gax.CallOption) (*kmspb.DecryptResponse, error) {
	return nil, status.Error(codes.Internal, "the fake Cloud KMS opens nothing")
}

func (f fakeKeyManagement) Close() error {
	f.closed <- struct{}{}
	return nil
}

// FakeClientForTest makes every Cloud KMS client c makes a fake that signs nothing, and, with
// stall, makes each make wait until release is called. closed receives once per made client closed.
func FakeClientForTest(c *Client, stall bool) (closed <-chan struct{}, release func()) {
	closes := make(chan struct{}, 8)
	released := make(chan struct{})
	c.newClient = func(context.Context, ...option.ClientOption) (keyManagement, error) {
		if stall {
			<-released
		}
		return fakeKeyManagement{closed: closes}, nil
	}
	var once atomic.Bool
	return closes, func() {
		if once.CompareAndSwap(false, true) {
			close(released)
		}
	}
}

func MakingForTest(c *Client) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.making
}
