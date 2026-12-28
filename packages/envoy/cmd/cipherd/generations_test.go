package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func bundleAt(generation int64) policyBundle {
	head := headAt(1, generation)
	given := givenIdentity{generation: generation, file: head.ProfileFileDigest}
	for version := range given.configurations {
		given.configurations[version] = head.ConfigurationDigest
	}
	return policyBundle{identity: given}
}

func headOf(p policyIdentity) policyrev.Head {
	return policyrev.Head{Revision: 4, ProfileGeneration: p.generation, ProfileFileDigest: p.file, ConfigurationDigest: p.configuration}
}

func TestTheStartServesTheBundleTheHeadNames(t *testing.T) {
	t.Parallel()
	other := headAt(4, 1)
	other.ConfigurationDigest = "sha256:other"
	next, same := bundleAt(2), bundleAt(1)
	broken := errors.New("the candidate's file does not parse")
	for _, row := range []struct {
		name          string
		head          policyrev.Head
		active        policyBundle
		candidate     *policyBundle
		unusable      error
		serves, holds int64
		refused       bool
	}{
		{"no candidate", headAt(4, 3), bundleAt(1), nil, nil, 1, 0, false},
		{"the head is active", headAt(4, 1), bundleAt(1), &next, nil, 1, 2, false},
		{"the database has no head", policyrev.Head{}, bundleAt(1), &next, nil, 1, 2, false},
		{"a restart after the activation", headAt(4, 2), bundleAt(1), &next, nil, 2, 0, false},
		{"the apply has made the candidate active", headAt(4, 1), bundleAt(1), &same, nil, 1, 0, false},
		{"a candidate of an older generation than active", headAt(4, 2), bundleAt(2), &same, nil, 2, 0, false},
		{"active waits for its activation", headAt(4, 1), bundleAt(3), &next, nil, 3, 0, false},
		{"a head above both", headAt(4, 3), bundleAt(1), &next, nil, 0, 0, true},
		{"active's generation with another configuration", other, bundleAt(1), &next, nil, 0, 0, true},
		{"an unusable candidate beside the head's policy", headAt(4, 1), bundleAt(1), nil, broken, 1, 0, false},
		{"an unusable candidate and no head", policyrev.Head{}, bundleAt(1), nil, broken, 1, 0, false},
		{"an unusable candidate and a head active cannot serve", headAt(4, 2), bundleAt(1), nil, broken, 0, 0, true},
	} {
		serve, hold, err := selectPolicyBundle(row.head, row.active, row.candidate, row.unusable)
		if row.refused {
			wants := []string{row.active.identity.at(row.head).String(), headIdentity(row.head).String()}
			if row.candidate != nil {
				wants = append(wants, row.candidate.identity.at(row.head).String())
			}
			for _, want := range wants {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s: selectPolicyBundle = %v; want a refusal naming %s", row.name, err, want)
				}
			}
			if row.unusable != nil && !errors.Is(err, row.unusable) {
				t.Errorf("%s: selectPolicyBundle = %v; want the reason the candidate cannot be used", row.name, err)
			}
			continue
		}
		var holds int64
		if hold != nil {
			holds = hold.identity.generation
		}
		if err != nil || serve.identity.generation != row.serves || holds != row.holds {
			t.Errorf("%s: selectPolicyBundle serves generation %d and holds %d, %v; want %d and %d", row.name, serve.identity.generation, holds, err, row.serves, row.holds)
		}
	}
}

// givenBundle is the policy of file as a start reads it, under a configuration whose digest differs
// between the descriptor versions, with the access settings access.
func givenBundle(t *testing.T, configuration policy.Configuration, file, access string) policyBundle {
	t.Helper()
	bundle, err := newPolicyBundle(config.Config{PolicyConfiguration: configuration, AccessDigest: access}, policytest.Profiles(t, file), nil)
	if err != nil {
		t.Fatalf("read the policy %s: %v", file, err)
	}
	return bundle
}

// committedAs is the head that a revision of b's policy at descriptor version leaves.
func committedAs(t *testing.T, b policyBundle, revision int64, version int) policyrev.Head {
	t.Helper()
	_, digest, err := b.cfg.PolicyConfiguration.DescriptorOf(version)
	if err != nil {
		t.Fatalf("the descriptor of version %d: %v", version, err)
	}
	return policyrev.Head{Revision: revision, ProfileGeneration: b.profiles.Generation(), ProfileFileDigest: b.profiles.FileDigest(),
		ConfigurationDigest: digest, DescriptorVersion: version}
}

