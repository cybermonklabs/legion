package bus

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/topology"
)

// The bucket of Dispatch's list of who may see which project, and its one key.
const (
	AccessListBucket = topology.AccessListBucket
	AccessListKey    = "list"
)

var accessList = leaderKey{
	stream:  "KV_" + AccessListBucket,
	subject: "$KV." + AccessListBucket + "." + AccessListKey,
	replies: repliesOnOwnInbox,
}

// ReadAccessList reads the list from the bucket's leader without creating storage. LeaderAbsent means that the leader lists
// no message of the key, and an error for which BucketMissing holds that there is no bucket. The answer arrives on the
// connection's own inbox, so whoever subscribes that inbox hears the list: client's connection needs an inbox prefix
// that no other login subscribes (WithInboxPrefix).
func ReadAccessList(ctx context.Context, client *Client) (LeaderEntry, error) {
	entry, err := accessList.read(ctx, client)
	if err != nil {
		return LeaderEntry{}, fmt.Errorf("read the stored access list: %w", err)
	}
	return entry, nil
}

// WriteAccessList puts the list over the message at revision previous, 0 where the key has none.
func WriteAccessList(ctx context.Context, client *Client, value []byte, previous uint64) error {
	if _, err := accessList.write(ctx, client, value, &previous); err != nil {
		return fmt.Errorf("write the access list: %w", err)
	}
	return nil
}
