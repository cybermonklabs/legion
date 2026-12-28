//go:build darwin || linux || windows

package onepassword

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"

	sdk "github.com/1password/onepassword-sdk-go"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

const testVault = "vault0000000000000000000aa"

func served(params sdk.ItemCreateParams, at time.Time) sdk.Item {
	return sdk.Item{
		ID: "item000000000000000000000a", Title: params.Title, Category: params.Category, VaultID: params.VaultID,
		Fields: params.Fields, Sections: params.Sections, Version: 1, CreatedAt: at, UpdatedAt: at,
	}
}

// If this test fails because it is brittle, delete it.
func TestSDKItemRoundTrips(t *testing.T) {
	at := time.Date(2026, 11, 23, 9, 30, 0, 0, time.UTC)
	made := Item{
		Title:      "cipher-deel-api-key",
		Credential: "deel-value",
		Cipher:     map[string]string{"owner": "ada@example.com", "tier": "agent", "type": "github-app", CreateField: "0123456789abcdef0123456789abcdef"},
	}
	params := sdkCreateParams(testVault, made)
	if params.Category != sdk.ItemCategoryAPICredentials || params.VaultID != testVault {
		t.Fatalf("create params category %q vault %q, want %q in %q", params.Category, params.VaultID, sdk.ItemCategoryAPICredentials, testVault)
	}
	back := sdkItem(served(params, at))
	want := made
	want.ID, want.Version, want.CreatedAt, want.UpdatedAt = "item000000000000000000000a", 1, at, at
	if got := withoutBase(back); !reflect.DeepEqual(got, want) {
		t.Fatalf("an Item through ItemCreateParams and back:\n got %+v\nwant %+v", got, want)
	}

	other, cipher := "Section_m4k2p7q9", "Section_c1p2h3e4"
	read := sdk.Item{
		ID: "item000000000000000000000b", Title: "cipher-other-key", Category: sdk.ItemCategoryAPICredentials, VaultID: testVault,
		Version: 4, CreatedAt: at, UpdatedAt: at.Add(time.Hour),
		Sections: []sdk.ItemSection{{ID: other, Title: "notes"}, {ID: cipher, Title: "cipher"}},
		Fields: []sdk.ItemField{
			{ID: "username", Title: "username", FieldType: sdk.ItemFieldTypeText, Value: "deploy-bot"},
			{ID: "credential", Title: "credential", FieldType: sdk.ItemFieldTypeConcealed, Value: "old-value"},
			{ID: "type", Title: "type", FieldType: sdk.ItemFieldTypeMenu, Value: "bearer"},
			{ID: "kept", Title: "kept", SectionID: &other, FieldType: sdk.ItemFieldTypeText, Value: "a person's note"},
			{ID: "owner-field", Title: "owner", SectionID: &cipher, FieldType: sdk.ItemFieldTypeText, Value: "ada@example.com"},
			{ID: "tier-field", Title: "tier", SectionID: &cipher, FieldType: sdk.ItemFieldTypeText, Value: "agent"},
		},
	}
	item := sdkItem(read)
	if want := map[string]string{"owner": "ada@example.com", "tier": "agent"}; item.Credential != "old-value" || !reflect.DeepEqual(item.Cipher, want) {
		t.Fatalf("read credential %q cipher %v, want %q and %v", item.Credential, item.Cipher, "old-value", want)
	}
	item.Credential = "new-value"
	item.Cipher = map[string]string{"owner": "grace@example.com", "requesters": "ada@example.com"}
	put, err := sdkPutItem(item)
	if err != nil {
		t.Fatalf("sdkPutItem of an item the SDK read: %v", err)
	}
	if put.Version != 4 || put.ID != read.ID {
		t.Errorf("the Put's item is %s at version %d, want %s at the held version 4", put.ID, put.Version, read.ID)
	}
	for _, id := range []string{"username", "type", "kept"} {
		if !hasField(put, id, read) {
			t.Errorf("the Put's item lost or changed field %s, which Cipher does not own: %+v", id, put.Fields)
		}
	}
	got := withoutBase(sdkItem(put))
	want = withoutBase(item)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("a changed Item through the Put's SDK Item and back:\n got %+v\nwant %+v", got, want)
	}
}

