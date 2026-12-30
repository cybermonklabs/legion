package requests

import (
	"crypto/ecdsa"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	placementReader  = "TEAM_READER"
	placementIssuer  = "https://cluster.example.com"
	placementSubject = "system:serviceaccount:role-space:agent-session"
	placementRoster  = "roster@example.com"
	placementBox     = "reader-box@sample-project.iam.gserviceaccount.com"
)

func placementFixture(t *testing.T) *groupFixture {
	t.Helper()
	st := storetest.Open(t)
	directory := groupstest.New()
	directory.Set(approversGroup, groupMember, secondMember)
	directory.Set(placementRoster, groupMember)
	reader := policytest.TypeSecret(placementReader, approversForm, policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	reader.Tags["requester-role"] = "engineering"
	local := memory.New(append(groupSecrets(), policytest.Proxied(reader, "gcp"))...)
	loader := policytest.Loader(local)
	loader.Groups = directory
	loader.Profiles = policytest.Profiles(t, policytest.KindsFile())
	m := &Machine{
		Store: st, Policy: policytest.Bound(t, loader, st, nil), Secrets: local,
		PendingTTL: 12 * time.Hour, Audience: testAudience, Skew: time.Minute,
		Replay: replayer(st), Groups: directory, Subjects: identities(t),
		Issuers:           []oidc.NamedIssuer{{Name: "other", URL: "https://other.example.com"}, {Name: "role-cluster", URL: placementIssuer}},
		BoxRequesterRoles: map[identity.Account]string{{Kind: google.Kind, Address: placementBox}: "engineering"},
		PodRequesterRoles: map[[2]string]string{{placementIssuer, placementSubject}: "engineering"},
		Minters:           fixtureMinters(),
		AirlockProxyURL:   "http://proxy.example.com",
		Persons: &enroll.Service{Persons: &podperson.Persons{
			Issuer: "role-cluster", Rosters: map[string]string{"role-space": placementRoster}, Domain: "example.com", Groups: directory,
		}},
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, m.Policy)
	m.Chain.Groups = directory
	member, key := newEnrollment(t, st, "session", "fixture-box", new(groupMember), nil)
	return &groupFixture{m: m, directory: directory, member: member, memberKey: key}
}

func askPlacementReader(t *testing.T, m *Machine, enrollment string, key *ecdsa.PrivateKey) Request {
	t.Helper()
	details := []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: placementReader, Actions: []string{"inject"}}}
	compact, err := record.Sign(key, m.Audience, details, "read inventory", "", new(600), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	request, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), compact, "")
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func checkPlacementRequest(t *testing.T, request Request, granted bool) {
	t.Helper()
	if granted {
		if request.State != "granted" || request.GrantID == nil {
			t.Fatalf("Create = %+v; want an automatic grant", request)
		}
	} else if request.State != "denied" || request.GrantID != nil || request.Detail == nil || !strings.Contains(*request.Detail, policy.ReasonRequesterNotListed) {
		t.Fatalf("Create = %+v; want a requester-not-listed denial", request)
	}
}

