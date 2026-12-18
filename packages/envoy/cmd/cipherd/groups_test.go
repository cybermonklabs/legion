package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The group, its member, an outsider and the reader account of the wiring test: example names
// alone, since the repository is public. readerBearer is the reader account's token the IAM
// stand-in mints, and podBearer the pod's own credential; neither is a credential.
const (
	wiredGroup    = "approvers@example.com"
	wiredMember   = "member@example.com"
	wiredOutsider = "outsider@example.com"
	wiredReader   = "group-reader@example-project.iam.gserviceaccount.com"
	readerBearer  = "reader-" + "minted"
	podBearer     = "pod-" + "own"
)

// groupStands are stand-ins of IAM's generateAccessToken, answering the reader account's token,
// and of the Directory's members.list, answering wiredMember as the one member of wiredGroup when
// it is asked with that token, a fifth of a second after it is asked: slow enough that a boot that
// did not wait for its first reads would serve before them.
func groupStands(t *testing.T) (iam, directory *httptest.Server) {
	t.Helper()
	iam = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/projects/-/serviceAccounts/"+wiredReader+":generateAccessToken" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": readerBearer, "expireTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	t.Cleanup(iam.Close)
	directory = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+readerBearer || r.URL.Path != "/admin/directory/v1/groups/"+wiredGroup+"/members" {
			http.Error(w, `{"error":{"code":403,"errors":[{"reason":"forbidden"}]}}`, http.StatusForbidden)
			return
		}
		time.Sleep(200 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]string{{"email": wiredMember, "type": "USER", "role": "MEMBER"}}})
	}))
	t.Cleanup(directory.Close)
	return iam, directory
}

// TestEveryDecisionSiteAdmitsAMember boots the broker's decision sites as main wires them — the
// group reader (newGroupReader), the policy's loader (policyLoader), the first load
// (loadFirstPolicy) and the request machine with its chain check (newRequestMachine), which the
// approval page reads its group reader from — with the reader at stand-ins that list one member,
// and asks each site about that member and an outsider: the group is read when the first load
// returns, since the boot waits for its first reads; the policy gives the member the group's
// agent-tier secret at once and asks the group for the outsider's; record.MayDecide on the
// policy's groups admits the member alone; the machine lists the group for the member alone; its
// chain check admits the member alone.
func TestEveryDecisionSiteAdmitsAMember(t *testing.T) {
	t.Parallel()
	iam, directory := groupStands(t)
	cfg := config.Config{Secrets: awsSecretsConfig(t, policytest.Prefix), DirectoryURL: directory.URL, DirectoryAccount: wiredReader}
	reader := newGroupReader(cfg, iam.URL, oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podBearer}))

	local := memory.New(policytest.Secret("TEAM_TOKEN", record.GroupPrefix+wiredGroup, policy.TierAgent, "team-v1"))
	current, err := loadFirstPolicy(t.Context(), policyLoader(cfg, local, policy.Profiles{}, metrics.New(), reader), reader, metrics.New(), firstGroupReadsWait)
	if err != nil {
		t.Fatalf("loadFirstPolicy: %v", err)
	}
	if _, fresh := reader.Membership(wiredGroup, ""); !fresh {
		t.Fatal("the first load returned before the group read it started had ended")
	}

	set := current.Get()
	for _, c := range []struct {
		login string
		want  string
	}{{wiredMember, policy.Automatic}, {wiredOutsider, policy.Approval}} {
		if d, err := set.Evaluate("TEAM_TOKEN", policy.Requester{Operator: c.login}); err != nil || d.Outcome != c.want {
			t.Errorf("the policy's Evaluate(TEAM_TOKEN, %s) = %+v, %v; want %s", c.login, d, err, c.want)
		}
	}
	approver := record.GroupPrefix + wiredGroup
	machine := newRequestMachine(cfg, nil, current, nil, nil, nil, nil, nil, reader)
	for _, c := range []struct {
		login string
		want  bool
	}{{wiredMember, true}, {strings.ToUpper(wiredMember), true}, {wiredOutsider, false}} {
		sites := map[string]bool{
			"the policy's groups (record.MayDecide)": record.MayDecide(record.KindAgentSecret, approver, "", c.login, set.Groups()),
			"the request machine (GroupsOf)":         machine.Groups != nil && slices.Equal(machine.Groups.GroupsOf(c.login), []string{wiredGroup}),
			"the machine's chain check":              record.MayDecide(record.KindAgentSecret, approver, "", c.login, machine.Chain.Groups),
		}
		for site, got := range sites {
			if got != c.want {
				t.Errorf("%s admits %s: %v, want %v", site, c.login, got, c.want)
			}
		}
	}
}

type heldStartupGroups struct {
	*groups.Reader
	entered, release chan struct{}
}

func (g *heldStartupGroups) Want(names []string) {
	close(g.entered)
	<-g.release
	g.Reader.Want(names)
}

func TestTheFirstGroupReadBudgetIncludesPublicationEffects(t *testing.T) {
	t.Parallel()
	for _, expires := range []bool{false, true} {
		t.Run(fmt.Sprint(expires), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader := newGroupReader(config.Config{}, "", oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podBearer}))
				g := &heldStartupGroups{Reader: reader, entered: make(chan struct{}), release: make(chan struct{})}
				loader := policytest.Loader(memory.New())
				loader.Groups = g
				type result struct {
					current *policy.Current
					err     error
				}
				done := make(chan result, 1)
				go func() {
					current, err := loadFirstPolicy(t.Context(), loader, reader, metrics.New(), time.Second)
					done <- result{current, err}
				}()
				<-g.entered
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("initial group wait returned before Want registered the groups")
				default:
				}
				if expires {
					time.Sleep(time.Second)
				} else {
					close(g.release)
				}
				got := <-done
				if got.err != nil || got.current == nil {
					t.Fatalf("initial load = %+v", got)
				}
				if expires {
					close(g.release)
				}
				policytest.WaitEffects(t, got.current)
			})
		})
	}
}
