//go:build darwin || linux || windows

// The 1Password Go SDK's client: built for darwin, linux and windows alone, since with
// CGO_ENABLED=0 the SDK compiles for those three only (at v0.4.1 its client_builder.go calls
// internal.GetSharedLibCore, which internal/shared_lib_core.go defines under cgo || windows and
// internal/shared_lib_core_no_cgo.go under !cgo && (darwin || linux)). sdk_other.go stands in for
// it everywhere else, where agent-secrets runs op.

package onepassword

import (
	"context"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/1password/onepassword-sdk-go"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// sdkSupported is whether NewSDKClient can start the SDK in this build.
const sdkSupported = true

// integrationName is the name the SDK client gives 1Password for its calls, beside the build's
// version (sdkIntegrationVersion).
const integrationName = "Cipher"

// maxIntegrationVersion is the longest integration version the SDK takes.
const maxIntegrationVersion = 20

// sdkIntegrationVersion is the integration version the SDK client gives 1Password for build b: a
// release tag without its "legion-envoy-" prefix, or "devel" with the first seven characters of
// the commit Go recorded and "-m" for a changed checkout, or, where it recorded none, of the commit
// an image build stamped, so 1Password's records tell broker builds apart; in the form the SDK
// takes (sdkVersionForm).
func sdkIntegrationVersion(b buildversion.Build) string {
	v := "devel"
	switch {
	case b.Tag != "":
		v = strings.TrimPrefix(b.Tag, "legion-envoy-")
	case b.Revision != "":
		v += "-" + b.Revision[:min(7, len(b.Revision))]
		if b.Modified {
			v += "-m"
		}
	case b.Commit != "":
		v += "-" + b.Commit[:min(7, len(b.Commit))]
	}
	return sdkVersionForm(v)
}

// sdkVersionForm is v in the form the SDK takes as an integration version, whose refusal stops the
// store starting: at most 20 characters of letters, digits, '.', '-' and '_' (measured against the
// SDK: it refused "devel (<commit>)" for its length, its '(' and its space, "legion-envoy-v1.10.12"
// for its 21 characters, and a '+'). Any other character becomes '-', the whole is cut to 20, and
// nothing left is "devel".
func sdkVersionForm(v string) string {
	b := []byte(v)
	for i, c := range b {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '.' || c == '-' || c == '_') {
			b[i] = '-'
		}
	}
	if len(b) > maxIntegrationVersion {
		b = b[:maxIntegrationVersion]
	}
	if len(b) == 0 {
		return "devel"
	}
	return string(b)
}

// sdkClient is Client over the 1Password SDK, on one vault. client holds the SDK's Client itself,
// not only its Items: the SDK releases its core's client when that value is collected.
type sdkClient struct {
	client *sdk.Client
	items  sdk.ItemsAPI
	vault  string
}

// NewSDKClient starts the 1Password SDK signed in with the service account token, on vault.
// The SDK runs its core as WebAssembly in this process (extism on wazero). With SDK v0.4.1,
// two starts in fresh processes each spent zero account requests, measured by op 2.41.1
// service-account ratelimit before and after each start, with no vault or item call.
func NewSDKClient(ctx context.Context, token, vault string) (Client, error) {
	client, err := sdk.NewClient(ctx, sdk.WithServiceAccountToken(token), sdk.WithIntegrationInfo(integrationName, sdkIntegrationVersion(buildversion.Current())))
	if err != nil {
		return nil, fmt.Errorf("start the 1Password SDK: %w", sdkError(err))
	}
	return sdkClient{client: client, items: client.Items(), vault: vault}, nil
}

// sdkDeniedWords are the words of the SDK's message, which its errors carry as plain text (its
// errors.go names only DesktopSessionExpired and RateLimitExceeded), that mark a refusal of the
// sign-in, matched case-insensitively. A read-only token's create in the test vault answered "you
// do not have the right permissions to perform this action: not sufficient permissions for the
// item update operation" (sdkReadOnlyRefusal in client_test.go).
var sdkDeniedWords = []string{"forbidden", "permission", "unauthorized", "not authorized"}

// sdkNotActive is the SDK's refusal of a read of an archived item (Client.Get).
const sdkNotActive = "item is not in an active state"