// A store that has not converted keeps the descriptor version of the revision before, whichever build
// serves it. So a start that is given a candidate knows its own policy in such a head, and the
// candidate in the head its activation leaves, and its row names the candidate as that head does.
func TestAStartBesideACandidateReadsAHeadAtTheHeadsOwnDescriptorVersion(t *testing.T) {
	t.Parallel()
	const routine = `{"generation": 2, "profiles": []}`
	configuration := policytest.Loader(nil).Configuration
	for _, row := range []struct {
		name, candidate string
		before, after   int
	}{
		{"a routine raise of an unconverted store", routine, 2, 2},
		{"a routine raise over a head of the first version", routine, 1, 2},
		{"the raise that converts", policytest.PolicyStore(routine), 2, 3},
		{"a routine raise of a converted store", routine, 3, 3},
	} {
		active, next := givenBundle(t, configuration, `{"generation": 1, "profiles": []}`, ""), givenBundle(t, configuration, row.candidate, "")
		before, after := committedAs(t, active, 5, row.before), committedAs(t, next, 6, row.after)

		serve, hold, err := selectPolicyBundle(before, active, &next, nil)
		if err != nil || serve.identity != active.identity || hold == nil || hold.identity != next.identity {
			t.Errorf("%s: before the activation the start serves generation %d and holds a candidate: %t, %v; want 1, and the candidate held", row.name, serve.identity.generation, hold != nil, err)
			continue
		}
		if given := asCandidate(before, active, serve, hold); !given.of(after) {
			t.Errorf("%s: before the activation the row names the candidate %s; want what the activation commits, %s", row.name, given, headIdentity(after))
		}
		gens := &generations{served: &generation{policyBundle: serve}, held: &generation{policyBundle: *hold}}
		if gens.of(&policy.Set{Head: before}) != gens.served || gens.of(&policy.Set{Head: after}) != gens.held {
			t.Errorf("%s: a set of the head before the activation is the served policy's: %t, and one of the head after it the candidate's: %t; want both", row.name,
				gens.of(&policy.Set{Head: before}) == gens.served, gens.of(&policy.Set{Head: after}) == gens.held)
		}
		activated := new(policy.Current)
		current, err := loadChosen(func() (*policy.Current, error) { return nil, policyrev.ErrConfiguration }, hold.identity,
			func() (policyrev.Head, error) { return after, nil }, func() (*policy.Current, error) { return activated, nil })
		if err != nil || current != activated {
			t.Errorf("%s: a start whose candidate was activated meanwhile loads the candidate: %t, %v; want it to", row.name, current == activated, err)
		}

		serve, hold, err = selectPolicyBundle(after, active, &next, nil)
		if err != nil || serve.identity != next.identity || hold != nil {
			t.Errorf("%s: after the activation the start serves generation %d and holds a candidate: %t, %v; want 2 and none", row.name, serve.identity.generation, hold != nil, err)
			continue
		}
		if given := asCandidate(after, active, serve, hold); !given.of(after) {
			t.Errorf("%s: after the activation the row names the candidate %s; want the head's own, %s", row.name, given, headIdentity(after))
		}
	}
}

// A pod of an earlier preparation starts once the activation has committed. Its access settings are not
// the ones activated, and the store refuses it by the candidate its row names, so that name must be the
// one an unconverted head has.
func TestAPodOfAnEarlierPreparationIsRefusedOverAnUnconvertedHead(t *testing.T) {
	t.Parallel()
	const activeFile, nextFile = `{"generation": 1, "profiles": []}`, `{"generation": 2, "profiles": []}`
	const address, activated, earlier = "https://a.example", "the settings activated", "the settings of an earlier preparation"
	ctx, st := t.Context(), storetest.Open(t)
	loader := policytest.Bind(policytest.Loader(memory.New(policytest.Secret("DEEL_API_KEY", policy.OwnerShared, policy.TierAgent, "v"))), st)
	loader.Profiles = policytest.Profiles(t, activeFile)
	policytest.Bound(t, loader, st, nil)
	loader.Profiles = policytest.Profiles(t, nextFile)
	holder, err := policy.NewCandidateOn(ctx, loader, nil)
	if err != nil {
		t.Fatalf("load the candidate: %v", err)
	}
	candidate, listed, _ := holder.PreparedCandidate()

	// started is the row of a process that starts now with the settings access, as the boot records it.
	started := func(process, access string) store.PolicyReplica {
		t.Helper()
		head, err := st.PolicyIdentity(ctx)
		if err != nil || head.DescriptorVersion != policytest.MainDescriptorVersion {
			t.Fatalf("UNKNOWN: the head is of descriptor version %d, %v; want an unconverted one, of version %d", head.DescriptorVersion, err, policytest.MainDescriptorVersion)
		}
		active, next := givenBundle(t, loader.Configuration, activeFile, access), givenBundle(t, loader.Configuration, nextFile, access)
		serve, hold, err := selectPolicyBundle(head, active, &next, nil)
		if err != nil {
			t.Fatalf("%s chooses its policy: %v", process, err)
		}
		gens := &generations{served: &generation{policyBundle: serve}, candidate: asCandidate(head, active, serve, hold)}
		row := store.PolicyReplica{Process: process, Serves: address, Serving: true, LiveFor: time.Hour, ProfileGeneration: head.ProfileGeneration,
			ProfileFileDigest: head.ProfileFileDigest, ConfigurationDigest: head.ConfigurationDigest, SnapshotDigest: head.SnapshotDigest}
		if hold != nil {
			gens.held = &generation{policyBundle: *hold}
			writePrepared(&row, candidate, listed)
		}
		gens.record(&row)
		return row
	}

	if _, err := st.RegisterPolicyReplica(ctx, started("a-1", activated)); err != nil {
		t.Fatalf("register the process that holds the candidate: %v", err)
	}
	before, err := st.PolicyIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policytest.Activate(ctx, st, before, candidate, listed); err != nil {
		t.Fatalf("activate the candidate: %v", err)
	}
	if _, err := st.RegisterPolicyReplica(ctx, started("a-2", earlier)); !errors.Is(err, policyrev.ErrCandidateAccess) {
		t.Errorf("the registration of a pod with %s = %v; want %v", earlier, err, policyrev.ErrCandidateAccess)
	}
	if _, err := st.RegisterPolicyReplica(ctx, started("a-3", activated)); err != nil {
		t.Errorf("control: the registration of a pod with %s = %v; want it registered", activated, err)
	}
}

