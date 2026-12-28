package onepasswordtest

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/secretstoretest"
)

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