// sdkStale is the words of the SDK's refusal of a Put naming an older Version than the item's
// (ErrStale), which ItemsPut answered in full against the test vault, at SDK v0.4.1: "invalid user
// input: encountered the following errors: The submitted item is not up to date. Refetch the item
// and retry the request."
const sdkStale = "the submitted item is not up to date"

// sdkError marks err, an SDK call's error, with the class this package reads (failure.go):
// ErrRateLimited for the SDK's RateLimitExceededError, secretstore.ErrNotFound for its refusal of
// an archived item (sdkNotActive), which holds no active item of that id, ErrStale for its refusal
// of a Put naming an older Version (sdkStale), and ErrDenied for a message that holds one of
// sdkDeniedWords. Its text stays the SDK's, which failure never prints.
func sdkError(err error) error {
	var limited *sdk.RateLimitExceededError
	if errors.As(err, &limited) {
		return fmt.Errorf("%w: %w", ErrRateLimited, err)
	}
	if strings.Contains(strings.ToLower(err.Error()), sdkNotActive) {
		return fmt.Errorf("%w: %w", secretstore.ErrNotFound, err)
	}
	if strings.Contains(strings.ToLower(err.Error()), sdkStale) {
		return fmt.Errorf("%w: %w", ErrStale, err)
	}
	if containsAny(strings.ToLower(err.Error()), sdkDeniedWords) {
		return fmt.Errorf("%w: %w", ErrDenied, err)
	}
	return err
}

// List lists the vault's active and archived items.
func (c sdkClient) List(ctx context.Context) ([]Overview, error) {
	listed, err := c.items.List(ctx, c.vault, sdk.NewItemListFilterTypeVariantByState(&sdk.ItemListFilterByStateInner{Active: true, Archived: true}))
	if err != nil {
		return nil, fmt.Errorf("1Password ItemsList: %w", sdkError(err))
	}
	overviews := make([]Overview, 0, len(listed))
	for _, o := range listed {
		state, err := sdkState(o.State)
		if err != nil {
			return nil, fmt.Errorf("1Password ItemsList answered item %s %w", o.ID, err)
		}
		overviews = append(overviews, Overview{ID: o.ID, Title: o.Title, State: state, UpdatedAt: o.UpdatedAt})
	}
	return overviews, nil
}

// sdkState is the State of an SDK ItemState, and an error for one this package does not know.
func sdkState(state sdk.ItemState) (State, error) {
	switch state {
	case sdk.ItemStateActive:
		return StateActive, nil
	case sdk.ItemStateArchived:
		return StateArchived, nil
	}
	return "", fmt.Errorf("in state %q, which this build does not know", state)
}

// Get reads the items with one GetAll, whatever their number: GetAll answers each item that is
// missing with an itemNotFound of its own, which the SDK's Get answers only as a message.
func (c sdkClient) Get(ctx context.Context, ids ...string) ([]Item, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	answer, err := c.items.GetAll(ctx, c.vault, ids)
	if err != nil {
		return nil, fmt.Errorf("1Password ItemsGetAll: %w", sdkError(err))
	}
	if len(answer.IndividualResponses) != len(ids) {
		return nil, fmt.Errorf("1Password ItemsGetAll answered %d items for %d ids", len(answer.IndividualResponses), len(ids))
	}
	items := make([]Item, 0, len(ids))
	for i, r := range answer.IndividualResponses {
		switch {
		case r.Error != nil && r.Error.Type == sdk.ItemsGetAllErrorTypeVariantItemNotFound:
			return nil, fmt.Errorf("1Password has no item %s in vault %s: %w", ids[i], c.vault, secretstore.ErrNotFound)
		case r.Error != nil:
			return nil, fmt.Errorf("1Password ItemsGetAll failed for item %s: %s", ids[i], r.Error.Type)
		case r.Content == nil:
			return nil, fmt.Errorf("1Password ItemsGetAll answered nothing for item %s", ids[i])
		}
		items = append(items, sdkItem(*r.Content))
	}
	return items, nil
}

// Create makes item as an API Credential item of the vault.
func (c sdkClient) Create(ctx context.Context, item Item) (Item, error) {
	made, err := c.items.Create(ctx, sdkCreateParams(c.vault, item))
	if err != nil {
		return Item{}, fmt.Errorf("1Password ItemsCreate: %w", sdkError(err))
	}
	return sdkItem(made), nil
}

