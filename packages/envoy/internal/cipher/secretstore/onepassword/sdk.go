//go:build darwin || linux || windows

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

const sdkSupported = true

const integrationName = "Cipher"

const maxIntegrationVersion = 20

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

type sdkClient struct {
	client *sdk.Client
	items  sdk.ItemsAPI
	vault  string
}

func NewSDKClient(ctx context.Context, token, vault string) (Client, error) {
	client, err := sdk.NewClient(ctx, sdk.WithServiceAccountToken(token), sdk.WithIntegrationInfo(integrationName, sdkIntegrationVersion(buildversion.Current())))
	if err != nil {
		return nil, fmt.Errorf("start the 1Password SDK: %w", sdkError(err))
	}
	return sdkClient{client: client, items: client.Items(), vault: vault}, nil
}

var sdkDeniedWords = []string{"forbidden", "permission", "unauthorized", "not authorized"}

const sdkNotActive = "item is not in an active state"

const sdkStale = "the submitted item is not up to date"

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

func sdkState(state sdk.ItemState) (State, error) {
	switch state {
	case sdk.ItemStateActive:
		return StateActive, nil
	case sdk.ItemStateArchived:
		return StateArchived, nil
	}
	return "", fmt.Errorf("in state %q, which this build does not know", state)
}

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

func (c sdkClient) Create(ctx context.Context, item Item) (Item, error) {
	made, err := c.items.Create(ctx, sdkCreateParams(c.vault, item))
	if err != nil {
		return Item{}, fmt.Errorf("1Password ItemsCreate: %w", sdkError(err))
	}
	return sdkItem(made), nil
}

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

func (c sdkClient) PutTags(ctx context.Context, item Item, set map[string]string, removed []string) (Item, error) {
	return c.Put(ctx, withTags(item, set, removed))
}

func (c sdkClient) Archive(ctx context.Context, id string) error {
	if err := c.items.Archive(ctx, c.vault, id); err != nil {
		return fmt.Errorf("1Password ItemsArchive: %w", sdkError(err))
	}
	return nil
}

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

func sdkSection(f sdk.ItemField) string {
	if f.SectionID == nil {
		return ""
	}
	return *f.SectionID
}

var sdkSections = sectionOps[sdk.ItemSection]{
	idOf:      func(s sdk.ItemSection) string { return s.ID },
	labelOf:   func(s sdk.ItemSection) string { return s.Title },
	newCipher: func(id string) sdk.ItemSection { return sdk.ItemSection{ID: id, Title: cipherSection} },
}

func sdkItem(item sdk.Item) Item {
	credential, cipher := readFields(item.Fields, cipherSections(item.Sections, sdkSections), sdkFields)
	return Item{
		ID: item.ID, Title: item.Title, Version: item.Version, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt,
		Credential: credential, Cipher: cipher, base: item,
	}
}

func sdkCreateParams(vault string, item Item) sdk.ItemCreateParams {
	sections, fields := writeItem(nil, nil, item, sdkSections, sdkFields)
	return sdk.ItemCreateParams{Category: sdk.ItemCategoryAPICredentials, VaultID: vault, Title: item.Title, Sections: sections, Fields: fields}
}

func sdkPutItem(item Item) (sdk.Item, error) {
	base, ok := item.base.(sdk.Item)
	if !ok {
		return sdk.Item{}, ErrUnreadPut
	}
	base.Title, base.Version = item.Title, item.Version
	base.Sections, base.Fields = writeItem(base.Sections, base.Fields, item, sdkSections, sdkFields)
	return base, nil
}

func legionPlanted701() {
	x := 701
	x = x // planted 701
	_ = x
}