func TestACandidateThatFailsAStartCheckLeavesActiveToServe(t *testing.T) {
	t.Parallel()
	secretFile := signInClientSecretFile(t)
	const next = `{"generation": 2, "profiles": []}`
	for _, row := range []struct {
		name, profiles, settings string
		holds                    int64
		unusable                 string
	}{
		{"none is mounted", "", "", 0, ""},
		{"a sound one", next, "", 2, ""},
		{"its profiles file does not parse", `{"generation": 2, "profiles": [`, "", 0, "BROKER_PROFILES_FILE"},
		{"its settings file does not parse", next, "not JSON", 0, "BROKER_CANDIDATE_POLICY_SETTINGS_FILE"},
		{"it changes active under active's own generation", `{"generation": 1, "namespaces": ["acme"], "profiles": []}`, "", 0, "higher generation"},
	} {
		env := map[string]string{
			"BROKER_DATABASE_URL":              "postgres://unused",
			"BROKER_PUBLIC_URL":                "https://secrets.internal.example",
			"BROKER_SECRETS_PREFIX":            policytest.Prefix,
			"BROKER_SECRETS_KMS_KEY_ARN":       testSecretsKMSKeyARN,
			"BROKER_SIGNIN_ISSUER":             testSignInIssuer,
			"BROKER_SIGNIN_CLIENT_ID":          ciphertest.SignInClientID,
			"BROKER_SIGNIN_CLIENT_SECRET_FILE": secretFile,
			"BROKER_SIGNIN_DOMAIN":             ciphertest.SignInDomain,
			"BROKER_PROFILES_FILE":             profilesFile(t, `{"generation": 1, "profiles": []}`),
		}
		if row.profiles != "" {
			env["BROKER_CANDIDATE_PROFILES_FILE"] = profilesFile(t, row.profiles)
		}
		if row.settings != "" {
			env["BROKER_CANDIDATE_POLICY_SETTINGS_FILE"] = writeTempFile(t, "settings.json", []byte(row.settings))
		}
		active, candidate, unusable, err := readGenerations(func(name string) string { return env[name] })
		if err != nil || active.identity.generation != 1 {
			t.Errorf("%s: readGenerations reads active generation %d, %v; want 1", row.name, active.identity.generation, err)
			continue
		}
		if (unusable != nil) != (row.unusable != "") || unusable != nil && !strings.Contains(unusable.Error(), row.unusable) {
			t.Errorf("%s: the candidate is unusable for %v; want %q named", row.name, unusable, row.unusable)
		}
		serve, hold, err := selectPolicyBundle(headOf(active.identity.at(policyrev.Head{})), active, candidate, unusable)
		var holds int64
		if hold != nil {
			holds = hold.identity.generation
		}
		if err != nil || serve.identity != active.identity || holds != row.holds {
			t.Errorf("%s: under active's head the start serves generation %d and holds %d, %v; want 1 and %d", row.name, serve.identity.generation, holds, err, row.holds)
		}
	}
}

func TestAStartLoadsTheCandidateThatWasActivatedMeanwhile(t *testing.T) {
	t.Parallel()
	refused, unread := errors.New("the head is of another generation"), errors.New("the head could not be read")
	served, activated := new(policy.Current), new(policy.Current)
	for _, row := range []struct {
		name    string
		served  error
		head    policyrev.Head
		headErr error
		want    *policy.Current
	}{
		{"the served policy loads", nil, headAt(2, 2), nil, served},
		{"the head is the candidate's", refused, headAt(2, 2), nil, activated},
		{"the head is neither's", refused, headAt(2, 3), nil, nil},
		{"the head cannot be read", refused, headAt(2, 2), unread, nil},
	} {
		current, err := loadChosen(func() (*policy.Current, error) {
			if row.served != nil {
				return nil, row.served
			}
			return served, nil
		}, bundleAt(2).identity, func() (policyrev.Head, error) { return row.head, row.headErr },
			func() (*policy.Current, error) { return activated, nil })
		if current != row.want || (err == nil) != (row.want != nil) || err != nil && !errors.Is(err, refused) {
			t.Errorf("%s: loadChosen = %p, %v; want %p, and the served policy's own refusal where that is nil", row.name, current, err, row.want)
		}
	}
}