func TestAPutOfAnItemNoClientReadIsRefused(t *testing.T) {
	unread := Item{ID: "item000000000000000000000a", Title: "cipher-deel-api-key", Version: 3, Credential: "v", Cipher: map[string]string{"owner": "ada@example.com"}}
	put := false
	if _, err := (sdkClient{items: putRecorder{put: &put}, vault: testVault}).Put(context.Background(), unread); !errors.Is(err, ErrUnreadPut) {
		t.Errorf("the SDK client's Put of an item it did not read = %v; want ErrUnreadPut", err)
	}
	if put {
		t.Error("the SDK client's Put of an item it did not read called ItemsPut; it must refuse before any call")
	}
	ran := false
	op := NewOpClient(opVault, func(*exec.Cmd) error { ran = true; return nil })
	if _, err := op.Put(context.Background(), unread); !errors.Is(err, ErrUnreadPut) {
		t.Errorf("op's Put of an item it did not read = %v; want ErrUnreadPut", err)
	}
	if ran {
		t.Error("op's Put of an item it did not read ran op; it must refuse before any call")
	}
	if !definiteRefusal(ErrUnreadPut) {
		t.Error("ErrUnreadPut is not a definite refusal, though nothing was written")
	}
	if words := failureWords(ErrUnreadPut, 0); !strings.Contains(words, "before any call") {
		t.Errorf("ErrUnreadPut is worded %q; want words saying it was refused before any call", words)
	}
}

type putRecorder struct {
	sdk.ItemsAPI
	put *bool
}

func (p putRecorder) Put(context.Context, sdk.Item) (sdk.Item, error) {
	*p.put = true
	return sdk.Item{}, nil
}

func hasField(put sdk.Item, id string, read sdk.Item) bool {
	for _, before := range read.Fields {
		if before.ID != id {
			continue
		}
		for _, after := range put.Fields {
			if reflect.DeepEqual(after, before) {
				return true
			}
		}
	}
	return false
}

type fakeItems struct {
	sdk.ItemsAPI
	items    map[string]sdk.Item
	archived map[string]bool
}

func (f fakeItems) GetAll(_ context.Context, _ string, ids []string) (sdk.ItemsGetAllResponse, error) {
	for _, id := range ids {
		if f.archived[id] {
			return sdk.ItemsGetAllResponse{}, errors.New("item is not in an active state")
		}
	}
	var answer sdk.ItemsGetAllResponse
	for _, id := range ids {
		if item, ok := f.items[id]; ok {
			answer.IndividualResponses = append(answer.IndividualResponses, sdk.Response[sdk.Item, sdk.ItemsGetAllError]{Content: &item})
			continue
		}
		answer.IndividualResponses = append(answer.IndividualResponses, sdk.Response[sdk.Item, sdk.ItemsGetAllError]{Error: &sdk.ItemsGetAllError{Type: sdk.ItemsGetAllErrorTypeVariantItemNotFound}})
	}
	return answer, nil
}

// If this test fails because it is brittle, delete it.
func TestSDKGetOfAMissingItemIsNotFound(t *testing.T) {
	held := sdk.Item{ID: "item000000000000000000000a", Title: "cipher-deel-api-key", Version: 2}
	client := sdkClient{items: fakeItems{items: map[string]sdk.Item{held.ID: held}}, vault: testVault}
	items, err := client.Get(context.Background(), held.ID)
	if err != nil || len(items) != 1 || items[0].ID != held.ID || items[0].Version != 2 {
		t.Fatalf("Get(%s) = %+v, %v; want the held item", held.ID, items, err)
	}
	missing := "item000000000000000000000z"
	_, err = client.Get(context.Background(), held.ID, missing)
	if !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("Get(%s, %s) = %v, want ErrNotFound", held.ID, missing, err)
	}
	if want := "1Password has no item " + missing + " in vault " + testVault + ": " + secretstore.ErrNotFound.Error(); err.Error() != want {
		t.Errorf("Get's error is %q, want %q", err, want)
	}
}

