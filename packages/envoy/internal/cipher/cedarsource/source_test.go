package cedarsource

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// sourceOwner is the person every App fixture of this file is owned by.
const sourceOwner = "ada@example.com"

// conversionSource is a Source over secrets, deploying file, with the evidence and gate a
// conversion needs: a database that records no decision and no live grant, and a gate that finds
// no difference, so the conversion turns on the inputs the test sets and nothing else. It answers
// the Source and the raw listing set a load hands Convert, read through the same configuration.
func conversionSource(t *testing.T, secrets *memory.Store, file string, owners func() (map[string]string, error)) (*Source, *policy.Set) {
	t.Helper()
	loader := policytest.Loader(secrets)
	if file != "" {
		loader.Profiles = policytest.Profiles(t, file)
	}
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatalf("read the secret listing: %v", err)
	}
	return &Source{
		DB:            storetest.Open(t).Pool,
		Secrets:       secrets,
		Configuration: loader.Configuration,
		Profiles:      loader.Profiles,
		Owners:        owners,
		Evidence:      func(context.Context) (Evidence, error) { return Evidence{}, nil },
		Gate: func(context.Context, policygate.Inputs, bool) (policygate.Report, error) {
			return policygate.Report{}, nil
		},
	}, raw
}

// convertingFile is a profiles file that serves each of apps by a profile of its own name and names
// them all in policy_store, and with none the file of a deployment that states it has no App.
func convertingFile(apps ...string) string {
	profiles := make([]string, len(apps))
	for i, app := range apps {
		profiles[i] = policytest.AppProfile(app)
	}
	return policytest.PolicyStore(policytest.ProfilesFile(profiles...), apps...)
}

// TestEveryConversionNeedsTheOwnerTable: a conversion asks for the approved owner table once, and is
// refused, naming the setting, where it cannot be read, for a deployment that states it has no App
// as for one that moves an App. The control is the first of the two with a table that names nobody:
// it converts, moves no credential, and has run the comparison, which was told that the population
// is empty because it was shown to be.
func TestEveryConversionNeedsTheOwnerTable(t *testing.T) {
	t.Parallel()
	unavailable := errors.New("BROKER_POLICY_GATE_OWNERS table unavailable: set the path to the approved owner table")
	plain := func() *memory.Store {
		return memory.New(policytest.Secret("KEY", sourceOwner, policy.TierAgent, "value"))
	}
	for _, c := range []struct {
		what   string
		stored *memory.Store
		file   string
	}{
		{"no GitHub App", plain(), convertingFile()},
		{"one GitHub App", activationSecrets(), convertingFile(activationApp)},
	} {
		calls := 0
		source, raw := conversionSource(t, c.stored, c.file, func() (map[string]string, error) {
			calls++
			return nil, unavailable
		})
		change, err := source.Convert(t.Context(), raw)
		if !errors.Is(err, unavailable) || !errors.Is(err, ErrConversionRefused) || change != nil {
			t.Errorf("Convert of a deployment with %s and no owner table = %+v, %v; want a refusal that names the setting", c.what, change, err)
		}
		if calls != 1 {
			t.Errorf("Convert of a deployment with %s read the owner table %d times; want once", c.what, calls)
		}
	}

	source, raw, gated := activationSource(t, plain(), convertingFile(), map[string]string{}, Evidence{}, policygate.Report{})
	change, err := source.Convert(t.Context(), raw)
	if err != nil || change == nil || len(change.Put.Credentials) != 0 {
		t.Fatalf("the control, a deployment with no App and a table that names nobody, = %+v, %v; want a conversion that moves nothing", change, err)
	}
	if len(*gated) != 1 || !(*gated)[0].NoApps {
		t.Fatalf("the control ran the comparison %d times; want once, over a population shown to be empty", len(*gated))
	}
}

