package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type releaseEndingStand struct {
	machine                        *Machine
	enrollment, grant, code, stage string
	want                           error
	change                         func()
	observeRetained                func()
	connection                     AirlockConnection
	password                       string
	usedBefore                     int
}

var privateReleaseEndingCauses = []string{
	"restricted member", "served judge tag lowered", "served judge tag removed", "judged administrator",
	"judged federation retag", "moved source", "removed requester", "unnamed private project",
	"lowered lifetime", "changed profile", "lost host", "lost header", "post-read moved source",
}

// releaseEndingStandFor uses the real existing fixture constructors and their
// semantic mutations. A proxy stand first produces real placeholders and proves
// one through AirlockConnection, then changes the selected rule; its later call
// therefore reaches the shared AirlockValues checks, not a generic endGrant mock.
func releaseEndingStandFor(t *testing.T, cause string, proxy bool) releaseEndingStand {
	t.Helper()
	var m *Machine
	var enr string
	var key *ecdsa.PrivateKey
	name := "AUTO_TOKEN"
	judged := strings.HasPrefix(cause, "served judge") || strings.HasPrefix(cause, "judged ")
	if cause == "unnamed private project" {
		rules := proxyrules.Rules{}
		if proxy {
			rules = bound(rule("TEAM_TOKEN", "example"))
		}
		m, enr, key, _ = newProjectFixture(t, rules, publicTeam)
		name = "TEAM_TOKEN"
	} else if judged {
		m, enr, key = newJudgeFixture(t)
		name = "DEEL_API_KEY"
		if proxy {
			rollProfiles(t, m, kindFile(baseKind, name))
			m.Chain = NewChainVerifier(m.Store, m.Audience, m.Skew, m.Policy)
		}
	} else if cause == "changed profile" || cause == "lost host" || cause == "lost header" {
		m, enr, key = newAirlockFixture(t, kindFile(baseKind, name))
	} else if proxy {
		m, enr, key, _ = newPlaceholderFixture(t, bound(rule(name, "example")))
	} else {
		m, enr, key, _ = newFixture(t)
	}
	m.AirlockProxyURL, m.ProxyRoots = testProxyURL, func() string { return testCACertificate }
	stand := releaseEndingStand{machine: m, enrollment: enr, code: "GRANT_NOT_LIVE", stage: "policy", want: ErrGrantNotLive}
	var original memory.Secret
	switch cause {
	case "moved source", "post-read moved source":
		original = policytest.Secret(name, fixtureOperator, policy.TierAgent, policytest.TypeValue(policy.TypeGoogleLogin))
		retag(t, m, original)
	case "removed requester":
		retag(t, m, listedSecret(name, fixtureOperator, policy.TierAgent, fixtureOperator))
	case "lowered lifetime":
		original = policytest.Secret(name, fixtureOperator, policy.TierAgent, "auto-v1")
		original.Tags[policy.TagMaxGrant] = "1h"
		retag(t, m, original)
	case "judged federation retag":
		// This is an actual type retag: source movement precedes the later
		// judged-only gate in current source, so its legacy result is NOT_LIVE.
		retag(t, m, policytest.Judged(policytest.Secret(name, fixtureOperator, policy.TierHuman, policytest.TypeValue(policy.TypeAnthropicFederation)), 900, ""))
	}
	if judged {
		stand.grant = judgedGrant(t, m, enr, key, 600, name)
	} else {
		request, err := m.Create(t.Context(), enr, signRequestFor(t, m, key, 600, name), "")
		if err != nil || request.GrantID == nil || request.State != "granted" {
			t.Fatalf("prepare %s: Create = %+v, %v", cause, request, err)
		}
		stand.grant = *request.GrantID
	}
	if proxy {
		release, err := m.Values(t.Context(), stand.grant, enr, ReleaseCall{})
		if err != nil || release.Airlock == nil || release.Airlock.ProxyPassword == "" {
			t.Fatalf("prepare %s's real proxy placeholders = %+v, %v", cause, release, err)
		}
		stand.connection, err = m.AirlockConnection(t.Context(), release.Airlock.ProxyPassword)
		stand.password = release.Airlock.ProxyPassword
		if err != nil || stand.connection.GrantID != stand.grant {
			t.Fatalf("prove %s's actual proxy grant = %+v, %v", cause, stand.connection, err)
		}
	}
	stand.usedBefore = len(grantUsedDetails(t, m, stand.grant))
	switch cause {
	case "restricted member":
		stand.stage = "restricted-member"
		stand.change = func() {
			dispatch := projectaccesstest.NewServer(t, nil, map[string]string{fixtureOperator: projectaccess.MemberRestricted})
			client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
			client.Keep(m.Store, nil, nil)
			m.Projects = client
			stand.observeRetained = func() {
				kind, found, err := m.Store.KeptMemberKind(t.Context(), fixtureOperator)
				if err != nil || !found || kind.Kind != projectaccess.MemberRestricted || kind.AsOf.IsZero() {
					t.Fatalf("independent restricted-person observation did not survive: %+v, %t, %v", kind, found, err)
				}
				dispatch.SetDown(true)
				if kind, err := client.MemberKind(t.Context(), fixtureOperator); err != nil || kind != projectaccess.MemberRestricted {
					t.Fatalf("the process lost its actual cached restricted answer: %q, %v", kind, err)
				}
				dispatch.SetDown(false)
			}
		}
	case "served judge tag lowered", "served judge tag removed":
		stand.code, stand.stage, stand.want = "GRANT_CHAIN_INVALID", "chain", ErrGrantChainInvalid
		stand.change = func() {
			secret := policytest.Secret(name, fixtureOperator, policy.TierHuman, "deel-v1")
			if cause == "served judge tag lowered" {
				secret = policytest.Judged(secret, 599, "")
			}
			retag(t, m, secret)
		}
	case "judged administrator":
		stand.change = func() { retag(t, m, deelAsAdmin()) }
	case "judged federation retag":
		stand.change = func() {
			retag(t, m, policytest.Judged(policytest.TypeSecret(name, fixtureOperator, policy.TierHuman, policy.TypeAnthropicFederation, policytest.TypeValue(policy.TypeAnthropicFederation)), 900, ""))
		}
	case "moved source":
		stand.change = func() {
			retag(t, m, policytest.TypeSecret(name, fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, original.Value))
		}
	case "removed requester":
		stand.change = func() { retag(t, m, listedSecret(name, fixtureOperator, policy.TierAgent, otherPerson)) }
	case "unnamed private project":
		stand.change = func() {
			dispatch := answerFrom(t, m, dispatchRows(privateTeam(fixtureOperator)))
			client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
			client.Keep(m.Store, nil, nil)
			m.Projects = client
			stand.observeRetained = func() {
				kept, found, err := m.Store.KeptProjectStanding(t.Context(), "", teamProject)
				if err != nil || !found || kept.Visibility != projectaccess.VisibilityPrivate || kept.AskedAt.IsZero() {
					t.Fatalf("independent private-project observation did not survive: %+v, %t, %v", kept, found, err)
				}
				dispatch.SetDown(true)
				if answer, err := client.Access(t.Context(), teamProject, ""); err != nil || answer.Visibility != projectaccess.VisibilityPrivate {
					t.Fatalf("the process lost its actual cached private-project answer: %+v, %v", answer, err)
				}
				dispatch.SetDown(false)
			}
		}
	case "lowered lifetime":
		stand.stage = "lifetime"
		stand.change = func() { original.Tags[policy.TagMaxGrant] = "5m"; retag(t, m, original) }
	case "changed profile":
		stand.stage = "profile"
		stand.change = func() { rollProfiles(t, m, policytest.KindsFile(`{"name":"AUTO_TOKEN","proxy":"github"}`)) }
	case "lost host", "lost header":
		stand.stage = "proxy-scope"
		stand.change = func() {
			before := m.Policy.Get().Secrets[name].ProfileDigest
			kinds := lostHostKind
			if cause == "lost header" {
				kinds = lostHeaderKind
			}
			rollProfiles(t, m, kindFile(kinds, name))
			if m.Policy.Get().Secrets[name].ProfileDigest != before {
				t.Fatal("the kind-only loss changed the profile fingerprint instead")
			}
		}
	case "post-read moved source":
		stand.stage = "post-read-source"
		stand.change = func() {
			var duringErr error
			source := fixtureStore(m)
			m.Secrets = retagDuringRead{Reader: m.Secrets, once: &sync.Once{}, err: &duringErr, during: func(ctx context.Context) error {
				source.Put(policytest.TypeSecret(name, fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, original.Value))
				return m.Policy.Refresh(ctx)
			}}
			stand.observeRetained = func() {
				if duringErr != nil || m.Policy.Get().Secrets[name].Type() != policy.TypeGoogleLogin {
					t.Fatalf("the actual post-read retag did not survive: %v", duringErr)
				}
			}
		}
	default:
		t.Fatalf("no real ending fixture for %q", cause)
	}
	stand.change()
	return stand
}

