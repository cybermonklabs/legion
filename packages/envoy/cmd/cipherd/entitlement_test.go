package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

// The membership wiring test's group, its direct member, the member of a group nested in it, and
// the caller whose entry lets it ask about the group: example names alone.
const (
	askedGroup   = "admins@example.com"
	directMember = "direct@example.com"
	nestedMember = "nested@example.com"
	askingCaller = "system:serviceaccount:model-gateway:gateway"
)

// nestedDirectory is a stand-in of the Directory's members.list for askedGroup: asked with the
// reader account's token and includeDerivedMembership=true it answers the direct member and, while
// nested holds, the nested group's member; asked without derived membership it answers the direct
// member alone, as the Directory does.
type nestedDirectory struct {
	mu     sync.Mutex
	nested bool
}

func (d *nestedDirectory) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+readerBearer || r.URL.Path != "/admin/directory/v1/groups/"+askedGroup+"/members" {
		http.Error(w, `{"error":{"code":403,"errors":[{"reason":"forbidden"}]}}`, http.StatusForbidden)
		return
	}
	members := []map[string]string{{"email": directMember, "type": "USER"}}
	d.mu.Lock()
	if d.nested && r.URL.Query().Get("includeDerivedMembership") == "true" {
		members = append(members, map[string]string{"email": nestedMember, "type": "USER"})
	}
	d.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{"members": members})
}

// TestTheMembershipReaderAnswersNestedMembersAtMostTenMinutesOld builds the membership reader as
// main does (newEntitlement), for a caller that may ask about one group, with its reads at a
// Directory stand-in: the group is read at once, nested members included, so a member through a
// nested group is listed; the reader reads every five minutes and serves no read older than ten;
// a removal shows at the next read; and a broker with no caller asking about a group builds no
// reader. With no roster group it builds no view either.
func TestTheMembershipReaderAnswersNestedMembersAtMostTenMinutesOld(t *testing.T) {
	t.Parallel()
	iam, _ := groupStands(t)
	stand := &nestedDirectory{nested: true}
	directory := httptest.NewServer(http.HandlerFunc(stand.serve))
	t.Cleanup(directory.Close)
	cfg := config.Config{DirectoryURL: directory.URL, DirectoryAccount: wiredReader,
		EntitlementCallers: map[identity.Account]api.EntitlementCaller{
			{Kind: kubernetes.Kind, Address: askingCaller}: {Name: "gateway", Groups: []string{askedGroup}},
		}}
	reader := newGroupReader(cfg, iam.URL, oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podBearer}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	parts, err := newEntitlement(ctx, cfg, nil, nil, reader, "sender")
	if err != nil {
		t.Fatal(err)
	}
	if parts.view != nil {
		t.Fatal("newEntitlement built a view for a broker that names no roster group")
	}
	membership := parts.membership
	if membership == nil || membership.Every != 5*time.Minute || membership.StaleAfter != 10*time.Minute {
		t.Fatalf("the membership reader is %+v; want one that reads every 5 minutes and serves no read older than 10", membership)
	}
	membership.WaitReads(ctx)
	for _, member := range []string{directMember, nestedMember} {
		if listed, fresh := membership.Membership(askedGroup, member); !listed || !fresh {
			t.Fatalf("Membership(%s, %s) = %v, %v; want listed and fresh, nested members included", askedGroup, member, listed, fresh)
		}
	}

	stand.mu.Lock()
	stand.nested = false
	stand.mu.Unlock()
	membership.ReadAll(ctx)
	if listed, _ := membership.Membership(askedGroup, nestedMember); listed {
		t.Fatal("the nested member is still listed after the read that followed their removal")
	}
	read := time.Now()
	membership.Now = func() time.Time { return read.Add(10*time.Minute + time.Second) }
	if _, fresh := membership.Membership(askedGroup, directMember); fresh {
		t.Fatal("a read more than ten minutes old is still fresh; want no answer from it")
	}

	none, err := newEntitlement(ctx, config.Config{}, nil, nil, reader, "sender")
	if err != nil || none.view != nil || none.membership != nil {
		t.Fatalf("newEntitlement with no setting = %+v, %v; want neither a view nor a reader", none, err)
	}
}

// TestTheChannelTokenFileHoldsOneToken: a token of the form Google takes is read trimmed; a short
// one, one with a character Google does not take and a missing file each refuse the start without
// quoting what the file holds.
func TestTheChannelTokenFileHoldsOneToken(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	good := strings.Repeat("aB3_-", 13)
	if token, err := readChannelToken(write("good", "\n "+good+" \n")); err != nil || token != good {
		t.Fatalf("readChannelToken of a good token = %q, %v; want it trimmed", token, err)
	}
	for _, c := range []struct{ name, content string }{
		{"short", "short-token"},
		{"spaced", strings.Repeat("a", 20) + " " + strings.Repeat("b", 20)},
		{"slashed", strings.Repeat("a", 40) + "/"},
	} {
		if _, err := readChannelToken(write(c.name, c.content)); err == nil || strings.Contains(err.Error(), c.content) {
			t.Errorf("readChannelToken of a %s token = %v; want a refusal that does not quote it", c.name, err)
		}
	}
	if _, err := readChannelToken(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE") {
		t.Fatalf("readChannelToken of a missing file = %v; want a refusal naming the setting", err)
	}
}

// TestTheHoldGateIsBuiltForADispatchOrAView: with neither Dispatch to ask nor a view the broker
// builds no gate, so it holds nobody, as before either existed.
func TestTheHoldGateIsBuiltForADispatchOrAView(t *testing.T) {
	t.Parallel()
	if gate := newHoldGate(hold.Config{}, nil); gate != nil {
		t.Fatalf("newHoldGate with neither = %v; want no gate", gate)
	}
}
