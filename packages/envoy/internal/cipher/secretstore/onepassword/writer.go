package onepassword

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// Writer is the 1Password store's writer: the Store over the vault the broker's settings name,
// read and written with the CLI's own sign-in (SignIn), so the vault's permissions decide each
// write. Each write reads the items of its name fresh (Store.titled) before it writes.
type Writer struct {
	*Store
	secretstore.SignIn
	// prefix is the agent secrets' title prefix the broker's settings name, from which a printed
	// command names a secret as a session asks for it.
	prefix string
	// read is Options.Read as the writer was opened with it, nil for none.
	read func(ctx context.Context, source string, read func(ctx context.Context, source string) (string, error)) (string, error)
	// deadline bounds each store call it makes (secretstore.WriterOptions.CallDeadline).
	deadline secretstore.CallDeadline
}

var _ secretstore.Writer = (*Writer)(nil)

// Read answers the secret's value as the Store does, through Options.Read where one is set.
func (w *Writer) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	read := func(ctx context.Context, source string) (string, error) { return w.Store.Read(ctx, source, opts) }
	if w.read != nil {
		return w.read(ctx, source, read)
	}
	return read(ctx, source)
}

// Close holds nothing open: the SDK releases its client when the writer is collected.
func (w *Writer) Close() error { return nil }

// version is an item's Version as a held read's etag.
func version(item Item) string { return strconv.FormatUint(uint64(item.Version), 10) }

// tagsOf is an item's tags: its cipher fields but the create token.
func tagsOf(item Item) map[string]string {
	tags := maps.Clone(item.Cipher)
	if tags == nil {
		tags = map[string]string{}
	}
	delete(tags, CreateField)
	return tags
}

// titledNow is the store's fresh read of the items titled id (Store.titled) under a call deadline
// of its own, taken from ctx: each read and write of the writer gets the whole deadline, so one
// that used its deadline up leaves the next its own.
func (w *Writer) titledNow(ctx context.Context, id string) (active []Item, archived bool, err error) {
	ctx, cancel := w.deadline.Bound(ctx)
	defer cancel()
	return w.titled(ctx, id)
}

// active is the one active item titled id, read fresh: ErrNotFound where the vault holds none, and
// a refusal naming each where it holds more than one, which no write may choose between.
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

// Set replaces the active item's credential if the current value differs.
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

// putValue writes item, an item as the client read it with a new credential, through Put, which
// sends the whole item: the value must stay off op's command line, so no field assignment can
// carry it. Through op, 1Password takes that write even where another writer changed the item
// since it was read, and the write then puts back what that writer changed. So putValue reads the
// Version 1Password answers for the write, and where it is not one past the read's, another write
// came between them: the value stands, and putValue answers secretstore.TagsLanded, a write's
// error that came after the write landed, saying that other write may have been undone. Through
// the SDK such a write is refused (ErrStale) and nothing is written.
func (w *Writer) putValue(ctx context.Context, id string, item Item) error {
	what := "write " + id + "'s value to 1Password vault " + w.vault
	put, err := w.call(ctx, func(ctx context.Context) (Item, error) { return w.client.Put(ctx, item) })
	if err != nil {
		return failureWithin(what, err, w.deadline)
	}
	if put.Version != item.Version+1 {
		return secretstore.TagsLanded{Err: fmt.Errorf("%s: the new value was written, but the item went from version %d to %d, so another write came between this write's read and the write, and the whole item this write sent may have undone it: read %s's value and tags, and write again what that write meant", what, item.Version, put.Version, id)}
	}
	return nil
}

// call makes one client call under the writer's call deadline.
func (w *Writer) call(ctx context.Context, do func(ctx context.Context) (Item, error)) (Item, error) {
	ctx, cancel := w.deadline.Bound(ctx)
	defer cancel()
	return do(ctx)
}

// CurrentTags reads the item's tags, with its Version as their etag and its source.
func (w *Writer) CurrentTags(ctx context.Context, id string) (secretstore.HeldTags, error) {
	item, err := w.active(ctx, id)
	if err != nil {
		return secretstore.HeldTags{}, err
	}
	return secretstore.HeldTags{Tags: tagsOf(item), Etag: version(item), Source: Source(w.vault, item.ID)}, nil
}

// SetTags writes tags, keeping every other cipher field (writeTags).
func (w *Writer) SetTags(ctx context.Context, id string, held secretstore.HeldTags, tags map[string]string, check secretstore.TagCheck) error {
	return w.writeTags(ctx, id, held, check, func(cipher map[string]string) { maps.Copy(cipher, tags) })
}

// RemoveTags removes keys, keeping every other cipher field (writeTags).
func (w *Writer) RemoveTags(ctx context.Context, id string, held secretstore.HeldTags, keys []string, check secretstore.TagCheck) error {
	return w.writeTags(ctx, id, held, check, func(cipher map[string]string) {
		for _, key := range keys {
			delete(cipher, key)
		}
	})
}

// writeTags reads the item fresh and refuses with ErrTagsChanged, writing nothing, where its
// Version moved since held was read; else it applies change to a copy of its cipher fields and
// writes the tags that changed alone (PutTags), never the credential. Through the SDK, 1Password
// refuses a write naming an older Version, so another writer's write between this read and the
// write makes it write nothing (ErrStale, which is ErrTagsChanged). The SDK answered "The
// submitted item is not up to date. Refetch the item and retry the request." op 2.41.1 takes
// such a write, and its field assignments keep every field they do not name, so another writer's
// new credential survives it; but a tag both writers wrote is this write's. A write that 1Password
// answered with no definite refusal may have landed (secretstore.TagsUnknown). After the write the
// tags are read back and held to check, which is what still guards a tag write through op, and
// check's refusal, or a read-back that failed, comes after the write landed
// (secretstore.TagsLanded). With no check it reads nothing back.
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
		err = failureWithin("write "+id+"'s tags to 1Password vault "+w.vault, err, w.deadline)
		if definiteRefusal(err) {
			return err
		}
		return secretstore.TagsUnknown{Err: err}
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

// Delete moves the one active item titled id to the vault's Archive, from which a person restores
// it, or deletes it for good, in the 1Password app; it answers the zero time, since 1Password
// keeps an archived item with no end.
func (w *Writer) Delete(ctx context.Context, id string) (time.Time, error) {
	item, err := w.active(ctx, id)
	if err != nil {
		return time.Time{}, err
	}
	ctx, cancel := w.deadline.Bound(ctx)
	defer cancel()
	return time.Time{}, failureWithin("archive "+id+" in 1Password vault "+w.vault, w.client.Archive(ctx, item.ID), w.deadline)
}

// Restore refuses: neither the SDK's ItemsAPI (items.go, v0.4.1) nor op (`op item --help`, 2.41.1)
// has a call that restores an archived item, so a person restores it in the 1Password app.
func (w *Writer) Restore(_ context.Context, id string) error {
	return fmt.Errorf("%w: 1Password has no call that restores an archived item; restore the item %s from the 1Password app's Archive", secretstore.ErrNoRestore, id)
}