func TestCredentialReleaseEndingsCommitWithTheirRefusal(t *testing.T) {
	t.Parallel()
	for _, cause := range privateReleaseEndingCauses {
		t.Run(cause, func(t *testing.T) {
			for _, mode := range []string{"success", "ending append", "append", "commit", "before", "after"} {
				t.Run(mode, func(t *testing.T) {
					stand := releaseEndingStandFor(t, cause, false)
					m, enr, grant := stand.machine, stand.enrollment, stand.grant
					capture := captureRecords(m)
					var fired func()
					if mode != "success" {
						kind, fault := audit.KindGrantReleaseRefused, mode
						if mode == "ending append" {
							kind, fault = audit.KindGrantRevoked, "append"
						}
						fired, _ = installRefusalFault(t, m, kind, fault)
					}
					id, err := recordedAttempt(t, func(ctx context.Context) error {
						release, err := m.Values(ctx, grant, enr, ReleaseCall{})
						if release.Values != nil || release.Airlock != nil {
							t.Errorf("a refused release returned values/placeholders: %+v", release)
						}
						return err
					})
					if mode == "success" {
						if !errors.Is(err, stand.want) {
							t.Fatalf("%s ending = %v; want %v", cause, err, stand.want)
						}
					} else {
						requireOperationalAuditFailure(t, err, mode)
						fired()
					}
					durable := mode == "success" || mode == "after"
					by, ends := endedForGood(t, m, grant)
					if durable {
						if by != GrantEndedActor || ends != 1 {
							t.Fatalf("%s ending = revoked_by %q, %d actual end rows", cause, by, ends)
						}
						row := requirePrivateRefusal(t, m, id, audit.KindGrantReleaseRefused, stand.code, enr)
						if row.grant != grant || row.request == "" || row.detail.Stage != stand.stage || row.facts.State != "granted" {
							t.Fatalf("%s refusal names the wrong deciding inputs: %+v", cause, row)
						}
						var endedXact string
						var sameGrantWrite bool
						if err := m.Store.Pool.QueryRow(t.Context(), `select a.xact_id::text,
							g.xmin::text = ((a.xact_id::text::numeric % 4294967296)::bigint)::text
							from audit a join grants g on g.id=a.grant_id where a.kind='grant.revoked' and a.grant_id=$1`, grant).Scan(&endedXact, &sameGrantWrite); err != nil || endedXact != row.xact || !sameGrantWrite {
							t.Fatalf("%s grant/update/end/refusal did not share one real transaction: %q/%q, %t, %v", cause, endedXact, row.xact, sameGrantWrite, err)
						}
					} else {
						if by != "" || ends != 0 {
							t.Fatalf("%s audit failure independently ended the grant: by=%q rows=%d", cause, by, ends)
						}
						if rows := refusalsForAnswer(t, m, id); len(rows) != 0 {
							t.Fatalf("failed %s attempt kept refusal rows: %+v", cause, rows)
						}
						if lines := loggedLines(t, capture, store.GrantLogMessage); len(lines) != 0 {
							t.Fatalf("failed %s attempt claimed completed end/refusal rows: %+v", cause, lines)
						}
						if lines := loggedLines(t, capture, GrantChainInvalidMessage); len(lines) != 0 {
							t.Fatalf("failed %s attempt claimed a completed chain refusal: %+v", cause, lines)
						}
					}
					if used := len(grantUsedDetails(t, m, grant)); used != stand.usedBefore {
						t.Fatalf("%s refusal changed prior successful-use rows from %d to %d", cause, stand.usedBefore, used)
					}
					if stand.observeRetained != nil {
						stand.observeRetained()
					}
				})
			}
		})
	}
}

