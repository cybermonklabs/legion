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

// fakeKeyManagement fails every call but Close, whose calls it counts.
type fakeKeyManagement struct{ closes *atomic.Int32 }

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
	f.closes.Add(1)
	return nil
}

// FakeClientForTest makes every Cloud KMS client c makes a fake that signs nothing, and, with
// stall, makes each make wait until release is called. closes is how many made clients were closed.
func FakeClientForTest(c *Client, stall bool) (closes func() int, release func()) {
	var closed atomic.Int32
	released := make(chan struct{})
	c.newClient = func(context.Context, ...option.ClientOption) (keyManagement, error) {
		if stall {
			<-released
		}
		return fakeKeyManagement{closes: &closed}, nil
	}
	var once atomic.Bool
	return func() int { return int(closed.Load()) }, func() {
		if once.CompareAndSwap(false, true) {
			close(released)
		}
	}
}