func TestACandidateThatDoesNotLoadIsTriedAgain(t *testing.T) {
	t.Parallel()
	waits, tries := make(chan time.Duration, 3), 0
	prepareCandidate(t.Context(), func(wait time.Duration) error {
		waits <- wait
		if tries++; tries < 3 {
			return errDatabase
		}
		return nil
	}, time.Millisecond)
	for i, want := range []time.Duration{candidateStartWait, policy.PrepareEvery, policy.PrepareEvery} {
		if got := testwait.Receive(t, fmt.Sprintf("load %d of the candidate", i+1), waits); got != want {
			t.Errorf("load %d of the candidate had %s; want %s", i+1, got, want)
		}
	}
}

func entryProfiles(generation int) string {
	block := `"headers": ["Authorization"], "kind": "dpop", "allow": [{"method": "POST", "pathPrefix": "/api/v1/projects/"}]`
	return fmt.Sprintf(`{"generation": %d, "profiles": [
		{"name": "DISPATCH_RESULTS_TOKEN", "proxy": {"hosts": ["results-%d.test"], %s}},
		{"name": "DISPATCH_APPROVE_TOKEN", "proxy": {"hosts": ["approve-%d.test"], %s}}]}`, generation, generation, block, generation, block)
}

func TestTheMintedEntriesAreTheCapturedPolicysOwn(t *testing.T) {
	t.Parallel()
	upstreams, err := config.ParsePrivateUpstreams("results-1.test=https://10.0.0.1:8443 results-2.test=https://10.0.0.2:8443 approve-1.test=https://10.0.0.3:8443 approve-2.test=https://10.0.0.4:8443")
	if err != nil {
		t.Fatal(err)
	}
	profiles := func(generation int) policy.Profiles { return policytest.Profiles(t, entryProfiles(generation)) }
	gens := &generations{
		served: &generation{policyBundle: policyBundle{profiles: profiles(1), upstreams: upstreams[:3]}},
		held:   &generation{policyBundle: policyBundle{profiles: profiles(2), upstreams: upstreams[1:]}},
	}
	if hosts := gens.upstreams(); len(hosts) != len(upstreams) {
		t.Errorf("the two generations' destinations are %v; want each of the four once", hosts)
	}
	results := resultAirlock(config.Config{}, gens, gens.upstreams(), nil)
	approving, approveGrants := approveSettings(gens.upstreams(), "", nil), approveKind(nil, gens.upstreams())
	digests := map[string]bool{}
	for generation := range 2 {
		set := policytest.ProfiledCurrent(t, memory.New(), entryProfiles(generation+1)).Get()
		result, served := results.Entry(set)
		if want := fmt.Sprintf("results-%d.test", generation+1); !served || !slices.Equal(result.Hosts, []string{want}) || result.Digest == "" {
			t.Errorf("under generation %d the results entry is %+v, served %t; want the host %s", generation+1, result, served, want)
		}
		approve, served := approving.Entry(set)
		if want := fmt.Sprintf("approve-%d.test", generation+1); !served || !slices.Equal(approve.Hosts, []string{want}) {
			t.Errorf("under generation %d the approve entry is %+v, served %t; want the host %s", generation+1, approve, served, want)
		}
		if digest, served := approveGrants.Entry(set); !served || digest != approve.Digest {
			t.Errorf("under generation %d an approve grant is checked against %q, served %t; want %q, the digest it was made under", generation+1, digest, served, approve.Digest)
		}
		digests[result.Digest], digests[approve.Digest] = true, true
	}
	if len(digests) != 4 {
		t.Errorf("the two generations' four entries have %d digests; want one each", len(digests))
	}
	for _, set := range []*policy.Set{nil, policytest.ProfiledCurrent(t, memory.New(), `{"generation": 3, "profiles": []}`).Get()} {
		_, result := results.Entry(set)
		_, approve := approving.Entry(set)
		_, grant := approveGrants.Entry(set)
		if result || approve || grant {
			t.Errorf("under a policy with neither entry (nil: %t) the results entry is served %t, the approve entry %t and its grants %t; want none", set == nil, result, approve, grant)
		}
	}
}