func TestSharedAirlockEndingsKeepTheirIndependentAudit(t *testing.T) {
	t.Parallel()
	for _, cause := range privateReleaseEndingCauses {
		t.Run(cause, func(t *testing.T) {
			stand := releaseEndingStandFor(t, cause, true)
			m := stand.machine
			// This real fault would stop a wrongly routed credential-values
			// refusal. The airlock must instead commit its independent end.
			_, _ = installRefusalFault(t, m, audit.KindGrantReleaseRefused, "append")
			values, _, err := m.AirlockValues(t.Context(), stand.connection.GrantID)
			if !errors.Is(err, stand.want) || len(values) != 0 {
				t.Fatalf("airlock %s = %+v, %v; want its existing refusal and no values", cause, values, err)
			}
			if by, ends := endedForGood(t, m, stand.grant); by != GrantEndedActor || ends != 1 {
				t.Fatalf("airlock %s lost its independent end: by=%q rows=%d", cause, by, ends)
			}
			requireNoCredentialRefusal(t, m, "airlock "+cause, stand.grant)
			if used := len(grantUsedDetails(t, m, stand.grant)); used != stand.usedBefore {
				t.Fatalf("airlock %s changed its earlier successful-use rows", cause)
			}
			if stand.observeRetained != nil {
				stand.observeRetained()
			}
		})
	}

	// AirlockValues reads only the names behind the airlock, yet its post-read
	// recheck covers every granted name. A source moved during the read of the
	// bound name ends the grant for the skipped unbound name, independently.
	t.Run("post-read moved source of the skipped granted name", func(t *testing.T) {
		m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
		original := policytest.Secret("SKIPPED_TOKEN", fixtureOperator, policy.TierAgent, policytest.TypeValue(policy.TypeGoogleLogin))
		retag(t, m, original)
		_, grant := grantOf(t, m, enr, key, "read both", "AUTO_TOKEN", "SKIPPED_TOKEN")
		release, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
		if err != nil || release.Airlock == nil || release.Airlock.ProxyPassword == "" {
			t.Fatalf("prepare the two-name proxy grant = %+v, %v", release, err)
		}
		if _, held := release.Airlock.Names["SKIPPED_TOKEN"]; held {
			t.Fatal("the unbound name went behind the airlock, so the proxy would read it")
		}
		usedBefore := len(grantUsedDetails(t, m, grant))
		skippedSource := m.Policy.Get().Secrets["SKIPPED_TOKEN"].Source
		var duringErr error
		source := fixtureStore(m)
		reads := &readSources{Reader: retagDuringRead{Reader: m.Secrets, once: &sync.Once{}, err: &duringErr, during: func(ctx context.Context) error {
			source.Put(policytest.TypeSecret("SKIPPED_TOKEN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, original.Value))
			return m.Policy.Refresh(ctx)
		}}}
		m.Secrets = reads
		capture := captureRecords(m)
		_, _ = installRefusalFault(t, m, audit.KindGrantReleaseRefused, "append")
		values, _, err := m.AirlockValues(t.Context(), grant)
		if !errors.Is(err, ErrGrantNotLive) || !errors.Is(err, errSourceMoved) || len(values) != 0 {
			t.Fatalf("airlock release whose skipped name moved = %+v, %v; want the moved-source refusal and no values", values, err)
		}
		if duringErr != nil || m.Policy.Get().Secrets["SKIPPED_TOKEN"].Type() != policy.TypeGoogleLogin {
			t.Fatalf("the actual post-read retag did not survive: %v", duringErr)
		}
		if slices.Contains(reads.sources(), skippedSource) || len(reads.sources()) == 0 {
			t.Fatalf("the airlock read %v; want the bound name's source alone, never the skipped %s", reads.sources(), skippedSource)
		}
		if by, ends := endedForGood(t, m, grant); by != GrantEndedActor || ends != 1 {
			t.Fatalf("the skipped name's moved source lost its independent end: by=%q rows=%d", by, ends)
		}
		lines := loggedLines(t, capture, store.GrantLogMessage)
		if len(lines) != 1 || lines[0].attrs["kind"] != string(audit.KindGrantRevoked) || lines[0].attrs["grant_id"] != grant {
			t.Fatalf("lines = %+v; want the independent grant.revoked line alone", lines)
		}
		requireNoCredentialRefusal(t, m, "the skipped name's airlock ending", grant)
		if used := len(grantUsedDetails(t, m, grant)); used != usedBefore {
			t.Fatalf("the refused airlock release changed successful-use rows from %d to %d", usedBefore, used)
		}
	})
}

// readSources records each source the real store wrapped below it is asked for.
type readSources struct {
	secretstore.Reader
	mu   sync.Mutex
	read []string
}

func (r *readSources) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	r.mu.Lock()
	r.read = append(r.read, source)
	r.mu.Unlock()
	return r.Reader.Read(ctx, source, opts)
}

func (r *readSources) sources() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.read)
}