// Put writes item onto the SDK item it was read as (sdkPutItem). An item the SDK did not read is
// ErrUnreadPut, and calls nothing.
func (c sdkClient) Put(ctx context.Context, item Item) (Item, error) {
	sent, err := sdkPutItem(item)
	if err != nil {
		return Item{}, err
	}
	put, err := c.items.Put(ctx, sent)
	if err != nil {
		return Item{}, fmt.Errorf("1Password ItemsPut: %w", sdkError(err))
	}
	return sdkItem(put), nil
}

// PutTags writes item with set written and removed removed among its cipher fields (Put), which
// 1Password refuses where the item changed since it was read (ErrStale).
func (c sdkClient) PutTags(ctx context.Context, item Item, set map[string]string, removed []string) (Item, error) {
	return c.Put(ctx, withTags(item, set, removed))
}

// Archive moves the item to the vault's Archive.
func (c sdkClient) Archive(ctx context.Context, id string) error {
	if err := c.items.Archive(ctx, c.vault, id); err != nil {
		return fmt.Errorf("1Password ItemsArchive: %w", sdkError(err))
	}
	return nil
}

// sdkFields reads and makes the SDK's fields.
var sdkFields = fieldOps[sdk.ItemField]{
	isCredential: func(f sdk.ItemField) bool { return f.ID == credentialField && sdkSection(f) == "" },
	sectionOf:    sdkSection,
	labelOf:      func(f sdk.ItemField) string { return f.Title },
	valueOf:      func(f sdk.ItemField) string { return f.Value },
	withValue: func(f sdk.ItemField, value string) sdk.ItemField {
		f.Value = value
		return f
	},
	newCredential: func(value string) sdk.ItemField {
		return sdk.ItemField{ID: credentialField, Title: credentialField, FieldType: sdk.ItemFieldTypeConcealed, Value: value}
	},
	newCipher: func(section, label, value string) sdk.ItemField {
		return sdk.ItemField{ID: cipherFieldPrefix + label, Title: label, SectionID: &section, FieldType: sdk.ItemFieldTypeText, Value: value}
	},
}

// sdkSection is the id of the section f is in, "" for none.
func sdkSection(f sdk.ItemField) string {
	if f.SectionID == nil {
		return ""
	}
	return *f.SectionID
}

// sdkSections reads and makes the SDK's sections.
var sdkSections = sectionOps[sdk.ItemSection]{
	idOf:      func(s sdk.ItemSection) string { return s.ID },
	labelOf:   func(s sdk.ItemSection) string { return s.Title },
	newCipher: func(id string) sdk.ItemSection { return sdk.ItemSection{ID: id, Title: cipherSection} },
}

// sdkItem is the Item an SDK item is, with the SDK item as its base. Its State is "": the SDK's
// Item carries none.
func sdkItem(item sdk.Item) Item {
	credential, cipher := readFields(item.Fields, cipherSections(item.Sections, sdkSections), sdkFields)
	return Item{
		ID: item.ID, Title: item.Title, Version: item.Version, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt,
		Credential: credential, Cipher: cipher, base: item,
	}
}

// sdkCreateParams is the create of item as an API Credential item of vault: its credential, and
// a section titled cipher holding its cipher fields.
func sdkCreateParams(vault string, item Item) sdk.ItemCreateParams {
	sections, fields := writeItem(nil, nil, item, sdkSections, sdkFields)
	return sdk.ItemCreateParams{Category: sdk.ItemCategoryAPICredentials, VaultID: vault, Title: item.Title, Sections: sections, Fields: fields}
}

// sdkPutItem is the SDK item a Put of item sends: the SDK item item was read as, with item's title
// and Version, and its sections and fields as writeItem writes item over them, or ErrUnreadPut.
func sdkPutItem(item Item) (sdk.Item, error) {
	base, ok := item.base.(sdk.Item)
	if !ok {
		return sdk.Item{}, ErrUnreadPut
	}
	base.Title, base.Version = item.Title, item.Version
	base.Sections, base.Fields = writeItem(base.Sections, base.Fields, item, sdkSections, sdkFields)
	return base, nil
}