// The entry of a converted profile leaves the profiles file, and the policy store's row is then all
// that says it is proxied. So the proxy's port is bound for what the rules at the head hold of either
// generation, whatever its file holds.
func TestTheProxyIsBoundForWhatOnlyThePolicyStoreProxies(t *testing.T) {
	t.Parallel()
	empty := policytest.Profiles(t, `{"generation": 2, "profiles": []}`)
	stored := func(kind string) *generation {
		return &generation{policyBundle: policyBundle{profiles: empty, rules: proxyrules.Rules{Kinds: []proxyrules.Kind{{Name: kind}}}}}
	}
	for _, row := range []struct {
		name string
		gens *generations
		want []string
	}{
		{"no candidate", &generations{served: stored("served-row")}, []string{"kind served-row"}},
		{"a candidate beside it", &generations{served: stored("served-row"), held: stored("held-row")}, []string{"kind served-row", "kind held-row"}},
		{"a store that proxies nothing", &generations{served: &generation{policyBundle: policyBundle{profiles: empty}}}, nil},
	} {
		if got := row.gens.proxied(); !slices.Equal(got, row.want) {
			t.Errorf("%s: the proxy is bound for %q; want %q", row.name, got, row.want)
		}
	}
}

func TestAProcessRecordsWhatAnActivationComparesItBy(t *testing.T) {
	t.Parallel()
	with := func(b policyBundle, digest string) *generation {
		b.cfg = config.Config{AccessDigest: digest}
		return &generation{policyBundle: b}
	}
	next, same := bundleAt(2), bundleAt(2)
	for _, row := range []struct {
		name      string
		head      policyrev.Head
		active    policyBundle
		candidate *policyBundle
		given     policyIdentity
		digest    string
	}{
		{"the candidate is prepared", headAt(4, 1), bundleAt(1), &next, headIdentity(headAt(5, 2)), "held"},
		{"the candidate is activated and not yet applied", headAt(4, 2), bundleAt(1), &next, headIdentity(headAt(5, 2)), "served"},
		{"the apply has made the candidate this process's own", headAt(4, 2), bundleAt(2), &same, policyIdentity{}, "served"},
		{"no candidate", headAt(4, 1), bundleAt(1), nil, policyIdentity{}, "served"},
		{"a policy of its own that waits, beside an older candidate", headAt(4, 1), bundleAt(3), &next, policyIdentity{}, "served"},
	} {
		serve, hold, err := selectPolicyBundle(row.head, row.active, row.candidate, nil)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		g := &generations{served: with(serve, "served"), candidate: asCandidate(row.head, row.active, serve, hold)}
		if hold != nil {
			g.held = with(*hold, "held")
		}
		var got store.PolicyReplica
		g.record(&got)
		want := store.PolicyReplica{AccessDigest: row.digest, CandidateGeneration: row.given.generation,
			CandidateProfileFileDigest: row.given.file, CandidateConfigurationDigest: row.given.configuration}
		if got != want {
			t.Errorf("%s: the process records %+v; want %+v", row.name, got, want)
		}
	}
}

func TestTheCandidateLoadsItsOwnGenerationWhole(t *testing.T) {
	t.Parallel()
	configured := func(prefix, service string) config.Config {
		return config.Config{PolicyConfiguration: policy.Configuration{Prefix: prefix}, ServicesByAccount: map[string]string{"account": service}}
	}
	base := policyLoader(configured("active/", "old"), nil, memory.New(), policytest.Profiles(t, entryProfiles(1)), metrics.New(), nil, secrets.GitHubApp{}, nil, noGateSettings)
	held := &generation{policyBundle: policyBundle{cfg: configured("next/", "new"), profiles: policytest.Profiles(t, entryProfiles(2))},
		opened: secretstore.Opened{Store: memory.New()}}
	view := &wantedGroups{}
	loader := held.loader(base, view)
	if loader.Configuration.Prefix != "next/" || loader.Profiles.Generation() != 2 || loader.Store != held.opened.Store || loader.Groups != view ||
		!maps.Equal(loader.Attribution.ServicesByAccount, held.cfg.ServicesByAccount) || loader.Activation != nil {
		t.Errorf("the candidate's loader is of prefix %q, generation %d and accounts %v; want the candidate's own, its own store and groups, and no activation",
			loader.Configuration.Prefix, loader.Profiles.Generation(), loader.Attribution.ServicesByAccount)
	}
	if base.Configuration.Prefix != "active/" || !maps.Equal(base.Attribution.ServicesByAccount, map[string]string{"account": "old"}) {
		t.Errorf("the served loader is now of prefix %q and accounts %v; want its own", base.Configuration.Prefix, base.Attribution.ServicesByAccount)
	}
	machine := newRequestMachine(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil)
	if machine.ProjectsUnder == nil || machine.Secrets != nil || machine.ServicesByAccount != nil {
		t.Error("the request Machine fixes at its start whether projects are checked, its store or its services; want each read from the captured policy")
	}
}

