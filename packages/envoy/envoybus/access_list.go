package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
)

// AccessList is Dispatch's connection to the bucket of its list of who may see which project, for the three calls of its
// grant alone: the stream's information, the read at the leader and the write of the one key.
type AccessList struct {
	client *bus.Client
}

// ConnectAccessList connects in the background. The list arrives under replies, so replies is a prefix that no other login
// subscribes (natsgrant.DispatchReplyPrefix). It tries each server once before it returns, unless an option of
// bus.StartTries says otherwise.
func ConnectAccessList(name string, urls []string, environment func(string) (string, bool), credential natscred.Credential, replies string, options ...bus.ConnectOption) (*AccessList, error) {
	option, err := bus.WithProcessCredential(credential)
	if err != nil {
		return nil, err
	}
	options = append(options, connectOptions(name, environment)...)
	client, err := bus.Connect(urls, append(options, option, bus.WithInboxPrefix(replies))...)
	if err != nil {
		return nil, err
	}
	return &AccessList{client: client}, nil
}

func (a *AccessList) Connected() bool { return a.client.Connected() }

func (a *AccessList) Close() { a.client.Close() }

// Read answers what stands in the bucket at its leader and its revision there: no value where a delete left its mark, and
// revision 0 where the key has no message. An error for which BucketMissing holds says that there is no bucket.
func (a *AccessList) Read(ctx context.Context) (value []byte, revision uint64, err error) {
	entry, err := bus.ReadAccessList(ctx, a.client)
	return entry.Value, entry.Revision, err
}

// Write puts value in the place of what Read answered at revision, and refuses it where something else stands there by now.
func (a *AccessList) Write(ctx context.Context, value []byte, revision uint64) error {
	return bus.WriteAccessList(ctx, a.client, value, revision)
}