func TestRoleReaderRequestUsesTheVerifiedPodPair(t *testing.T) {
	t.Parallel()
	f := placementFixture(t)
	pod := personPod{person: groupMember, service: podperson.LoginService, account: placementSubject}
	enrollment, key := pod.enrollAs(t, f.m.Store, "fixture-pod", placementIssuer)
	checkPlacementRequest(t, askPlacementReader(t, f.m, enrollment, key), true)
	if _, err := f.m.Store.Pool.Exec(t.Context(), `update launcher_credentials set expires_at=now()
		where id=(select launcher_credential_id from enrollments where id=$1)`, enrollment); err != nil {
		t.Fatal(err)
	}
	request := askPlacementReader(t, f.m, enrollment, key)
	checkPlacementRequest(t, request, true)
	decision, _, _, err := f.m.JudgePolicy(t.Context(), enrollment, placementReader)
	if err != nil || decision.Outcome != policy.Automatic {
		t.Fatalf("JudgePolicy with a live Pod enrollment after launcher expiry = %+v, %v; want automatic", decision, err)
	}
	f.m.PodRequesterRoles = map[[2]string]string{{"https://other.example.com", placementSubject}: "engineering", {placementIssuer, placementSubject + "-other"}: "engineering"}
	checkPlacementRequest(t, askPlacementReader(t, f.m, enrollment, key), false)
	ordinary := f.ask(t, enrollment, key, "TEAM_TOKEN")
	if ordinary.State != "granted" || ordinary.GrantID == nil {
		t.Fatalf("ordinary group request = %+v; want an automatic grant", ordinary)
	}
	f.m.PodRequesterRoles = map[[2]string]string{{placementIssuer, placementSubject}: "engineering"}
	if _, err := f.m.Store.Pool.Exec(t.Context(), `update launcher_credentials set pod_uid='different-pod'
		where id=(select launcher_credential_id from enrollments where id=$1)`, enrollment); err != nil {
		t.Fatal(err)
	}
	checkPlacementRequest(t, askPlacementReader(t, f.m, enrollment, key), false)

	f.m.Issuers = f.m.Issuers[1:]
	legacy, legacyKey := insertEnrollment(t, f.m.Store, "pod", "legacy-pod", new(groupMember), new(podperson.LoginService), new(placementSubject))
	if ordinary := f.ask(t, legacy, legacyKey, "TEAM_TOKEN"); ordinary.State != "granted" {
		t.Fatalf("ordinary legacy Pod request = %+v; want an automatic grant", ordinary)
	}
	checkPlacementRequest(t, askPlacementReader(t, f.m, legacy, legacyKey), false)
}

func TestRoleReaderBoxRequestUsesItsLinkedSignIn(t *testing.T) {
	t.Parallel()
	f := placementFixture(t)
	checkPlacementRequest(t, askPlacementReader(t, f.m, f.member, f.memberKey), false)
	const thumbprint = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	ctx := t.Context()
	credential := google.PersonSubject(groupMember, placementBox, thumbprint)
	if _, err := f.m.Store.Pool.Exec(ctx, `update launcher_credentials set subject=$2, key_thumbprint=$3, service=$4
		where id=(select launcher_credential_id from enrollments where id=$1)`, f.member, credential, thumbprint, "devbox"); err != nil {
		t.Fatal(err)
	}
	checkPlacementRequest(t, askPlacementReader(t, f.m, f.member, f.memberKey), false)
	if _, err := f.m.Store.Pool.Exec(ctx, `insert into person_signins (person, thumbprint, machine_account, issuer, subject)
		values ($1,$2,$3,'https://accounts.example.com','test-account-id')`, groupMember, thumbprint, placementBox); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{
		google.PersonSubject(groupMember, "other-box@sample-project.iam.gserviceaccount.com", thumbprint),
		google.PersonSubject(secondMember, placementBox, thumbprint),
		google.PersonSubject(groupMember, placementBox, "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"),
	} {
		if _, err := f.m.Store.Pool.Exec(ctx, `update launcher_credentials set subject=$2
			where id=(select launcher_credential_id from enrollments where id=$1)`, f.member, subject); err != nil {
			t.Fatal(err)
		}
		checkPlacementRequest(t, askPlacementReader(t, f.m, f.member, f.memberKey), false)
	}
	if _, err := f.m.Store.Pool.Exec(ctx, `update launcher_credentials set subject=$2
		where id=(select launcher_credential_id from enrollments where id=$1)`, f.member, credential); err != nil {
		t.Fatal(err)
	}
	checkPlacementRequest(t, askPlacementReader(t, f.m, f.member, f.memberKey), true)
	if _, err := f.m.Store.Pool.Exec(ctx, `update person_signins set revoked_at=clock_timestamp() where person=$1 and thumbprint=$2`, groupMember, thumbprint); err != nil {
		t.Fatal(err)
	}
	checkPlacementRequest(t, askPlacementReader(t, f.m, f.member, f.memberKey), false)
}