// Two policies read one store only where every setting of it is the same. The candidate is then prepared
// from what the served policy read of that store, and one of another store must not be.
func TestOnlyACandidateOfTheSameStoreSettingsSharesTheStore(t *testing.T) {
	t.Parallel()
	first := writeTempFile(t, "first.json", []byte(`{"secrets": []}`))
	second := writeTempFile(t, "second.json", []byte(`{"secrets": []}`))
	bundle := func(prefix, secondPrefix, file string) policyBundle {
		settings := map[string]string{"BROKER_MEMORY_SECRETS_FILE": file, secretstore.SecondPrefixVariable: secondPrefix}
		cfg, err := memory.Backend{}.ParseConfig(prefix, func(name string) string { return settings[name] })
		if err != nil {
			t.Fatal(err)
		}
		return policyBundle{cfg: config.Config{Secrets: cfg}}
	}
	served, err := openGeneration(t.Context(), bundle("agent/", "", first), nil, nil)
	if err != nil || served.besideServed {
		t.Fatalf("the served generation = %+v, %v; want it on a store of its own", served, err)
	}
	for _, row := range []struct {
		name      string
		candidate policyBundle
		shares    bool
	}{
		{"the same settings", bundle("agent/", "", first), true},
		{"another store", bundle("agent/", "", second), false},
		{"another namespace of the same store", bundle("next/", "", first), false},
		{"a second namespace beside the first", bundle("agent/", "next/", first), false},
	} {
		held, err := openGeneration(t.Context(), row.candidate, served, nil)
		if err != nil {
			t.Errorf("%s: open the candidate's store: %v", row.name, err)
			continue
		}
		if one := held.opened.Store == served.opened.Store; one != row.shares || held.besideServed != row.shares {
			t.Errorf("%s: the candidate reads the served policy's store: %t, and is prepared from it: %t; want %t for both", row.name, one, held.besideServed, row.shares)
		}
	}
}

type askedProjects struct{ *projectaccess.Client }

func TestOnlyAPolicyThatChecksProjectsAsksDispatch(t *testing.T) {
	t.Parallel()
	under := func(checks bool) *policy.Set {
		loader := policytest.Loader(memory.New())
		loader.Configuration.ProjectChecks = checks
		current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return current.Get()
	}
	checking, unchecking := under(true), under(false)
	client := &askedProjects{}
	enrollments, exchange := &enroll.Service{}, &oauth.ExchangeConfig{}
	machine := newRequestMachine(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil)
	wireProjects(client, enrollments, machine, exchange)
	for _, row := range []struct {
		place string
		holds projectaccess.Access
		rule  func(*policy.Set, projectaccess.Access) projectaccess.Access
	}{
		{"an enrollment", enrollments.Projects, enrollments.ProjectsUnder},
		{"a secret request", machine.Projects, machine.ProjectsUnder},
		{"a token exchange", exchange.Projects, exchange.ProjectsUnder},
	} {
		if row.holds != client || row.rule == nil {
			t.Errorf("%s holds the client %v and a rule: %t; want the broker's one client and a rule", row.place, row.holds, row.rule != nil)
			continue
		}
		if asked := row.rule(checking, client); asked != client {
			t.Errorf("under a policy that checks projects %s asks %v; want the broker's client", row.place, asked)
		}
		if asked := row.rule(unchecking, client); asked != nil {
			t.Errorf("under a policy that checks no project %s asks %v; want nothing asked", row.place, asked)
		}
	}
}

// A process that switched in place asks the Dispatch that its new policy names, as one that started with
// that policy does: the two agree on their access settings, and an activation counts them as alike.
//
// Control: testdata/mutants/cipherd-switched-process-asks-the-old-dispatch.patch.
func TestASwitchedProcessAsksTheDispatchItsNewPolicyNames(t *testing.T) {
	t.Parallel()
	const person = "ada@example.com"
	old := projectaccesstest.NewServer(t, nil, map[string]string{person: "restricted"})
	next := projectaccesstest.NewServer(t, nil, map[string]string{person: "full"})
	at := func(number int64, url string) *generation {
		bundle := bundleAt(number)
		bundle.cfg.ProjectAccessURL = url
		return &generation{policyBundle: bundle}
	}
	for _, row := range []struct {
		name                         string
		served, held                 string
		beforeSwitch, afterTheSwitch string
		clients                      int
	}{
		{"the new policy names another Dispatch", old.URL, next.URL, "restricted", "full", 2},
		{"the new policy names the same", old.URL, old.URL, "restricted", "restricted", 1},
		{"the new policy checks no project", old.URL, "", "restricted", "restricted", 1},
		{"only the new policy checks projects", "", next.URL, "full", "full", 1},
		{"neither checks any", "", "", "", "", 0},
	} {
		gens := &generations{served: at(1, row.served), held: at(2, row.held)}
		var live *policy.Set
		var opened []*projectaccess.Client
		asked := gens.projects(func() *policy.Set { return live }, func(cfg config.Config, first *projectaccess.Client) *projectaccess.Client {
			if len(opened) == 0 && first != nil || len(opened) == 1 && first != opened[0] {
				t.Errorf("%s: client %d is built beside %p; want the one built before it", row.name, len(opened)+1, first)
			}
			server := map[string]*projectaccesstest.Server{old.URL: old, next.URL: next}[cfg.ProjectAccessURL]
			opened = append(opened, projectaccess.New(server.URL, server.Account, nil))
			return opened[len(opened)-1]
		})
		if len(opened) != row.clients || (asked == nil) != (row.clients == 0) {
			t.Errorf("%s: %d clients, and a reader of them: %t; want %d", row.name, len(opened), asked != nil, row.clients)
			continue
		}
		if asked == nil {
			continue
		}
		for _, moment := range []struct {
			when string
			set  *policy.Set
			want string
		}{
			{"before the first policy has loaded", nil, row.beforeSwitch},
			{"before the switch", &policy.Set{Head: headAt(5, 1)}, row.beforeSwitch},
			{"after the switch", &policy.Set{Head: headAt(6, 2)}, row.afterTheSwitch},
		} {
			live = moment.set
			kind, err := asked.MemberKind(t.Context(), person)
			answer, holdErr := asked.Person(t.Context(), person)
			if err != nil || holdErr != nil || kind != moment.want || answer.MemberKind != moment.want {
				t.Errorf("%s, %s: a check reads %q (%v) and the hold's read %q (%v); want %q for both",
					row.name, moment.when, kind, err, answer.MemberKind, holdErr, moment.want)
			}
		}
	}
}