// requireNoCredentialRefusal holds an independent ending outside the credential
// values transaction: no grant.release_refused row, and the real fault a wrongly
// routed joint refusal would have hit never fired.
func requireNoCredentialRefusal(t *testing.T, m *Machine, what string, grants ...string) {
	t.Helper()
	var refusals int
	var fired bool
	if err := m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from audit where kind='grant.release_refused' and grant_id = any($1::uuid[])),
		(select is_called from private_refusal_fault_seen)`, grants).Scan(&refusals, &fired); err != nil || refusals != 0 || fired {
		t.Fatalf("%s crossed into the joint credential refusal boundary: rows=%d fault=%t, %v", what, refusals, fired, err)
	}
}

// TestDirectAirlockEndingsKeepTheirIndependentAudit drives the airlock's own
// endings (AirlockConnection's restricted member and project rule, and the
// restricted grant set of ProxyGrantsOfEnrollment) through their real surfaces.
// Each commits its own grant.revoked and line. A failure ending a later grant of
// the set leaves the earlier committed end, and no joint rollback spans the set.
func TestDirectAirlockEndingsKeepTheirIndependentAudit(t *testing.T) {
	t.Parallel()
	for _, cause := range []string{"restricted member", "unnamed private project"} {
		t.Run("connection "+cause, func(t *testing.T) {
			stand := releaseEndingStandFor(t, cause, true)
			m := stand.machine
			capture := captureRecords(m)
			_, _ = installRefusalFault(t, m, audit.KindGrantReleaseRefused, "append")
			conn, err := m.AirlockConnection(t.Context(), stand.password)
			if !errors.Is(err, ErrGrantNotLive) || conn.GrantID != "" || len(conn.Names) != 0 {
				t.Fatalf("AirlockConnection after %s = %+v, %v; want its existing GRANT_NOT_LIVE family and nothing carried", cause, conn, err)
			}
			if cause == "restricted member" && !errors.Is(err, errRestrictedMember) {
				t.Fatalf("AirlockConnection of a restricted member = %v; want errRestrictedMember", err)
			}
			if by, ends := endedForGood(t, m, stand.grant); by != GrantEndedActor || ends != 1 {
				t.Fatalf("airlock connection %s lost its independent end: by=%q rows=%d", cause, by, ends)
			}
			lines := loggedLines(t, capture, store.GrantLogMessage)
			if len(lines) != 1 || lines[0].attrs["kind"] != string(audit.KindGrantRevoked) || lines[0].attrs["grant_id"] != stand.grant {
				t.Fatalf("airlock connection %s lines = %+v; want its one committed grant.revoked line", cause, lines)
			}
			requireNoCredentialRefusal(t, m, "airlock connection "+cause, stand.grant)
			if stand.observeRetained != nil {
				stand.observeRetained()
			}
		})
	}

	t.Run("restricted grant set keeps an earlier committed end after a later failure", func(t *testing.T) {
		m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example"), rule("SECOND_TOKEN", "example")))
		retag(t, m, policytest.Secret("SECOND_TOKEN", fixtureOperator, policy.TierAgent, "second-v1"))
		_, first := grantOf(t, m, enr, key, "read the first", "AUTO_TOKEN")
		_, second := grantOf(t, m, enr, key, "read the second", "SECOND_TOKEN")
		listed := slices.Sorted(slices.Values([]string{first, second}))
		for _, grantID := range listed {
			if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
				t.Fatalf("Values(%s): %v", grantID, err)
			}
		}
		dispatch := projectaccesstest.NewServer(t, nil, map[string]string{fixtureOperator: projectaccess.MemberRestricted})
		m.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
		capture := captureRecords(m)
		_, _ = installRefusalFault(t, m, audit.KindGrantReleaseRefused, "append")
		// The set ends its grants in grant id order, each in its own transaction;
		// the real audit insert of the later one fails.
		later := listed[1]
		if _, err := m.Store.Pool.Exec(t.Context(), `create function direct_airlock_end_fails() returns trigger language plpgsql as $$ begin
			raise exception 'direct airlock end audit failure' using errcode='23514'; end $$;`+
			fmt.Sprintf(`create trigger direct_airlock_end_fails before insert on audit for each row
			when (new.kind='grant.revoked' and new.grant_id='%s'::uuid) execute function direct_airlock_end_fails()`, later)); err != nil {
			t.Fatal(err)
		}
		both := []string{"AUTO_TOKEN", "SECOND_TOKEN"}
		got, err := m.ProxyGrantsOfEnrollment(t.Context(), enr, "", both)
		if err == nil || errors.Is(err, ErrGrantNotLive) || IsRefusal(err) || len(got) != 0 {
			t.Fatalf("the set whose later end failed = %v, %v; want the operational failure and no grant answered", grantIDs(got), err)
		}
		if by, ends := endedForGood(t, m, listed[0]); by != GrantEndedActor || ends != 1 {
			t.Fatalf("the earlier committed end was rolled back by the later failure: by=%q rows=%d", by, ends)
		}
		if by, ends := endedForGood(t, m, later); by != "" || ends != 0 {
			t.Fatalf("the failed later end left by=%q rows=%d; want that grant untouched", by, ends)
		}
		lines := loggedLines(t, capture, store.GrantLogMessage)
		if len(lines) != 1 || lines[0].attrs["grant_id"] != listed[0] {
			t.Fatalf("lines after the partial set ending = %+v; want only the committed earlier end's", lines)
		}
		if _, err := m.Store.Pool.Exec(t.Context(), `drop trigger direct_airlock_end_fails on audit; drop function direct_airlock_end_fails()`); err != nil {
			t.Fatal(err)
		}
		got, err = m.ProxyGrantsOfEnrollment(t.Context(), enr, "", both)
		if !errors.Is(err, ErrGrantNotLive) || !errors.Is(err, errRestrictedMember) || len(got) != 0 {
			t.Fatalf("the set read again = %v, %v; want the restricted-member refusal", grantIDs(got), err)
		}
		for _, grantID := range listed {
			if by, ends := endedForGood(t, m, grantID); by != GrantEndedActor || ends != 1 {
				t.Fatalf("grant %s after the set ended: by=%q rows=%d; want exactly one end each", grantID, by, ends)
			}
		}
		requireNoCredentialRefusal(t, m, "the restricted grant set", listed...)
	})
}

// stagedResponse is grant's airlock_placeholders rows by name/slot and the
// delivery its AUTO_TOKEN request_secrets row records.
func stagedResponse(t *testing.T, m *Machine, grant string) (map[string]string, string) {
	t.Helper()
	var delivery string
	if err := m.Store.Pool.QueryRow(t.Context(), `select rs.delivery from request_secrets rs join grants g on g.request_id=rs.request_id
		where g.id=$1 and rs.name='AUTO_TOKEN'`, grant).Scan(&delivery); err != nil {
		t.Fatal(err)
	}
	return placeholderRows(t, m, grant), delivery
}

// TestAirlockStagingCommitsOnlyWithItsFinalUse holds the credential-values
// response's placeholder inserts and delivery update to the final use
// transaction. A definite audit failure keeps none of this attempt's writes and
// releases nothing, while an earlier committed response and a concurrent winner
// that commits while the attempt waits for its grant lock are kept and handed back.
func TestAirlockStagingCommitsOnlyWithItsFinalUse(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"append", "commit"} {
		t.Run("an audit "+mode+" failure keeps no staged write", func(t *testing.T) {
			m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
			_, grant := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			rows, delivery := stagedResponse(t, m, grant)
			if len(rows) != 0 || delivery != "inject" {
				t.Fatalf("before any release: placeholders %v, delivery %q; want none and the column's default", rows, delivery)
			}
			fired, restore := installRefusalFault(t, m, audit.KindGrantUsed, mode)
			release, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
			requireOperationalAuditFailure(t, err, mode)
			fired()
			if release.Values != nil || release.Airlock != nil {
				t.Fatalf("a release whose use audit failed answered %+v", release)
			}
			if rows, after := stagedResponse(t, m, grant); len(rows) != 0 || after != delivery || len(grantUsedDetails(t, m, grant)) != 0 {
				t.Fatalf("the failed attempt kept placeholders %v, delivery %q, or a use row", rows, after)
			}
			restore()
			first, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
			if err != nil || first.Airlock == nil {
				t.Fatalf("the next release = %+v, %v", first, err)
			}
			rows, delivery = stagedResponse(t, m, grant)
			if len(rows) != 1 || rows["AUTO_TOKEN/"+SlotValue] != first.Airlock.Names["AUTO_TOKEN"].Slots[SlotValue] || delivery != "proxy" {
				t.Fatalf("the successful release committed placeholders %v and delivery %q; want its response's", rows, delivery)
			}
		})
	}

	t.Run("a later failed attempt keeps the earlier committed response", func(t *testing.T) {
		m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
		_, grant := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
		first, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
		if err != nil || first.Airlock == nil {
			t.Fatalf("the first release = %+v, %v", first, err)
		}
		before, delivery := stagedResponse(t, m, grant)
		fired, _ := installRefusalFault(t, m, audit.KindGrantUsed, "append")
		release, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
		requireOperationalAuditFailure(t, err, "append")
		fired()
		if release.Airlock != nil {
			t.Fatalf("the failed attempt handed back %+v", release.Airlock)
		}
		if after, kept := stagedResponse(t, m, grant); !maps.Equal(after, before) || kept != delivery || delivery != "proxy" {
			t.Fatalf("the failed attempt changed the committed response: %v/%q, was %v/%q", after, kept, before, delivery)
		}
		if used := len(grantUsedDetails(t, m, grant)); used != 1 {
			t.Fatalf("grant.used rows = %d; want the first release's alone", used)
		}
	})

	t.Run("a concurrent committed winner is read through the final transaction", func(t *testing.T) {
		m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
		_, grant := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
		ctx := t.Context()
		holder, err := m.Store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, `select 1 from grants where id=$1 for update`, grant); err != nil {
			t.Fatal(err)
		}
		// Keep the holder and the observer on the original pool. The request
		// gets the relay's one backend, whose actual PID is known before it runs.
		observer := m.Store.Pool
		relayRefusalMachine(t, m)
		connection, err := m.Store.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		releasePID := connection.Conn().PgConn().PID()
		connection.Release()
		type answer struct {
			release Release
			err     error
		}
		done := make(chan answer, 1)
		go func() {
			release, err := m.Values(ctx, grant, enr, ReleaseCall{})
			done <- answer{release, err}
		}()
		pid := holder.Conn().PgConn().PID()
		testwait.Until(t, "the release's final use to wait behind the grant writer", func() (struct{}, bool) {
			select {
			case early := <-done:
				t.Fatalf("the release answered %+v before its final use waited for the grant lock", early)
			default:
			}
			return struct{}{}, slices.Contains(storetest.LockWaitersBehind(t, observer, pid), int32(releasePID))
		})
		// The attempt already prepared its own candidate; this winner commits first.
		winner := placeholder.Prefix + "concurrentWinnerOfTheFinalUse0"
		if _, err := holder.Exec(ctx, `insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot, expires_at)
			select $1, $2, id, 'AUTO_TOKEN', $3, expires_at from grants where id=$4`, placeholder.Hash(winner), winner, SlotValue, grant); err != nil {
			t.Fatal(err)
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		got := testwait.Receive(t, "the release once the concurrent winner committed", done)
		if got.err != nil || got.release.Airlock == nil || got.release.Airlock.Names["AUTO_TOKEN"].Slots[SlotValue] != winner || got.release.Airlock.ProxyPassword != winner {
			t.Fatalf("the release = %+v, %v; want the committed winner %s handed back", got.release.Airlock, got.err, winner)
		}
		if rows, delivery := stagedResponse(t, m, grant); len(rows) != 1 || rows["AUTO_TOKEN/"+SlotValue] != winner || delivery != "proxy" {
			t.Fatalf("after the release: placeholders %v, delivery %q; want the winner alone and the proxy delivery", rows, delivery)
		}
	})
}