func TestRoleReaderGrantChecksCurrentPlacementAndGroup(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"placement", "group"} {
		for _, use := range []string{"release", "reuse", "connection", "sibling"} {
			t.Run(change+"/"+use, func(t *testing.T) {
				f := placementFixture(t)
				m, ctx := f.m, t.Context()
				pod := personPod{person: groupMember, service: podperson.LoginService, account: placementSubject}
				enrollment, key := pod.enrollAs(t, m.Store, "fixture-pod", placementIssuer)
				request := askPlacementReader(t, m, enrollment, key)
				checkPlacementRequest(t, request, true)
				grant := *request.GrantID
				release, err := m.Values(ctx, grant, enrollment, ReleaseCall{})
				if err != nil || release.Airlock == nil || release.Airlock.ProxyPassword == "" {
					t.Fatalf("Values = %+v, %v; want a proxy placeholder", release, err)
				}
				password := release.Airlock.ProxyPassword
				if conn, err := m.AirlockConnection(ctx, password); err != nil || conn.GrantID != grant || len(conn.Names[placementReader].Slots) == 0 {
					t.Fatalf("AirlockConnection before the change = %+v, %v; want the reader", conn, err)
				}
				if change == "group" && use == "connection" {
					// An unread requesters group pauses the grant. The refusal is
					// podperson.ErrRosterUnavailable, which the proxy answers 503 ROSTER_UNAVAILABLE and the
					// command makes again; never ErrGrantNotLive, whose 407 ends the calls the proxy carries
					// for the grant.
					f.directory.MarkStale(approversGroup)
					_, err := m.AirlockConnection(ctx, password)
					var ended *EndedGrantError
					if !errors.Is(err, podperson.ErrRosterUnavailable) || errors.Is(err, ErrGrantNotLive) || errors.As(err, &ended) ||
						!strings.Contains(fmt.Sprint(err), placementReader) || !strings.Contains(fmt.Sprint(err), approversGroup) || f.grantRevoked(t, grant) {
						t.Fatalf("AirlockConnection with an unread group = %v; want podperson.ErrRosterUnavailable naming %s and its group %s, with the grant still live", err, placementReader, approversGroup)
					}
					// The release and the proxy's read of the values (stillAllowed) pause the same way.
					if _, err := m.Values(ctx, grant, enrollment, ReleaseCall{}); !errors.Is(err, podperson.ErrRosterUnavailable) || errors.Is(err, ErrGrantNotLive) || f.grantRevoked(t, grant) {
						t.Fatalf("Values with an unread group = %v; want podperson.ErrRosterUnavailable, never ErrGrantNotLive, with the grant still live", err)
					}
					if _, _, err := m.AirlockValues(ctx, grant); !errors.Is(err, podperson.ErrRosterUnavailable) || errors.Is(err, ErrGrantNotLive) || f.grantRevoked(t, grant) {
						t.Fatalf("AirlockValues with an unread group = %v; want podperson.ErrRosterUnavailable, never ErrGrantNotLive, with the grant still live", err)
					}
					f.directory.Set(approversGroup, groupMember)
					if conn, err := m.AirlockConnection(ctx, password); err != nil || conn.GrantID != grant {
						t.Fatalf("AirlockConnection after a fresh group read = %+v, %v; want the original grant", conn, err)
					}
				}
				if change == "group" && use == "sibling" {
					// A read of the enrollment's other grants keeps the paused grant, with its names and
					// marked Paused naming the group, ends nothing, and refuses nothing else of the
					// enrollment.
					f.directory.MarkStale(approversGroup)
					grants, err := m.ProxyGrantsOfEnrollment(ctx, enrollment, "", []string{placementReader})
					want := RequesterGroupUnread{Name: placementReader, Groups: approversGroup}
					if err != nil || len(grants) != 1 || grants[0].GrantID != grant || grants[0].Paused == nil || *grants[0].Paused != want ||
						len(grants[0].Names[placementReader].Slots) == 0 || f.grantRevoked(t, grant) {
						t.Fatalf("ProxyGrantsOfEnrollment with an unread group = %+v, %v; want the grant marked Paused %+v, with its names, no error, and the grant still live", grants, err, want)
					}
					f.directory.Set(approversGroup, groupMember)
					if grants, err := m.ProxyGrantsOfEnrollment(ctx, enrollment, "", []string{placementReader}); err != nil || len(grants) != 1 || grants[0].GrantID != grant || grants[0].Paused != nil {
						t.Fatalf("ProxyGrantsOfEnrollment after a fresh group read = %+v, %v; want the original grant, not paused", grants, err)
					}
				}
				if change == "placement" {
					m.PodRequesterRoles = nil
				} else {
					f.directory.Set(approversGroup, secondMember)
				}
				switch use {
				case "release":
					if release, err := m.Values(ctx, grant, enrollment, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Airlock != nil {
						t.Fatalf("Values after the change = %+v, %v; want ErrGrantNotLive", release, err)
					}
				case "reuse":
					checkPlacementRequest(t, askPlacementReader(t, m, enrollment, key), false)
				case "connection":
					// A real end is an EndedGrantError naming the grant, which the proxy answers 407 and
					// which makes the pod drop the grant's values.
					conn, err := m.AirlockConnection(ctx, password)
					var ended *EndedGrantError
					if !errors.Is(err, ErrGrantNotLive) || !errors.As(err, &ended) || ended.GrantID != grant ||
						errors.Is(err, podperson.ErrRosterUnavailable) || len(conn.Names) != 0 {
						t.Fatalf("AirlockConnection after the change = %+v, %v; want an EndedGrantError of grant %s", conn, err, grant)
					}
				case "sibling":
					if grants, err := m.ProxyGrantsOfEnrollment(ctx, enrollment, "", []string{placementReader}); err != nil || len(grants) != 0 {
						t.Fatalf("ProxyGrantsOfEnrollment after the change = %+v, %v; want no grant", grants, err)
					}
				}
				if !f.grantRevoked(t, grant) {
					t.Fatal("the old grant still lives")
				}
			})
		}
	}
}