func TestASetIsOfTheGenerationItsHeadNames(t *testing.T) {
	t.Parallel()
	gens := &generations{served: &generation{policyBundle: bundleAt(1)}, held: &generation{policyBundle: bundleAt(2)}}
	for _, row := range []struct {
		name string
		set  *policy.Set
		want *generation
	}{
		{"a set of the served policy", &policy.Set{Head: headAt(5, 1)}, gens.served},
		{"a set of the held policy", &policy.Set{Head: headAt(6, 2)}, gens.held},
		{"a later revision of the held policy", &policy.Set{Head: headAt(7, 2)}, gens.held},
		{"a set of no committed revision", &policy.Set{}, gens.served},
		{"no set", nil, gens.served},
	} {
		if got := gens.of(row.set); got != row.want {
			t.Errorf("%s is of generation %d; want %d", row.name, got.identity.generation, row.want.identity.generation)
		}
	}
}

// An account a setting names is no person's pod. A candidate that newly names one must not refuse
// its person before the switch, and one it stops naming is a person's from the switch on.
func TestAnAccountIsNamedByTheLivePolicysSettingsAlone(t *testing.T) {
	t.Parallel()
	const dropped, added = "system:serviceaccount:engineering:old-daemon", "system:serviceaccount:engineering:new-daemon"
	served, held := bundleAt(1), bundleAt(2)
	served.cfg.ServicesByAccount = map[string]string{dropped: "old-daemon"}
	held.cfg.ServicesByAccount = map[string]string{added: "new-daemon"}
	gens := &generations{served: &generation{policyBundle: served}, held: &generation{policyBundle: held}}
	var live *policy.Set
	named := gens.named(func() *policy.Set { return live })
	for _, row := range []struct {
		when           string
		set            *policy.Set
		names, unnamed string
	}{
		{"before the first policy has loaded", nil, dropped, added},
		{"under the served policy", &policy.Set{Head: headAt(5, 1)}, dropped, added},
		{"after the switch", &policy.Set{Head: headAt(6, 2)}, added, dropped},
	} {
		live = row.set
		if named(row.names) == "" {
			t.Errorf("%s no setting names %s; want the reason the live settings give", row.when, row.names)
		}
		if why := named(row.unnamed); why != "" {
			t.Errorf("%s %s is refused as a person's account: %s; want it a person's", row.when, row.unnamed, why)
		}
	}
}

// A set with no machine map leaves the answer to the identity provider, so a broker whose settings
// list no machine must say so rather than leave the map out.
func TestAGenerationThatListsNoMachineLetsNoneProveAService(t *testing.T) {
	t.Parallel()
	if proved := attribution(config.Config{}).MachineService("example-fleet@example-project.iam.gserviceaccount.com", "example-fleet"); proved != "" {
		t.Errorf("a generation that lists no machine lets one prove %s; want no service", proved)
	}
}

// signedBundle is a generation that binds host, none for "", and signs from own's pair or pool.
func signedBundle(t *testing.T, generation int64, host string, own config.Config) policyBundle {
	t.Helper()
	kinds := ""
	if host != "" {
		kinds = fmt.Sprintf(`"kinds": [{"name": "deel", "hosts": [%q], "headers": ["x-api-key"], "ways": ["swap"]}], `, host)
	}
	b := bundleAt(generation)
	b.cfg, b.profiles = own, policytest.Profiles(t, fmt.Sprintf(`{"generation": %d, %s"profiles": []}`, generation, kinds))
	return b
}