// TestSourceConvertSuppliesAppIDs: Source.Convert is the broker boundary that supplies the App ids,
// so each App reaches the converter with the id its own validated stored value names. The control
// is a Convert that leaves AppIDs empty, under which cedarconvert.Convert fails naming a credential
// it has no validated id for, so an id this boundary did not supply could never pass unnoticed. An
// App whose value gives none is refused before that (TestConvertRefusesEachFault).
func TestSourceConvertSuppliesAppIDs(t *testing.T) {
	t.Parallel()
	const first, second = "FIRST_APP", "SECOND_APP"
	secrets := memory.New(
		policytest.TypeSecret(first, sourceOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
		policytest.TypeSecret(second, sourceOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
	)
	source, raw, gated := activationSource(t, secrets, convertingFile(first, second),
		map[string]string{first: sourceOwner, second: sourceOwner}, Evidence{}, policygate.Report{})
	change, err := source.Convert(t.Context(), raw)
	if err != nil || change == nil || len(*gated) != 1 {
		t.Fatalf("Convert = %+v, %v, with the gate run %d times; want the conversion of both Apps", change, err, len(*gated))
	}
	inputs := (*gated)[0].Inputs
	for _, app := range []string{first, second} {
		if inputs.AppIDs[app] != "123456" {
			t.Errorf("the conversion read %s's App id as %q; want the id its validated stored value names", app, inputs.AppIDs[app])
		}
	}
	inputs.AppIDs = nil
	if _, err := cedarconvert.Convert(inputs); err == nil || !strings.Contains(err.Error(), first) {
		t.Fatalf("the control, the same conversion with no App ids, = %v; want a refusal naming %s", err, first)
	}
}

// restartApp is the one GitHub App a restarting broker serves, through a profile of its own name.
const restartApp = "GITHUB_APP_ADA"

// brokerLoader is one broker process's inputs over st: a loader built from nothing but them, and
// the real Source over that database, wired as the boot wires it — Policies for the rows and
// Converted for the policy store's own conversion record, which is what tells a revision whose
// conversion moved nothing from a revision before any conversion.
func brokerLoader(t *testing.T, st *store.Store, secrets *memory.Store, file string) (policy.Loader, *Source) {
	t.Helper()
	loader := policytest.Bind(policytest.Loader(secrets), st)
	loader.Profiles = policytest.Profiles(t, file)
	source := &Source{
		DB: st.Pool, Secrets: secrets, Configuration: loader.Configuration, Profiles: loader.Profiles,
		Owners: func() (map[string]string, error) {
			owners := map[string]string{}
			for _, app := range loader.Profiles.ConvertedApps() {
				owners[app] = sourceOwner
			}
			return owners, nil
		},
		Evidence: func(context.Context) (Evidence, error) { return Evidence{}, nil },
		Gate: func(context.Context, policygate.Inputs, bool) (policygate.Report, error) {
			return policygate.Report{}, nil
		},
	}
	loader.Policies, loader.Converted = source, source.Converted
	return loader, source
}

// brokerOn is one broker process over st: brokerLoader's inputs and a policy.Current of its own.
// Each call constructs the loader and the Current anew, so a second call is a restarted process
// and not a reread of the first.
func brokerOn(t *testing.T, st *store.Store, secrets *memory.Store, file string) *policy.Current {
	t.Helper()
	loader, _ := brokerLoader(t, st, secrets, file)
	current, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("the broker's load: %v", err)
	}
	return current
}

// revisionCount is how many revisions the store holds, which a restart that commits nothing
// leaves where it found it.
func revisionCount(t *testing.T, st *store.Store) int {
	t.Helper()
	var revisions int
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from policy_revisions`).Scan(&revisions); err != nil {
		t.Fatalf("count the revisions: %v", err)
	}
	return revisions
}

// TestARestartLoadsTheSameRevision: a process constructed again over the same database, on inputs
// nothing has changed, publishes the revision the conversion committed, converts nothing and
// commits no second revision — and serves the converted profile from the rows that commit wrote.
//
// Everything here is the production path: the real cedarsource.Source over st.Pool, so the
// restart's rows come back through store.ReadPolicyRows, its scan and the JSONB round trip, and a
// freshly built loader and policy.Current, so the restart is a new process and not a reread of
// the first. Admits takes its equal-digest branch, the generation and the profiles file being
// unchanged, which is what makes a second commit wrong rather than merely unnecessary.
//
// The converting load is the positive the restart is weighed against: its revision and its
// snapshot's own revision are read first, so a build that committed nothing fails there, and a
// build that commits on every start fails the count below.
func TestARestartLoadsTheSameRevision(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	secrets := memory.New(policytest.TypeSecret(restartApp, sourceOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	file := convertingFile(restartApp)
	first := brokerOn(t, st, secrets, file)
	committed := first.Get().Head.Revision
	if committed == 0 {
		t.Fatal("the converting load committed no revision")
	}
	if _, served := first.Get().Secrets[restartApp]; !served {
		t.Fatalf("the converting load serves %s to nobody; its profile row carries the credential's own name", restartApp)
	}
	// The rows are built before the commit assigns their revision, so without the restamp the
	// snapshot names a revision that never existed.
	if got := first.Get().Policies().Revision(); got != committed {
		t.Fatalf("the converting load serves the rows of revision %d and published revision %d", got, committed)
	}
	revisions := revisionCount(t, st)
	again := brokerOn(t, st, secrets, file)
	if got := again.Get().Head.Revision; got != committed {
		t.Fatalf("the restart published revision %d; want the committed %d, since nothing it reads has changed", got, committed)
	}
	if now := revisionCount(t, st); now != revisions {
		t.Errorf("the restart left %d revisions and the converting load left %d; a restart on unchanged inputs commits none", now, revisions)
	}
	if _, served := again.Get().Secrets[restartApp]; !served {
		t.Fatalf("the restart serves %s to nobody; it must read the rows the conversion committed back out of the store", restartApp)
	}
	if got := again.Get().Policies().Revision(); got != committed {
		t.Errorf("the restart serves the rows of revision %d; want %d, the revision it publishes", got, committed)
	}
}

// conversionRecorded reports whether the policy store holds this deployment's conversion record,
// read from the table itself rather than through the Source that writes it.
func conversionRecorded(t *testing.T, st *store.Store) bool {
	t.Helper()
	var recorded bool
	if err := st.Pool.QueryRow(t.Context(), `select exists(select 1 from policy_conversions where name=$1)`, ConversionName).Scan(&recorded); err != nil {
		t.Fatalf("read the conversion record: %v", err)
	}
	return recorded
}

// heldRows is what the committed revision holds, read back through the Source a broker reads it
// with.
func heldRows(t *testing.T, st *store.Store, revision int64) policyrev.Rows {
	t.Helper()
	held, err := (&Source{DB: st.Pool}).At(t.Context(), revision)
	if err != nil {
		t.Fatalf("read the rows at revision %d: %v", revision, err)
	}
	return held.Rows()
}

// TestAppCreatedAfterAnEmptyConversionIsRefused: a deployment whose profiles file states that it has
// no GitHub App commits a conversion that moves no credential. An App created after it has no
// credential row, so it is refused credential-not-in-policy-store until its owner writes one, though
// the profiles file of a later generation, with no policy_store, holds a profile the rules before
// the conversion would serve it by.
//
// It turns on the one durable fact that separates the two states, the policy_conversions record,
// which decides also once an owner's change has taken every row out. The control is that load with a
// record that says no: it is refused, since nothing else about this head tells the two apart.
//
// It preserves genuine non-App behaviour: KEY, a plain secret, is served throughout.
func TestAppCreatedAfterAnEmptyConversionIsRefused(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	secrets := memory.New(policytest.Secret("KEY", sourceOwner, policy.TierAgent, "value"))
	empty := brokerOn(t, st, secrets, convertingFile())
	if !conversionRecorded(t, st) {
		t.Fatal("a deployment whose file states it has no App recorded no conversion, and the rest of this test rests on it")
	}
	// What that conversion wrote holds a withheld name back and gives nothing away, which is
	// what this case is about: it is read by its effect, since the rows it leaves are the
	// converter's to choose (policytest.WithheldUseHolds).
	policytest.WithheldUseHolds(t, heldRows(t, st, empty.Get().Head.Revision), restartApp, sourceOwner,
		policy.Requester{Person: true, Operator: sourceOwner})
	if _, served := empty.Get().Secrets["KEY"]; !served {
		t.Fatal("KEY is served to nobody after the empty conversion; a name that is no GitHub App is untouched by any of this")
	}
	secrets.Put(policytest.TypeSecret(restartApp, sourceOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	later := strings.Replace(policytest.ProfilesFile(policytest.AppProfile(restartApp)), "{", `{"generation": 1, `, 1)
	after := brokerOn(t, st, secrets, later)
	if _, served := after.Get().Secrets[restartApp]; served {
		t.Errorf("%s is served after being created past an empty conversion; it has no credential row, so it is refused until its owner writes one", restartApp)
	}
	// A name the profiles file served as a profile is refused under its profile key rather than
	// its store id, so the refusal is looked for by what it says, not by where it is filed.
	var refusal policy.Refusal
	for _, held := range after.Get().Refused {
		if held.Reason == policy.ReasonCredentialNotInPolicyStore && strings.Contains(held.Detail, restartApp) {
			refusal = held
		}
	}
	if refusal.Reason == "" {
		t.Errorf("no refusal of %s says %s; its refusals are %+v", restartApp, policy.ReasonCredentialNotInPolicyStore, after.Get().Refused)
	}
	if _, served := after.Get().Secrets["KEY"]; !served {
		t.Error("KEY stopped being served once a GitHub App was created; nothing here reaches a name that is no GitHub App")
	}
	policytest.RemoveEveryPolicyRow(t.Context(), t, st, after, &Source{DB: st.Pool})
	emptied, err := store.ReadPolicyHead(t.Context(), st.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if left := heldRows(t, st, emptied.Revision); len(left.Credentials)+len(left.Profiles)+len(left.Policies) != 0 {
		t.Fatalf("the removal left %+v; the record alone can only be shown to decide where no row is left", left)
	}
	if _, served := brokerOn(t, st, secrets, later).Get().Secrets[restartApp]; served {
		t.Errorf("%s is served once the converted store holds no row; the record still says that it converted", restartApp)
	}
	loader, _ := brokerLoader(t, st, secrets, later)
	loader.Converted = func(context.Context) (bool, error) { return false, nil }
	if _, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, nil); !errors.Is(err, policy.ErrHeadConversionUnrecorded) {
		t.Fatalf("the control, the same load with a record that says no, = %v; want it refused: only the record tells this head from one before any conversion", err)
	}
}

// activationSource is a Source over secrets whose gate hook records what it was handed and
// answers report, and whose Evidence answers what the database is said to hold. The owner table
// is owners. It answers the Source and the raw listing set a load hands Convert.
func activationSource(t *testing.T, secrets *memory.Store, file string, owners map[string]string,
	evidence Evidence, report policygate.Report,
) (*Source, *policy.Set, *[]policygate.Inputs) {
	t.Helper()
	loader := policytest.Loader(secrets)
	if file != "" {
		loader.Profiles = policytest.Profiles(t, file)
	}
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatalf("read the secret listing: %v", err)
	}
	var gated []policygate.Inputs
	return &Source{
		DB: storetest.Open(t).Pool, Secrets: secrets, Configuration: loader.Configuration, Profiles: loader.Profiles,
		Owners:   func() (map[string]string, error) { return owners, nil },
		Evidence: func(context.Context) (Evidence, error) { return evidence, nil },
		Gate: func(_ context.Context, in policygate.Inputs, controls bool) (policygate.Report, error) {
			if !controls {
				t.Error("the conversion ran its comparison without the controls, which then shows nothing")
			}
			gated = append(gated, in)
			return report, nil
		},
	}, raw, &gated
}

// activationApp is the one GitHub App an activation test converts, owned by a person.
const activationApp = "GITHUB_APP_WIDGETS"

func activationSecrets() *memory.Store {
	return memory.New(policytest.TypeSecret(activationApp, sourceOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
}

// TestFirstLoadOnEmptyDatabaseConverts: the first load of a deployment whose profiles file opts in
// converts on a database that records nothing, and holds that conversion to the whole comparison: it
// runs once, with its controls. That a source it cannot read stops it is the next test's.
func TestFirstLoadOnEmptyDatabaseConverts(t *testing.T) {
	t.Parallel()
	source, raw, gated := activationSource(t, activationSecrets(), convertingFile(activationApp),
		map[string]string{activationApp: sourceOwner}, Evidence{}, policygate.Report{})
	change, err := source.Convert(t.Context(), raw)
	if err != nil || change == nil {
		t.Fatalf("the first load's Convert = %+v, %v; want the conversion of its one App", change, err)
	}
	if len(change.Put.Credentials) != 1 {
		t.Fatalf("the conversion moved %d credentials; want the one stored App", len(change.Put.Credentials))
	}
	if len(*gated) != 1 {
		t.Errorf("the gate ran %d times; want once, on an empty database too", len(*gated))
	}
}

// TestAProfileOfInstallationTokensConverts: a GitHub profile may be cut from a secret that is no
// App, a stored set of installation tokens. The comparison accounts for every GitHub profile that
// gets no row, so the conversion hands it the type of each other listed secret. Without that it
// takes the profile's source for one the listing lacks, and such a deployment never converts.
func TestAProfileOfInstallationTokensConverts(t *testing.T) {
	t.Parallel()
	const tokens = "TOKENS"
	secrets := activationSecrets()
	secrets.Put(policytest.TypeSecret(tokens, sourceOwner, policy.TierAgent, policy.TypeGitHubInstallations, policytest.TypeValue(policy.TypeGitHubInstallations)))
	file := policytest.PolicyStore(policytest.ProfilesFile(policytest.AppProfile(activationApp),
		`{"name":"TOKENS_READ","source":"`+tokens+`","github":{"accounts":["acme"],"permissions":{"metadata":"read"}}}`), activationApp)
	source, raw, gated := activationSource(t, secrets, file, map[string]string{activationApp: sourceOwner}, Evidence{}, policygate.Report{})
	if change, err := source.Convert(t.Context(), raw); err != nil || change == nil {
		t.Fatalf("Convert beside a profile of installation tokens = %+v, %v; want the conversion of the one App", change, err)
	}
	want := map[string]string{tokens: policy.TypeGitHubInstallations}
	if len(*gated) != 1 || !maps.Equal((*gated)[0].OtherSources, want) {
		t.Fatalf("the comparison ran %d times and was handed %+v; want once, with the other secrets %v", len(*gated), *gated, want)
	}
}

// TestNoHeadWithGrantsBlocksOnUnknown: a source the comparison could not read stops the conversion,
// on a database that records a live grant and on one that records nothing: a database with no
// decision is no reason to convert past what nobody could read. So does a control the comparison did
// not catch, since it then shows nothing. The load is told which, and nothing is converted.
//
// The control is TestFirstLoadOnEmptyDatabaseConverts, the same conversion with neither.
func TestNoHeadWithGrantsBlocksOnUnknown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what     string
		evidence Evidence
		report   policygate.Report
		says     string
	}{
		{"an unknown source beside a live grant", Evidence{Grants: 1}, policygate.Report{Unknown: []string{"no persons source"}}, "no persons source"},
		{"an unknown source on an empty database", Evidence{}, policygate.Report{Unknown: []string{"no persons source"}}, "no persons source"},
		{"a control not caught", Evidence{}, policygate.Report{Controls: []policygate.ControlResult{{Name: "admit-unseen-outsider"}}}, "admit-unseen-outsider"},
	} {
		source, raw, _ := activationSource(t, activationSecrets(), convertingFile(activationApp),
			map[string]string{activationApp: sourceOwner}, c.evidence, c.report)
		change, err := source.Convert(t.Context(), raw)
		if !errors.Is(err, ErrGateDifference) || !strings.Contains(fmt.Sprint(err), c.says) {
			t.Errorf("Convert with %s = %+v, %v; want ErrGateDifference naming %q", c.what, change, err, c.says)
		}
		if change != nil {
			t.Errorf("Convert with %s answered %+v; a load that fails the gate commits nothing", c.what, change)
		}
	}
}

// TestValueRefusedCredentialConvertsToSameRows: a credential whose value this process refuses
// converts to the rows a process that serves it converts to. The conversion reads the raw listing
// set, before any value refusal, so two brokers of one deployment that disagree about a value
// still write one conversion and give one gate verdict.
//
// Loader.Load never calls CheckValue, so each arm runs a whole Current: a test that only listed
// would compare a deployment with itself. Each arm asserts whether the App is served before its
// rows are read, which is what shows the two differ in the refusal and in nothing else.
func TestValueRefusedCredentialConvertsToSameRows(t *testing.T) {
	t.Parallel()
	file := convertingFile(activationApp)
	rowsOf := func(refuse bool) policyrev.Rows {
		t.Helper()
		st := storetest.Open(t)
		local := activationSecrets()
		loader := policytest.Bind(policytest.Loader(local), st)
		loader.Profiles = policytest.Profiles(t, file)
		source := &Source{
			DB: st.Pool, Secrets: local, Configuration: loader.Configuration, Profiles: loader.Profiles,
			Owners:   func() (map[string]string, error) { return map[string]string{activationApp: sourceOwner}, nil },
			Evidence: func(context.Context) (Evidence, error) { return Evidence{}, nil },
			Gate: func(context.Context, policygate.Inputs, bool) (policygate.Report, error) {
				return policygate.Report{}, nil
			},
		}
		loader.Policies, loader.Converted = source, source.Converted
		if refuse {
			loader.CheckValue = func(_ context.Context, name, _, _ string) error {
				if name == activationApp {
					return fmt.Errorf("%w: the fixture refuses this value", secrets.ErrMintStoredValue)
				}
				return nil
			}
		}
		current, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, nil)
		if err != nil {
			t.Fatalf("the converting load (value refused: %t): %v", refuse, err)
		}
		if _, served := current.Get().Secrets[activationApp]; served == refuse {
			t.Fatalf("with its value refused %t, %s is served %t; the two arms must differ in it, or they compare one deployment with itself", refuse, activationApp, served)
		}
		held, err := source.At(t.Context(), current.Get().Head.Revision)
		if err != nil {
			t.Fatalf("read the committed rows (value refused: %t): %v", refuse, err)
		}
		return held.Rows()
	}
	served, refused := rowsOf(false), rowsOf(true)
	if len(served.Credentials) != 1 {
		t.Fatalf("the conversion committed %d credential rows; want the one App, or two empty conversions compare equal", len(served.Credentials))
	}
	if !reflect.DeepEqual(served, refused) {
		t.Fatalf("a broker that refuses the value committed other rows than one that serves it:\n refused %+v\n served  %+v", refused, served)
	}
}

// TestActivationUsesOwnerTable: a conversion whose approved owner table names none of its
// credentials fails, naming each, and reads no stored value before it does. The App's private key
// is read only to learn its validated App id, which a load that is going to fail has no business
// doing, so the owner table is weighed first (Source.Convert).
//
// The read counter is the memory store's own, and nothing else can move it in the window
// measured: it is read immediately before Convert and immediately after, Loader.Load reads no
// value at all, and this Source is handed the raw set rather than loading one of its own. The
// control is the same conversion with the table naming the credential's own owner, which reads
// the value exactly once and converts — so a counter that could not move would fail there.
func TestActivationUsesOwnerTable(t *testing.T) {
	t.Parallel()
	file := convertingFile(activationApp)
	secrets := activationSecrets()
	source, raw, _ := activationSource(t, secrets, file, map[string]string{}, Evidence{}, policygate.Report{})
	before := secrets.Calls("read")
	change, err := source.Convert(t.Context(), raw)
	if err == nil || change != nil {
		t.Fatalf("Convert with no owner table entry = %+v, %v; want a refusal and no conversion", change, err)
	}
	if want := activationApp + " (missing from the owner table)"; !strings.Contains(err.Error(), want) {
		t.Errorf("the refusal %v does not say %q, of the credential no table entry approves", err, want)
	}
	if read := secrets.Calls("read") - before; read != 0 {
		t.Errorf("the failed activation read %d stored values; the owner table is weighed before any value", read)
	}
	approved := activationSecrets()
	ok, okRaw, _ := activationSource(t, approved, file, map[string]string{activationApp: sourceOwner}, Evidence{}, policygate.Report{})
	was := approved.Calls("read")
	if _, err := ok.Convert(t.Context(), okRaw); err != nil {
		t.Fatalf("the control, the same conversion with the table naming its owner, = %v; want it to convert", err)
	}
	if read := approved.Calls("read") - was; read == 0 {
		t.Fatalf("the control read no stored value; the counter must be able to move, or the zero above proves nothing")
	}
}

// recordingGroups is a GroupReader whose members arrive when its read runs, and which records the
// order of what Convert asked it. With late set, the read brings nothing and the members arrive
// only after the gate has decided, which is the state the conversion must never decide in.
type recordingGroups struct {
	*groupstest.Directory
	mu      sync.Mutex
	order   []string
	late    bool
	group   string
	members []string
}

func (g *recordingGroups) note(step string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.order = append(g.order, step)
}

func (g *recordingGroups) steps() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.order)
}

func (g *recordingGroups) Want(names []string) {
	g.note("want")
	g.Directory.Want(names)
}

func (g *recordingGroups) ReadAll(context.Context) {
	g.note("read")
	if !g.late {
		g.Directory.Set(g.group, g.members...)
	}
}

func (g *recordingGroups) WaitReads(context.Context) { g.note("wait") }

// TestConvertReadsGroupsBeforeDeciding: the conversion wants, reads and waits for every group its
// converted policies name before the gate decides on them. A gate that compared decisions while a
// group was unread would compare them against no members at all, and would record as equivalent a
// conversion that admits nobody the old inputs admitted.
//
// The order is read from the reader itself, and the membership is read at the moment the gate
// runs rather than afterwards, since a read that lands late still looks like a read by the end.
//
// The control is the same conversion whose read brings nothing, its members arriving only after
// the gate: there the gate sees the group unread, which is what this must never do. It runs on
// the same fixture, so a build that never named the group at all fails both halves.
func TestConvertReadsGroupsBeforeDeciding(t *testing.T) {
	t.Parallel()
	const group = "engineering@example.com"
	const member = "ada@example.com"
	owner := record.GroupPrefix + group
	convertWith := func(late bool) (*recordingGroups, bool, bool) {
		t.Helper()
		stored := policytest.TypeSecret(activationApp, owner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		secrets := memory.New(stored)
		loader := policytest.Loader(secrets)
		loader.Profiles = policytest.Profiles(t, convertingFile(activationApp))
		raw, err := loader.Load(t.Context())
		if err != nil {
			t.Fatalf("read the secret listing: %v", err)
		}
		reader := &recordingGroups{Directory: groupstest.New(), late: late, group: group, members: []string{member}}
		var listed, fresh bool
		source := &Source{
			DB: storetest.Open(t).Pool, Secrets: secrets, Configuration: loader.Configuration, Profiles: loader.Profiles,
			Groups:   reader,
			Owners:   func() (map[string]string, error) { return map[string]string{activationApp: owner}, nil },
			Evidence: func(context.Context) (Evidence, error) { return Evidence{}, nil },
			Gate: func(_ context.Context, in policygate.Inputs, _ bool) (policygate.Report, error) {
				reader.note("gate")
				listed, fresh = in.Groups.Membership(group, member)
				return policygate.Report{}, nil
			},
		}
		if _, err := source.Convert(t.Context(), raw); err != nil {
			t.Fatalf("Convert (late read: %t): %v", late, err)
		}
		return reader, listed, fresh
	}
	reader, listed, fresh := convertWith(false)
	if want := []string{"want", "read", "wait", "gate"}; !slices.Equal(reader.steps(), want) {
		t.Fatalf("the conversion asked its group reader %v; want %v, the gate last", reader.steps(), want)
	}
	wants := reader.Wants()
	if len(wants) != 1 || !slices.Contains(wants[0], group) {
		t.Fatalf("the conversion wanted %v; want the one list naming %s, the group its converted policies name", wants, group)
	}
	if !listed || !fresh {
		t.Fatalf("at the moment the gate decided, %s read %s as listed %t, fresh %t; want both, or it compares decisions against no members", group, member, listed, fresh)
	}
	control, controlListed, controlFresh := convertWith(true)
	if !slices.Equal(control.steps(), reader.steps()) {
		t.Fatalf("the control asked its reader %v; want the same order %v, so the two differ only in what the read brought", control.steps(), reader.steps())
	}
	if controlListed || controlFresh {
		t.Fatalf("the control's read brought nothing, yet the gate read %s as listed %t, fresh %t; the test rests on an unread group reading as unread", group, controlListed, controlFresh)
	}
}