// TestAPauseOfOneNameNeverHidesAnEndOfAnother: one grant of two names behind a requester role.
// A_READER's requesters group has no read in the last two hours, which alone pauses the grant
// (the control). Then TEAM_READER's group is read afresh without the person, which is a real end.
// The release, the proxy's read of the values, the connection read and a reuse each end the grant
// for good, and none of them answers the pause. A_READER sorts first, so each check meets the
// pause before the end. The named revert: each of those checks answering the pause at once, before
// it checks the next name, which leaves the grant live.
// If this test fails because it is brittle, delete it.
func TestAPauseOfOneNameNeverHidesAnEndOfAnother(t *testing.T) {
	t.Parallel()
	const (
		pausedReader = "A_READER"
		pausedGroup  = "readers@example.com"
	)
	ask := func(t *testing.T, m *Machine, enrollment string, key *ecdsa.PrivateKey) (Request, error) {
		t.Helper()
		details := []record.AuthorizationDetail{
			{Type: record.KindAgentSecret, Identifier: pausedReader, Actions: []string{"inject"}},
			{Type: record.KindAgentSecret, Identifier: placementReader, Actions: []string{"inject"}},
		}
		compact, err := record.Sign(key, m.Audience, details, "read inventory", "", new(600), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return m.Create(t.Context(), fixturePrincipal(t, m, enrollment), compact, "")
	}
	for _, use := range []string{"values", "proxy-values", "connection", "reuse"} {
		t.Run(use, func(t *testing.T) {
			t.Parallel()
			f := placementFixture(t)
			m, ctx := f.m, t.Context()
			// TEAM_READER again, owned by a group of its own and holding another account, so the two
			// names are no bundle of one Google account (checkGoogleAccountBundle).
			f.directory.Set(pausedGroup, groupMember)
			value := strings.Replace(policytest.TypeValue(policy.TypeGoogleServiceAccount), "robot-1@", "robot-2@", 1)
			paused := policytest.TypeSecret(pausedReader, record.GroupPrefix+pausedGroup, policy.TierAgent, policy.TypeGoogleServiceAccount, value)
			paused.Tags["requester-role"] = "engineering"
			retag(t, m, policytest.Proxied(paused, "gcp"))
			pod := personPod{person: groupMember, service: podperson.LoginService, account: placementSubject}
			enrollment, key := pod.enrollAs(t, m.Store, "fixture-pod", placementIssuer)
			request, err := ask(t, m, enrollment, key)
			if err != nil || request.State != "granted" || request.GrantID == nil {
				t.Fatalf("Create(%s, %s) = %+v, %v; want an automatic grant", pausedReader, placementReader, request, err)
			}
			grant := *request.GrantID
			release, err := m.Values(ctx, grant, enrollment, ReleaseCall{})
			if err != nil || release.Airlock == nil || release.Airlock.ProxyPassword == "" {
				t.Fatalf("Values = %+v, %v; want a proxy placeholder", release, err)
			}
			password := release.Airlock.ProxyPassword
			if conn, err := m.AirlockConnection(ctx, password); err != nil || len(conn.Names[pausedReader].Slots) == 0 || len(conn.Names[placementReader].Slots) == 0 {
				t.Fatalf("AirlockConnection before the change = %+v, %v; want both names", conn, err)
			}
			f.directory.MarkStale(pausedGroup)
			if _, err := m.AirlockConnection(ctx, password); !errors.Is(err, podperson.ErrRosterUnavailable) || errors.Is(err, ErrGrantNotLive) ||
				!strings.Contains(fmt.Sprint(err), pausedGroup) || f.grantRevoked(t, grant) {
				t.Fatalf("AirlockConnection with %s's group unread = %v; want podperson.ErrRosterUnavailable naming %s, with the grant still live", pausedReader, err, pausedGroup)
			}
			f.directory.Set(approversGroup, secondMember)
			switch use {
			case "values":
				_, err = m.Values(ctx, grant, enrollment, ReleaseCall{})
			case "proxy-values":
				_, _, err = m.AirlockValues(ctx, grant)
			case "connection":
				_, err = m.AirlockConnection(ctx, password)
				var ended *EndedGrantError
				if !errors.As(err, &ended) || ended.GrantID != grant {
					t.Fatalf("AirlockConnection after the end = %v; want an EndedGrantError of grant %s", err, grant)
				}
			case "reuse":
				// The reuse ends the grant and answers no reusable grant, so Create asks afresh,
				// which may answer anything but the old grant.
				again, askErr := ask(t, m, enrollment, key)
				if askErr == nil && again.GrantID != nil && *again.GrantID == grant {
					t.Fatalf("Create after the end = %+v; want grant %s ended, not reused", again, grant)
				}
			}
			if use != "reuse" && (!errors.Is(err, ErrGrantNotLive) || errors.Is(err, podperson.ErrRosterUnavailable)) {
				t.Fatalf("%s after the end = %v; want ErrGrantNotLive, never the pause", use, err)
			}
			if !f.grantRevoked(t, grant) {
				t.Fatalf("%s after the end left grant %s live; want it ended for good", use, grant)
			}
		})
	}
}

// TestARolelessRequestersGroupIsCheckedAtTheValuesRead: a secret whose requesters name a group,
// with no requester role, is not checked at the connection read: proxyNamesOf reads the requesters
// of a name with a requester role alone. While the group has no read in the last two hours, the
// connection read of its grant still answers the grant and the name, and the values read
// (AirlockValues, through stillAllowed) pauses it: podperson.ErrRosterUnavailable naming the
// name, never ErrGrantNotLive, with the grant still live. The proxy holds a stored value for ten
// minutes from its read (proxy's TestAStoredValueIsReadAgainWithinTenMinutes), so the pause
// reaches the proxy's calls at its next values read. A check of such a name at the connection read
// would change when a grant is paused or ended, and fails this test.
// If this test fails because it is brittle, delete it.
func TestARolelessRequestersGroupIsCheckedAtTheValuesRead(t *testing.T) {
	t.Parallel()
	const listedReader = "LISTED_READER"
	f := placementFixture(t)
	m, ctx := f.m, t.Context()
	// TEAM_READER without its requester role: the group's google-service-account secret, whose
	// requesters are its owner group (policytest.TypeSecret), proxied as TEAM_READER is.
	secret := policytest.TypeSecret(listedReader, approversForm, policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	retag(t, m, policytest.Proxied(secret, "gcp"))
	pod := personPod{person: groupMember, service: podperson.LoginService, account: placementSubject}
	enrollment, key := pod.enrollAs(t, m.Store, "fixture-pod", placementIssuer)
	details := []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: listedReader, Actions: []string{"inject"}}}
	compact, err := record.Sign(key, m.Audience, details, "read inventory", "", new(600), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	request, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), compact, "")
	if err != nil || request.State != "granted" || request.GrantID == nil {
		t.Fatalf("Create(%s) = %+v, %v; want an automatic grant", listedReader, request, err)
	}
	grant := *request.GrantID
	release, err := m.Values(ctx, grant, enrollment, ReleaseCall{})
	if err != nil || release.Airlock == nil || release.Airlock.ProxyPassword == "" {
		t.Fatalf("Values = %+v, %v; want a proxy placeholder", release, err)
	}
	password := release.Airlock.ProxyPassword
	f.directory.MarkStale(approversGroup)
	if conn, err := m.AirlockConnection(ctx, password); err != nil || conn.GrantID != grant || len(conn.Names[listedReader].Slots) == 0 {
		t.Fatalf("AirlockConnection with an unread requesters group and no requester role = %+v, %v; want the grant and %s: the connection read does not check such a name", conn, err, listedReader)
	}
	if _, _, err := m.AirlockValues(ctx, grant); !errors.Is(err, podperson.ErrRosterUnavailable) || errors.Is(err, ErrGrantNotLive) ||
		!strings.Contains(fmt.Sprint(err), listedReader) || !strings.Contains(fmt.Sprint(err), approversGroup) || f.grantRevoked(t, grant) {
		t.Fatalf("AirlockValues with an unread requesters group = %v; want podperson.ErrRosterUnavailable naming %s and its group %s, never ErrGrantNotLive, with the grant still live", err, listedReader, approversGroup)
	}
}