func TestEachGenerationIsSignedForByItsOwnAuthority(t *testing.T) {
	t.Parallel()
	var root, constrained config.Config
	root.AirlockCACertFile, root.AirlockCAKeyFile = airlockCAFiles(t)
	constrained.AirlockCACertFile, constrained.AirlockCAKeyFile, _ = mountedIntermediate(t, []string{"api.deel.com"})
	absent := root
	absent.AirlockCACertFile = "/etc/broker/candidate/absent.pem"

	authorities, _, err := proxyAuthorities(root, signedBundle(t, 1, "api.deel.com", root), signedBundle(t, 2, "next.deel.com", root))
	if err != nil {
		t.Fatal(err)
	}
	if one, two, three := authorities.Ready(1), authorities.Ready(2), authorities.Ready(3); one != nil || two != nil || three == nil {
		t.Errorf("Ready answers %v, %v and %v for generations 1, 2 and 3; want the two that are mounted ready and no other", one, two, three)
	}
	if authorities, _, err := proxyAuthorities(constrained, signedBundle(t, 1, "api.deel.com", constrained), signedBundle(t, 2, "next.deel.com", constrained)); err == nil {
		t.Errorf("a pair that signs for api.deel.com alone gave %v for a candidate of next.deel.com; want it refused, so the start drops the candidate", authorities)
	}
	if _, _, err := proxyAuthorities(root, signedBundle(t, 1, "api.deel.com", root), signedBundle(t, 2, "next.deel.com", absent)); err == nil || !strings.Contains(err.Error(), absent.AirlockCACertFile) {
		t.Errorf("a candidate whose own pair is absent = %v; want a refusal naming %s, not a candidate signed for by the active pair", err, absent.AirlockCACertFile)
	}
	if authorities, _, err := proxyAuthorities(constrained, signedBundle(t, 1, "api.deel.com", constrained)); err != nil || authorities == nil {
		t.Errorf("the constrained pair for the active policy alone = %v, %v; want it to sign", authorities, err)
	}
	if authorities, renew, err := proxyAuthorities(config.Config{}, signedBundle(t, 1, "", config.Config{}), signedBundle(t, 2, "", config.Config{})); err != nil || authorities != nil || renew == nil {
		t.Errorf("two generations that proxy nothing = %v, renewed: %t, %v; want no authority and a renewal that does nothing", authorities, renew != nil, err)
	}
}

// The first certificate sets the root every generation is held to, so a candidate's pool that
// answered first could have the served generation refused.
func TestTheServedGenerationsPoolIsAskedFirst(t *testing.T) {
	t.Parallel()
	const pools = "projects/example-project/locations/us-west1/caPools/"
	for _, row := range []struct {
		serving int64
		pool    string
	}{{1, "one"}, {2, "two"}} {
		asked := make(chan string, 1)
		service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case asked <- r.URL.Path:
			default:
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(service.Close)
		from := func(pool string) config.Config {
			return config.Config{ProxyCAPool: pools + pool, ProxyTestCAURL: service.URL}
		}
		_, renew, err := proxyAuthorities(from("one"), signedBundle(t, 1, "api.deel.com", from("one")), signedBundle(t, 2, "next.deel.com", from("two")))
		if err != nil {
			t.Fatal(err)
		}
		renew(t.Context(), row.serving)
		if path := testwait.Receive(t, "the first request to a pool", asked); !strings.Contains(path, pools+row.pool+"/") {
			t.Errorf("serving generation %d the broker first asked %s; want that generation's own pool, %s", row.serving, path, row.pool)
		}
	}
}

type wantedGroups struct {
	record.Directory
	wanted []string
}

func (g *wantedGroups) Want(names []string) { g.wanted = names }

func TestTheCandidatesLoadsKeepTheServedPolicysGroupsRead(t *testing.T) {
	t.Parallel()
	reader := &wantedGroups{}
	served, held := newGroupViews(reader)
	served.Want([]string{"old", "both"})
	held.Want([]string{"both", "new"})
	for _, group := range []string{"old", "both", "new"} {
		if !slices.Contains(reader.wanted, group) {
			t.Errorf("after the candidate's load the reader reads %q; want %s among them", reader.wanted, group)
		}
	}
	served.Want([]string{"both"})
	if slices.Contains(reader.wanted, "old") {
		t.Errorf("once the served policy dropped it, the reader still reads old: %q", reader.wanted)
	}
}

func TestACandidateLoadThatIsStoppedIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	serving, end := context.WithCancel(t.Context())
	end()
	tries := 0
	prepareCandidate(serving, func(time.Duration) error { tries++; return serving.Err() }, time.Millisecond)
	if tries != 1 {
		t.Errorf("a start that was stopped loaded the candidate %d times; want once", tries)
	}
}
