package onepassword

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

type State string

const (
	StateActive   State = "active"
	StateArchived State = "archived"
)

type Overview struct {
	ID, Title string
	State     State
	UpdatedAt time.Time
}

type Item struct {
	ID, Title            string
	State                State
	Version              uint32
	CreatedAt, UpdatedAt time.Time
	Credential           string
	Cipher               map[string]string
	base                 any
}

const CreateField = "create"

type Client interface {
	List(ctx context.Context) ([]Overview, error)
	Get(ctx context.Context, ids ...string) ([]Item, error)
	Create(ctx context.Context, item Item) (Item, error)
	Put(ctx context.Context, item Item) (Item, error)
	PutTags(ctx context.Context, item Item, set map[string]string, removed []string) (Item, error)
	Archive(ctx context.Context, id string) error
}

func withTags(item Item, set map[string]string, removed []string) Item {
	item.Cipher = maps.Clone(item.Cipher)
	if item.Cipher == nil {
		item.Cipher = map[string]string{}
	}
	maps.Copy(item.Cipher, set)
	for _, key := range removed {
		delete(item.Cipher, key)
	}
	return item
}

var ErrDenied = errors.New("1Password refused the call to this sign-in")

var ErrRateLimited = errors.New("1Password refused the call at its request limit")

var ErrStale = fmt.Errorf("1Password refused a write of an item that changed since it was read: %w", secretstore.ErrTagsChanged)

const (
	cipherSection     = "cipher"
	credentialField   = "credential"
	cipherFieldPrefix = "cipher-"
)

var ErrUnreadPut = errors.New("a 1Password Put writes onto the item as its client read it, and this item was not read")

func newSectionID(taken []string) string {
	id := cipherSection
	for n := 2; slices.Contains(taken, id); n++ {
		id = cipherSection + "-" + strconv.Itoa(n)
	}
	return id
}

type sectionOps[S any] struct {
	idOf      func(s S) string
	labelOf   func(s S) string
	newCipher func(id string) S
}

func cipherSections[S any](sections []S, ops sectionOps[S]) []string {
	var ids []string
	for _, s := range sections {
		if ops.labelOf(s) == cipherSection {
			ids = append(ids, ops.idOf(s))
		}
	}
	return ids
}

func writeItem[S, F any](sections []S, fields []F, item Item, so sectionOps[S], fo fieldOps[F]) ([]S, []F) {
	ids := cipherSections(sections, so)
	if len(ids) == 0 && len(item.Cipher) > 0 {
		taken := make([]string, 0, len(sections))
		for _, s := range sections {
			taken = append(taken, so.idOf(s))
		}
		id := newSectionID(taken)
		sections = append(slices.Clone(sections), so.newCipher(id))
		ids = []string{id}
	}
	section := ""
	if len(ids) > 0 {
		section = ids[0]
	}
	return sections, mergeFields(fields, ids, section, item, fo)
}

type fieldOps[F any] struct {
	isCredential  func(f F) bool
	sectionOf     func(f F) string
	labelOf       func(f F) string
	valueOf       func(f F) string
	withValue     func(f F, value string) F
	newCredential func(value string) F
	newCipher     func(section, label, value string) F
}

func readFields[F any](fields []F, cipherSections []string, ops fieldOps[F]) (credential string, cipher map[string]string) {
	credentialSeen := false
	for _, f := range fields {
		switch {
		case ops.isCredential(f) && !credentialSeen:
			credential, credentialSeen = ops.valueOf(f), true
		case slices.Contains(cipherSections, ops.sectionOf(f)):
			if cipher == nil {
				cipher = map[string]string{}
			}
			if _, held := cipher[ops.labelOf(f)]; !held {
				cipher[ops.labelOf(f)] = ops.valueOf(f)
			}
		}
	}
	return credential, cipher
}

func mergeFields[F any](fields []F, cipherSections []string, section string, item Item, ops fieldOps[F]) []F {
	merged := make([]F, 0, len(fields))
	credentialSeen, written := false, map[string]bool{}
	for _, f := range fields {
		switch {
		case ops.isCredential(f) && !credentialSeen:
			merged, credentialSeen = append(merged, ops.withValue(f, item.Credential)), true
		case slices.Contains(cipherSections, ops.sectionOf(f)):
			label := ops.labelOf(f)
			if value, ok := item.Cipher[label]; ok && !written[label] {
				merged, written[label] = append(merged, ops.withValue(f, value)), true
			}
		default:
			merged = append(merged, f)
		}
	}
	if !credentialSeen {
		merged = append(merged, ops.newCredential(item.Credential))
	}
	labels := make([]string, 0, len(item.Cipher))
	for label := range item.Cipher {
		if !written[label] {
			labels = append(labels, label)
		}
	}
	slices.Sort(labels)
	for _, label := range labels {
		merged = append(merged, ops.newCipher(section, label, item.Cipher[label]))
	}
	return merged
}