// TestAPausedConnectionReadAnswersItsGrant: one grant of two names. A_READER has a requester role
// and a requesters group of its own; LISTED_READER has no requester role, so the connection read
// does not check its requesters, which name approversGroup. Once A_READER's group has no read in
// the last two hours, the connection read refuses with the pause, podperson.ErrRosterUnavailable
// naming A_READER and its group, and answers the grant beside it: its id and both names, marked
// Paused, so that the proxy's watch of a call it already carries for the grant reads on to the
// values read (proxy's readCarried). approversGroup is then read afresh without the person, a real
// end of LISTED_READER that the connection read does not see: it still answers the pause and the
// grant, and the values read ends the grant for good, ErrGrantNotLive and never the pause. The
// named revert: AirlockConnection answering the pause with no grant, which leaves the proxy's watch
// no grant to read the values of.
// If this test fails because it is brittle, delete it.
func TestAPausedConnectionReadAnswersItsGrant(t *testing.T) {
	t.Parallel()
	const (
		pausedReader = "A_READER"
		pausedGroup  = "readers@example.com"
		listedReader = "LISTED_READER"
	)
	f := placementFixture(t)
	m, ctx := f.m, t.Context()
	// A_READER is owned by a group of its own and holds another account than LISTED_READER, so
	// the two names are no bundle of one Google account (checkGoogleAccountBundle).
	f.directory.Set(pausedGroup, groupMember)
	value := strings.Replace(policytest.TypeValue(policy.TypeGoogleServiceAccount), "robot-1@", "robot-2@", 1)
	paused := policytest.TypeSecret(pausedReader, record.GroupPrefix+pausedGroup, policy.TierAgent, policy.TypeGoogleServiceAccount, value)
	paused.Tags["requester-role"] = "engineering"
	listed := policytest.TypeSecret(listedReader, approversForm, policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	retag(t, m, policytest.Proxied(paused, "gcp"), policytest.Proxied(listed, "gcp"))
	pod := personPod{person: groupMember, service: podperson.LoginService, account: placementSubject}
	enrollment, key := pod.enrollAs(t, m.Store, "fixture-pod", placementIssuer)
	details := []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: pausedReader, Actions: []string{"inject"}},
		{Type: record.KindAgentSecret, Identifier: listedReader, Actions: []string{"inject"}},
	}
	compact, err := record.Sign(key, m.Audience, details, "read inventory", "", new(600), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	request, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), compact, "")
	if err != nil || request.State != "granted" || request.GrantID == nil {
		t.Fatalf("Create(%s, %s) = %+v, %v; want an automatic grant", pausedReader, listedReader, request, err)
	}
	grant := *request.GrantID
	release, err := m.Values(ctx, grant, enrollment, ReleaseCall{})
	if err != nil || release.Airlock == nil || release.Airlock.ProxyPassword == "" {
		t.Fatalf("Values = %+v, %v; want a proxy placeholder", release, err)
	}
	password := release.Airlock.ProxyPassword
	if conn, err := m.AirlockConnection(ctx, password); err != nil || conn.Paused != nil || len(conn.Names[pausedReader].Slots) == 0 || len(conn.Names[listedReader].Slots) == 0 {
		t.Fatalf("AirlockConnection before the pause = %+v, %v; want both names, not paused", conn, err)
	}
	want := RequesterGroupUnread{Name: pausedReader, Groups: pausedGroup}
	pausedRead := func(when string) {
		t.Helper()
		conn, err := m.AirlockConnection(ctx, password)
		var pause RequesterGroupUnread
		if !errors.As(err, &pause) || pause != want || !errors.Is(err, podperson.ErrRosterUnavailable) || errors.Is(err, ErrGrantNotLive) ||
			conn.GrantID != grant || conn.Paused == nil || *conn.Paused != want ||
			len(conn.Names[pausedReader].Slots) == 0 || len(conn.Names[listedReader].Slots) == 0 || f.grantRevoked(t, grant) {
			t.Fatalf("AirlockConnection %s = %+v, %v; want the pause %+v and grant %s beside it with both names, marked Paused, the grant still live", when, conn, err, want, grant)
		}
	}
	f.directory.MarkStale(pausedGroup)
	pausedRead("with " + pausedReader + "'s group unread")
	f.directory.Set(approversGroup, secondMember)
	pausedRead("after " + listedReader + "'s group dropped the person")
	if _, _, err := m.AirlockValues(ctx, grant); !errors.Is(err, ErrGrantNotLive) || errors.Is(err, podperson.ErrRosterUnavailable) {
		t.Fatalf("AirlockValues after %s's group dropped the person = %v; want ErrGrantNotLive, never the pause", listedReader, err)
	}
	if !f.grantRevoked(t, grant) {
		t.Fatalf("the values read after the end left grant %s live; want it ended for good", grant)
	}
}