func TestAReadOfAnArchivedItemIsNotFound(t *testing.T) {
	held := sdk.Item{ID: "item000000000000000000000a", Title: "cipher-deel-api-key", Category: sdk.ItemCategoryAPICredentials, VaultID: testVault}
	client := sdkClient{items: fakeItems{items: map[string]sdk.Item{held.ID: held}, archived: map[string]bool{"item000000000000000000000b": true}}, vault: testVault}
	_, err := client.Get(context.Background(), held.ID, "item000000000000000000000b")
	if !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("Get of an archived item = %v; want secretstore.ErrNotFound", err)
	}
	if words := failureWords(err, 0); strings.Contains(words, "active state") {
		t.Errorf("the archived read is worded %q, which prints the SDK's text", words)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheIntegrationVersionIsOneTheSDKTakes(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	for _, row := range []struct {
		build buildversion.Build
		want  string
	}{
		{buildversion.Build{}, "devel"},
		{buildversion.Build{Revision: commit}, "devel-0123456"},
		{buildversion.Build{Revision: commit, Modified: true}, "devel-0123456-m"},
		{buildversion.Build{Commit: commit}, "devel-0123456"},
		{buildversion.Build{Tag: "legion-envoy-v1.2.3"}, "v1.2.3"},
		{buildversion.Build{Tag: "legion-envoy-v1.10.12"}, "v1.10.12"},
		{buildversion.Build{Tag: "legion-envoy-v1.2.3-rc.1+meta"}, "v1.2.3-rc.1-meta"},
		{buildversion.Build{Tag: "a release name far past the twenty characters"}, "a-release-name-far-p"},
	} {
		got := sdkIntegrationVersion(row.build)
		if got != row.want {
			t.Errorf("sdkIntegrationVersion(%+v) = %q, want %q", row.build, got, row.want)
		}
		if len(got) > maxIntegrationVersion || strings.IndexFunc(got, func(r rune) bool {
			return !(unicode.IsLetter(r) && r < unicode.MaxASCII || unicode.IsDigit(r) || strings.ContainsRune(".-_", r))
		}) >= 0 {
			t.Errorf("sdkIntegrationVersion(%+v) = %q, which the SDK refuses", row.build, got)
		}
	}
}

const sdkReadOnlyRefusal = "you do not have the right permissions to perform this action: not sufficient permissions for the item update operation"

func TestTheSDKsRefusalOfAReadOnlyWriteIsADenial(t *testing.T) {
	err := sdkError(errors.New(sdkReadOnlyRefusal))
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("sdkError(%q) = %v; want ErrDenied", sdkReadOnlyRefusal, err)
	}
	if errors.Is(err, secretstore.ErrNotFound) || errors.Is(err, ErrRateLimited) {
		t.Errorf("sdkError(%q) = %v; a denial is neither not-found nor the request limit", sdkReadOnlyRefusal, err)
	}
	if !definiteRefusal(err) {
		t.Errorf("the denial %v is not a definite refusal", err)
	}
	if words := failureWords(err, 0); !strings.Contains(words, "the vault's permissions decide") || strings.Contains(words, "sufficient permissions") {
		t.Errorf("the denial is worded %q; want the denial's words, not 1Password's", words)
	}
}

const sdkStaleRefusal = "invalid user input: encountered the following errors: The submitted item is not up to date. Refetch the item and retry the request."

func TestTheSDKsRefusalOfAStaleWriteIsTagsChanged(t *testing.T) {
	err := sdkError(errors.New(sdkStaleRefusal))
	if !errors.Is(err, ErrStale) || !errors.Is(err, secretstore.ErrTagsChanged) {
		t.Fatalf("sdkError(%q) = %v; want ErrStale, which is secretstore.ErrTagsChanged", sdkStaleRefusal, err)
	}
	if errors.Is(err, ErrDenied) || errors.Is(err, secretstore.ErrNotFound) || errors.Is(err, ErrRateLimited) {
		t.Errorf("sdkError(%q) = %v; a stale write is neither a denial, not-found nor the request limit", sdkStaleRefusal, err)
	}
	if !definiteRefusal(err) {
		t.Errorf("the stale write's refusal %v is not a definite refusal", err)
	}
	if words := failureWords(err, 0); !strings.Contains(words, "changed since it was read") || strings.Contains(words, "not up to date") {
		t.Errorf("the stale write's refusal is worded %q; want the refusal's words, not 1Password's", words)
	}
}

func legionPlanted699() {
	x := 699
	x = x // planted 699
	_ = x
}
