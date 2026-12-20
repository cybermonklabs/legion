package onepasswordtest

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
)

// StoreRig is the store contract's rig over client, a client of vault: each fixture is an API
// Credential item it makes under prefix through client, its value the credential and its tags the
// cipher section's fields, archived for one scheduled for deletion. A fixture written again is read
// first and its new title, value and tags written onto what was read (onepassword.ErrUnreadPut).
// Every item of a vault is on that vault's own encryption, and no create leaves an item waiting for
// its value, so the rig sets neither OffKey nor Unfilled: it can hold neither an off-key nor an
// Unfilled secret. The registry runs it over the fake on every push, with a fake clock; the live
// run gives it the SDK client and the wall clock, so the rig a real vault meets is the one every
// push proves.
func StoreRig(client onepassword.Client, vault, prefix string, now func() time.Time, pass func(t *testing.T, d time.Duration)) secretstoretest.StoreRig {
	ids := map[string]string{}
	return secretstoretest.StoreRig{
		Store: onepassword.New(client, vault, onepassword.Unlimited, now), Prefix: prefix,
		ReadLag: onepassword.ReadLag, Pass: pass,
		Put: func(t *testing.T, f secretstoretest.Fixture) {
			t.Helper()
			ctx := context.Background()
			title := prefix + f.Slug
			if f.Outside {
				title = "x" + title
			}
			held, err := putFixture(ctx, client, ids[f.Slug], title, f.Value, f.Tags)
			if err != nil {
				t.Fatalf("put %s: %v", title, err)
			}
			ids[f.Slug] = held.ID
			if f.Deleted {
				if err := client.Archive(ctx, held.ID); err != nil {
					t.Fatalf("archive %s: %v", title, err)
				}
			}
		},
		Remove: func(t *testing.T, slug string) {
			t.Helper()
			if err := client.Archive(context.Background(), ids[slug]); err != nil {
				t.Fatalf("archive %s: %v", slug, err)
			}
		},
	}
}

// putFixture makes an item titled title where id names none, and otherwise reads the item of id
// and writes title, value and tags onto what it read.
func putFixture(ctx context.Context, client onepassword.Client, id, title, value string, tags map[string]string) (onepassword.Item, error) {
	if id == "" {
		return client.Create(ctx, onepassword.Item{Title: title, Credential: value, Cipher: maps.Clone(tags)})
	}
	read, err := client.Get(ctx, id)
	if err != nil {
		return onepassword.Item{}, err
	}
	if len(read) != 1 {
		return onepassword.Item{}, fmt.Errorf("read %s: %d items", id, len(read))
	}
	item := read[0]
	item.Title, item.Credential, item.Cipher = title, value, maps.Clone(tags)
	return client.Put(ctx, item)
}
