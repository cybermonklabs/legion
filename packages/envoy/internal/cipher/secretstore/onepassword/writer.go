package onepassword

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

type Writer struct {
	*Store
	secretstore.SignIn
	prefix   string
	deadline secretstore.CallDeadline
}

var _ secretstore.Writer = (*Writer)(nil)

func (w *Writer) Close() error { return nil }

func version(item Item) string { return strconv.FormatUint(uint64(item.Version), 10) }

func tagsOf(item Item) map[string]string {
	tags := maps.Clone(item.Cipher)
	if tags == nil {
		tags = map[string]string{}
	}
	delete(tags, CreateField)
	return tags
}

func (w *Writer) titledNow(ctx context.Context, id string) (active []Item, archived bool, err error) {
	ctx, cancel := w.deadline.Bound(ctx)
	defer cancel()
	return w.titled(ctx, id)
}

func (w *Writer) active(ctx context.Context, id string) (Item, error) {
	active, _, err := w.titledNow(ctx, id)
	if err != nil {
		return Item{}, err
	}
	switch len(active) {
	case 0:
		return Item{}, fmt.Errorf("1Password vault %s holds no active item %s: %w", w.vault, id, secretstore.ErrNotFound)
	case 1:
		return active[0], nil
	}
	sources := make([]string, 0, len(active))
	for _, item := range active {
		sources = append(sources, Source(w.vault, item.ID))
	}
	return Item{}, fmt.Errorf("%s is the title of %d active items of vault %s (%s), so no write can tell which is the secret: archive all but one in the 1Password app", id, len(active), w.vault, strings.Join(sources, ", "))
}

func (w *Writer) Set(ctx context.Context, id, value string) error {
	item, err := w.active(ctx, id)
	if err != nil {
		return err
	}
	if item.Credential == value {
		return nil
	}
	item.Credential = value
	return w.putValue(ctx, id, item)
}

func (w *Writer) putValue(ctx context.Context, id string, item Item) error {
	what := "write " + id + "'s value to 1Password vault " + w.vault
	put, err := w.call(ctx, func(ctx context.Context) (Item, error) { return w.client.Put(ctx, item) })
	if err != nil {
		return openOutcome(failureWithin(what, err, w.deadline))
	}
	if put.Version != item.Version+1 {
		return secretstore.TagsLanded{Err: fmt.Errorf("%s: the new value was written, but the item went from version %d to %d, so another write came between this write's read and the write, and the whole item this write sent may have undone it: read %s's value and tags, and write again what that write meant", what, item.Version, put.Version, id)}
	}
	return nil
}

func openOutcome(err error) error {
	if err == nil || definiteRefusal(err) {
		return err
	}
	return secretstore.OutcomeUnknown{Err: err}
}

func (w *Writer) call(ctx context.Context, do func(ctx context.Context) (Item, error)) (Item, error) {
	ctx, cancel := w.deadline.Bound(ctx)
	defer cancel()
	return do(ctx)
}

func (w *Writer) CurrentTags(ctx context.Context, id string) (secretstore.HeldTags, error) {
	item, err := w.active(ctx, id)
	if err != nil {
		return secretstore.HeldTags{}, err
	}
	return secretstore.HeldTags{Tags: tagsOf(item), Etag: version(item), Source: Source(w.vault, item.ID)}, nil
}

func (w *Writer) SetTags(ctx context.Context, id string, held secretstore.HeldTags, tags map[string]string, check secretstore.TagCheck) error {
	return w.writeTags(ctx, id, held, check, func(cipher map[string]string) { maps.Copy(cipher, tags) })
}

func (w *Writer) RemoveTags(ctx context.Context, id string, held secretstore.HeldTags, keys []string, check secretstore.TagCheck) error {
	return w.writeTags(ctx, id, held, check, func(cipher map[string]string) {
		for _, key := range keys {
			delete(cipher, key)
		}
	})
}

func (w *Writer) writeTags(ctx context.Context, id string, held secretstore.HeldTags, check secretstore.TagCheck, change func(map[string]string)) error {
	item, err := w.active(ctx, id)
	if err != nil {
		return err
	}
	if held.Etag != "" && version(item) != held.Etag {
		return secretstore.ErrTagsChanged
	}
	after := maps.Clone(item.Cipher)
	if after == nil {
		after = map[string]string{}
	}
	change(after)
	set := map[string]string{}
	for key, value := range after {
		if was, held := item.Cipher[key]; !held || was != value {
			set[key] = value
		}
	}
	var removed []string
	for key := range item.Cipher {
		if _, kept := after[key]; !kept {
			removed = append(removed, key)
		}
	}
	_, err = w.call(ctx, func(ctx context.Context) (Item, error) { return w.client.PutTags(ctx, item, set, removed) })
	if err != nil {
		return openOutcome(failureWithin("write "+id+"'s tags to 1Password vault "+w.vault, err, w.deadline))
	}
	if check.Holds == nil {
		return nil
	}
	now, err := w.CurrentTags(ctx, id)
	if err != nil {
		return secretstore.TagsLanded{Err: fmt.Errorf("the retag was written, but reading its tags back failed, so whether another write changed them beside it is unknown: %w", err)}
	}
	if err := check.Holds(now.Tags); err != nil {
		return secretstore.TagsLanded{Err: err}
	}
	return nil
}

func (w *Writer) Delete(ctx context.Context, id string) (time.Time, error) {
	item, err := w.active(ctx, id)
	if err != nil {
		return time.Time{}, err
	}
	ctx, cancel := w.deadline.Bound(ctx)
	defer cancel()
	return time.Time{}, openOutcome(failureWithin("archive "+id+" in 1Password vault "+w.vault, w.client.Archive(ctx, item.ID), w.deadline))
}

func (w *Writer) Restore(_ context.Context, id string) error {
	return fmt.Errorf("%w: 1Password has no call that restores an archived item; restore the item %s from the 1Password app's Archive", secretstore.ErrNoRestore, id)
}