// TestAPauseNamesTheGroupItsDecisionFoundUnread: TEAM_READER's requesters group has no read in the
// last two hours, and a read of it lands just after the first look at it
// (groupstest.Directory.ReadAfterNextLook). The pause that the connection read and the proxy's
// values read each answer names that group, as the one look that decided the pause found it, and
// the grant stays live. The named revert: the pause looking at the group again for its words, which
// finds it read fresh and names no group.
// If this test fails because it is brittle, delete it.
func TestAPauseNamesTheGroupItsDecisionFoundUnread(t *testing.T) {
	t.Parallel()
	for _, use := range []string{"connection", "proxy-values"} {
		t.Run(use, func(t *testing.T) {
			t.Parallel()
			f := placementFixture(t)
			m, ctx := f.m, t.Context()
			pod := personPod{person: groupMember, service: podperson.LoginService, account: placementSubject}
			enrollment, key := pod.enrollAs(t, m.Store, "fixture-pod", placementIssuer)
			request := askPlacementReader(t, m, enrollment, key)
			checkPlacementRequest(t, request, true)
			grant := *request.GrantID
			release, err := m.Values(ctx, grant, enrollment, ReleaseCall{})
			if err != nil || release.Airlock == nil || release.Airlock.ProxyPassword == "" {
				t.Fatalf("Values = %+v, %v; want a proxy placeholder", release, err)
			}
			f.directory.MarkStale(approversGroup)
			f.directory.ReadAfterNextLook(approversGroup)
			switch use {
			case "connection":
				_, err = m.AirlockConnection(ctx, release.Airlock.ProxyPassword)
			case "proxy-values":
				_, _, err = m.AirlockValues(ctx, grant)
			}
			want := RequesterGroupUnread{Name: placementReader, Groups: approversGroup}
			var paused RequesterGroupUnread
			if !errors.As(err, &paused) || paused != want || !strings.Contains(fmt.Sprint(err), approversGroup) || f.grantRevoked(t, grant) {
				t.Fatalf("%s as the group is read just after the first look = %v; want the pause %+v, naming the group, with the grant still live", use, err, want)
			}
		})
	}
}
