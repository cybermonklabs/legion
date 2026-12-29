package onepassword

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
)

func (w *Writer) PrepareCreate(id string, tags map[string]string) secretstore.Create {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return &create{w: w, id: id, tags: maps.Clone(tags), token: hex.EncodeToString(b[:])}
}

type create struct {
	w     *Writer
	id    string
	tags  map[string]string
	token string
	lost  bool
}

func (c *create) held(active []Item, archived bool) (own *Item, err error) {
	for i := range active {
		if active[i].Cipher[CreateField] == c.token {
			return &active[i], nil
		}
	}
	if len(active) > 0 {
		return nil, secretstore.Failure{Call: "create", Words: c.id + " is already an item of vault " + c.w.vault}
	}
	if archived {
		return nil, secretstore.Failure{Call: "create", Words: c.id + " is an archived item of vault " + c.w.vault + "; restore it, or delete it for good, from the 1Password app's Archive"}
	}
	return nil, nil
}

func (c *create) Begin(ctx context.Context) (secretstore.DiscardOutcome, error) {
	active, archived, err := c.w.titledNow(ctx, c.id)
	if err != nil {
		return secretstore.MadeNothing, err
	}
	_, err = c.held(active, archived)
	return secretstore.MadeNothing, err
}

func (c *create) Store(ctx context.Context, value string) error {
	active, archived, err := c.w.titledNow(ctx, c.id)
	if err != nil {
		return err
	}
	own, err := c.held(active, archived)
	if err != nil {
		return err
	}
	if own != nil {
		return c.finish(ctx, *own, value)
	}
	cipher := maps.Clone(c.tags)
	if cipher == nil {
		cipher = map[string]string{}
	}
	cipher[CreateField] = c.token
	_, err = c.w.call(ctx, func(ctx context.Context) (Item, error) {
		return c.w.client.Create(ctx, Item{Title: c.id, Credential: value, Cipher: cipher})
	})
	if err == nil {
		return nil
	}
	made := failureWithin("create "+c.id+" in 1Password vault "+c.w.vault, err, c.w.deadline)
	if definiteRefusal(err) {
		return made
	}
	active, _, err = c.w.titledNow(ctx, c.id)
	if err != nil {
		return c.unsettled(made)
	}
	for _, item := range active {
		if item.Cipher[CreateField] == c.token {
			return c.finish(ctx, item, value)
		}
	}
	return c.unsettled(made)
}

func (c *create) unsettled(made error) error {
	c.lost = true
	return fmt.Errorf("%w; %s", made, c.Unsettled())
}

func (c *create) finish(ctx context.Context, own Item, value string) error {
	if own.Credential == value {
		return nil
	}
	own.Credential = value
	return c.w.putValue(ctx, c.id, own)
}

func (c *create) Discard(context.Context) (secretstore.DiscardOutcome, error) {
	return secretstore.MadeNothing, nil
}

func (c *create) Unsettled() string {
	if !c.lost {
		return ""
	}
	name := policy.DisplayName(c.w.prefix, c.id)
	return "1Password vault " + c.w.vault + " may hold " + name + ", made with its value, or no " + name + " at all; `" + shellword.Command(c.w.RerunPrefix(), "secret", "show", name) + "` says which"
}

func (c *create) MadeBeforeValue() bool { return false }
