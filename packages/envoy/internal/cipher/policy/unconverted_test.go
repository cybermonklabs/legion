package policy_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarsource"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// unconvertedRig is mainsRig with Ada's one GitHub App, convertedApp.
func unconvertedRig(t *testing.T) (*revisionRig, policy.Profiles, policyrev.Head) {
	t.Helper()
	return mainsRig(t, convertedApp)
}

// mainsRig is a deployment that the release before this one serves and nobody has converted: apps,
// which are Ada's GitHub Apps, each with one profile in the profiles file at generation 1, and the
// one revision that release committed for it. It answers that file and that revision.
func mainsRig(t *testing.T, apps ...string) (*revisionRig, policy.Profiles, policyrev.Head) {
	t.Helper()
	r := newRevisionRig(t)
	for _, app := range apps {
		r.secrets.Put(policytest.TypeSecret(app, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	}
	file := generation(t, 1, appEntries(apps...))
	// The listing is read by a load over a database of its own, so r's holds the earlier release's
	// revision alone.
	probe := *r
	probe.st = storetest.Open(t)
	loader := storeBrokerLoader(t, r, file)
	loader.Revisions, loader.Policies, loader.Converted = probe.st, nil, nil
	if _, err := probe.start(loader); err != nil {
		t.Fatalf("read the listing the earlier release's revision is of: %v", err)
	}
	return r, file, policytest.CommitMainHead(t.Context(), t, r.st, probe.head(), loader.Configuration, file)
}

// appEntries is the profiles file's entries for apps, one profile of each App's own name.
func appEntries(apps ...string) string {
	entries := make([]string, len(apps))
	for i, app := range apps {
		entries[i] = policytest.AppProfile(app)
	}
	return strings.Join(entries, ", ")
}

// digestAt is the snapshot digest of head, a revision of file, and the digest of the configuration at
// version that it covers. With no rows it is over the four members the earlier release digests
// (policy/revision.go:144-149 at 7e8390595397): the profiles generation, the file's digest, the
// configuration's and the sources. rows is the digest of the policy store's rows, the member a converted
// revision adds. The members are written out here, since this build's own candidate agrees with itself
// whatever it covers.
func digestAt(t *testing.T, r *revisionRig, head policyrev.Head, file policy.Profiles, version int, rows string) (snapshot, configuration string) {
	t.Helper()
	var recorded struct {
		Sources map[string]any `json:"sources"`
	}
	if err := json.Unmarshal(head.Snapshot, &recorded); err != nil || len(recorded.Sources) == 0 {
		t.Fatalf("revision %d records %d sources (%v); a digest of none proves nothing of the listing", head.Revision, len(recorded.Sources), err)
	}
	_, configuration, err := storeBrokerLoader(t, r, file).Configuration.DescriptorOf(version)
	if err != nil {
		t.Fatalf("the configuration at version %d: %v", version, err)
	}
	members := map[string]any{
		"profile_generation":   strconv.FormatInt(file.Generation(), 10),
		"profile_file_digest":  file.FileDigest(),
		"configuration_digest": configuration,
		"sources":              recorded.Sources,
	}
	if rows != "" {
		members["cedar"] = rows
	}
	if _, snapshot, err = policy.CanonicalDigest(members); err != nil {
		t.Fatalf("digest revision %d: %v", head.Revision, err)
	}
	return snapshot, configuration
}

// policyTables is how many revisions and how many conversions r's store records.
func policyTables(t *testing.T, r *revisionRig) (revisions, conversions int) {
	t.Helper()
	if err := r.st.Pool.QueryRow(t.Context(), `select (select count(*) from policy_revisions), (select count(*) from policy_conversions)`).Scan(&revisions, &conversions); err != nil {
		t.Fatalf("count the policy store's tables: %v", err)
	}
	return revisions, conversions
}

// requireMainsHead requires that the committed head is the revision the release before this one commits
// for file: of its descriptor version, digested over its four members, with no conversion and no policy
// row beside it.
func requireMainsHead(t *testing.T, r *revisionRig, when string, file policy.Profiles) {
	t.Helper()
	head := r.head()
	want, configuration := digestAt(t, r, head, file, policytest.MainDescriptorVersion, "")
	if head.DescriptorVersion != policytest.MainDescriptorVersion || head.ConfigurationDigest != configuration || head.SnapshotDigest != want {
		t.Errorf("%s revision %d is of version %d, configuration %s, digest %s; want the earlier release's version %d, configuration %s, digest %s",
			when, head.Revision, head.DescriptorVersion, head.ConfigurationDigest, head.SnapshotDigest, policytest.MainDescriptorVersion, configuration, want)
	}
	if _, conversions := policyTables(t, r); conversions != 0 || policyRows(t, r) != 0 {
		t.Errorf("%s the store holds %d conversions and %d policy rows; want none", when, conversions, policyRows(t, r))
	}
}

// requireConvertedHead requires that set serves the committed head as a converted one, and that the head
// is of this build's descriptor version and digested with the rows the policy store holds at it.
func requireConvertedHead(t *testing.T, r *revisionRig, when string, set *policy.Set, file policy.Profiles) {
	t.Helper()
	head := r.head()
	if set.Unconverted() || set.Head.Revision != head.Revision {
		t.Errorf("%s the set is of revision %d, unconverted: %t; want the head's revision %d, converted", when, set.Head.Revision, set.Unconverted(), head.Revision)
	}
	rows, err := (&cedarsource.Source{DB: r.st.Pool}).At(t.Context(), head.Revision)
	if err != nil {
		t.Fatalf("read the rows at revision %d: %v", head.Revision, err)
	}
	want, configuration := digestAt(t, r, head, file, policy.DescriptorVersion, rows.Digest())
	if head.DescriptorVersion != policy.DescriptorVersion || head.ConfigurationDigest != configuration || head.SnapshotDigest != want {
		t.Errorf("%s revision %d is of version %d, configuration %s, digest %s; want version %d, configuration %s, digest %s, which covers the policy store's rows",
			when, head.Revision, head.DescriptorVersion, head.ConfigurationDigest, head.SnapshotDigest, policy.DescriptorVersion, configuration, want)
	}
}

// requireOldRulesServe requires that current serves name from the profiles file and the tag rules, to
// its owner ada at once, and that the policy store decides nothing.
func requireOldRulesServe(t *testing.T, r *revisionRig, when string, current *policy.Current, name string) {
	t.Helper()
	set := current.Get()
	if _, served := set.Secrets[name]; !served || !set.Unconverted() || set.CedarDecides(name) {
		t.Errorf("%s the set of revision %d is unconverted: %t, serving %s: %t, by the policy store: %t; want it served from the profiles file",
			when, set.Head.Revision, set.Unconverted(), name, served, set.CedarDecides(name))
	}
	if state := askState(t, r, r.machineOf(current), "ada@example.com", name); state != "granted" {
		t.Errorf("%s the owner of %s asks for it and is answered %q; want granted, as the tag rules answer", when, name, state)
	}
}

// TestAnUnconvertedStoreCommitsUnderMainsDigest: a pod of this build beside pods of the release before
// it commits a change of the listing under the digest they compute for it, by a full reload and by a
// reread of one name. Under any other digest each build would find the other's revision to be no
// revision of its own, and commit over it at every reload.
//
// Its control is the source mutant policy-unconverted-identity-holds-rows: an empty policy store has a
// digest too, and the earlier release's revision has no member for one.
func TestAnUnconvertedStoreCommitsUnderMainsDigest(t *testing.T) {
	t.Parallel()
	r, file, before := unconvertedRig(t)
	current := storeBroker(t, r, file)
	for _, load := range []struct {
		name, owner string
		run         func()
	}{
		{"a reload", "bob@example.com", func() { mustRefresh(t, current) }},
		{"a reread of one name", "carol@example.com", func() { mustReread(t, current, "KEY") }},
	} {
		r.retag("KEY", policy.TagOwner, load.owner)
		load.run()
		head := r.head()
		if head.Revision <= before.Revision {
			t.Fatalf("%s of a retagged secret left the head at revision %d; the digest is of the revision it commits", load.name, head.Revision)
		}
		requireMainsHead(t, r, "after "+load.name, file)
		before = head
	}
}

// TestAnUnraisedLoadServesAnUnconvertedHeadAsItStands: over the revision of the release before this
// one, at the generation it serves, a start of this build and a reload after it serve that very
// revision. They commit nothing and ask for no conversion, and the start alone says in the log why this
// process has not converted.
//
// Its controls are the source mutants policy-unraised-load-converts and
// policy-unraised-identity-is-version-3. It runs alone, since it reads the process's log.
func TestAnUnraisedLoadServesAnUnconvertedHeadAsItStands(t *testing.T) {
	r, file, want := unconvertedRig(t)
	loader := storeBrokerLoader(t, r, file)
	// The source hands this conversion over the first time a load asks for one, so a source that still
	// holds it was not asked.
	source := &steeredPolicies{PolicySource: loader.Policies, convert: &policyrev.PolicyChange{Name: "github-apps", Author: "broker:conversion", Via: "conversion"}}
	loader.Policies = source
	logged := policytest.CaptureLog(t)
	current, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, r.clock)
	if err != nil {
		t.Fatalf("the start over the earlier release's revision: %v", err)
	}
	for _, load := range []struct {
		name string
		run  func()
	}{
		{"the start", func() {}},
		{"a reload", func() { mustRefresh(t, current) }},
	} {
		load.run()
		head := r.head()
		if head.Revision != want.Revision || head.SnapshotDigest != want.SnapshotDigest || head.ConfigurationDigest != want.ConfigurationDigest || head.DescriptorVersion != policytest.MainDescriptorVersion {
			t.Errorf("after %s the head is revision %d, version %d, digest %s; want the earlier release's revision %d, version %d, digest %s",
				load.name, head.Revision, head.DescriptorVersion, head.SnapshotDigest, want.Revision, policytest.MainDescriptorVersion, want.SnapshotDigest)
		}
		if revisions, conversions := policyTables(t, r); revisions != 1 || conversions != 0 {
			t.Errorf("after %s the store records %d revisions and %d conversions; want the earlier release's one revision and no conversion", load.name, revisions, conversions)
		}
		if source.convert == nil {
			t.Errorf("%s asked for the conversion; only a raise to a file that states it asks for it", load.name)
		}
		if set := current.Get(); set.Head.Revision != want.Revision {
			t.Errorf("after %s the set is of revision %d; want the earlier release's revision %d", load.name, set.Head.Revision, want.Revision)
		}
		requireOldRulesServe(t, r, "after "+load.name, current, convertedApp)
		if said := strings.Count(logged.String(), policy.PolicyUnconvertedMessage); said != 1 {
			t.Errorf("after %s the log says %q %d times; want once, at the start", load.name, policy.PolicyUnconvertedMessage, said)
		}
	}
}

// TestARoutineRaiseConvertsNothing: a raise to a profiles file with no policy_store statement commits the
// revision the release before this one commits for that file, and converts nothing, and so does the first
// load of an empty database. The process has none of what a conversion needs: its owner table cannot be
// read, and it reads no recorded decision and runs no comparison. The tag rules go on answering.
//
// Its control is the source mutant policy-raise-converts-without-the-field.
func TestARoutineRaiseConvertsNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		rig  func(*testing.T) (r *revisionRig, next int64)
	}{
		{"over main's revision", func(t *testing.T) (*revisionRig, int64) {
			r, _, mains := unconvertedRig(t)
			return r, mains.ProfileGeneration + 1
		}},
		{"on an empty database", func(t *testing.T) (*revisionRig, int64) {
			r := newRevisionRig(t)
			r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
			return r, 1
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, next := c.rig(t)
			before, _ := policyTables(t, r)
			file := generation(t, next, policytest.AppProfile(convertedApp))
			loader := storeBrokerLoader(t, r, file)
			source := loader.Policies.(*cedarsource.Source)
			source.Owners = func() (map[string]string, error) { return nil, errors.New("no owner table is set") }
			source.Evidence, source.Gate = nil, nil
			current, err := r.raise(loader)
			if err != nil {
				t.Fatalf("the raise to a file with no policy_store statement: %v", err)
			}
			for _, load := range []struct {
				name string
				run  func()
			}{
				{"after the raise", func() {}},
				{"after a reload", func() { mustRefresh(t, current) }},
			} {
				load.run()
				if revisions, _ := policyTables(t, r); revisions != before+1 || r.head().ProfileGeneration != next {
					t.Errorf("%s the store records %d revisions and its head is of generation %d; want %d, and generation %d", load.name, revisions, r.head().ProfileGeneration, before+1, next)
				}
				requireMainsHead(t, r, load.name, file)
				requireOldRulesServe(t, r, load.name, current, convertedApp)
			}
		})
	}
}

// TestAnOptedInRaiseConvertsOnceAtTheNewVersion: a process that raises to a file whose policy_store
// statement names the App converts it with the revision it commits, which is of this build's descriptor
// version and is digested with the rows it wrote. The App's owner and another person are answered by the
// rows as the tag rules answered them. A reload and a second process then serve that revision, and
// convert and commit nothing more.
//
// Its control is the source mutant policy-field-not-read.
func TestAnOptedInRaiseConvertsOnceAtTheNewVersion(t *testing.T) {
	t.Parallel()
	r, file, mains := unconvertedRig(t)
	answers := func(current *policy.Current) map[string]string {
		m := r.machineOf(current)
		states := map[string]string{}
		for _, login := range []string{"ada@example.com", "bob@example.com"} {
			states[login] = askState(t, r, m, login, convertedApp)
		}
		return states
	}
	want := answers(storeBroker(t, r, file))
	if want["ada@example.com"] != "granted" {
		t.Fatalf("before the raise the App's owner is answered %q; the answers after it are weighed against a grant", want["ada@example.com"])
	}
	raised := converting(t, mains.ProfileGeneration+1, policytest.AppProfile(convertedApp), convertedApp)
	first := storeBroker(t, r, raised)
	for _, load := range []struct {
		name string
		run  func() *policy.Current
	}{
		{"after the raise", func() *policy.Current { return first }},
		{"after a reload", func() *policy.Current { mustRefresh(t, first); return first }},
		{"in a second process", func() *policy.Current { return storeBroker(t, r, raised) }},
	} {
		current := load.run()
		set := current.Get()
		if revisions, conversions := policyTables(t, r); revisions != 2 || conversions != 1 {
			t.Fatalf("%s the store records %d revisions and %d conversions; want the earlier release's and the raise's, and one conversion", load.name, revisions, conversions)
		}
		if _, served := set.Secrets[convertedApp]; !served || !set.CedarDecides(convertedApp) {
			t.Fatalf("%s %s is served: %t, by the policy store: %t; want both, or the raise converted nothing", load.name, convertedApp, served, set.CedarDecides(convertedApp))
		}
		requireConvertedHead(t, r, load.name, set, raised)
		if got := answers(current); !maps.Equal(got, want) {
			t.Errorf("%s the App is answered %v; want %v, as before the conversion", load.name, got, want)
		}
	}
}

// TestAConversionTheStoreKeptOtherwiseIsNotActivated: the store reads the rows a conversion left back
// before it commits, and refuses the activation where they are not the ones the candidate's digest
// covers. Here a trigger changes the text of each policy as it is written, in a way that leaves it a
// policy. Nothing is written, the serving process goes on by the old rules, and the same raise converts
// once the trigger is gone.
//
// Its control is the source mutant store-conversion-rows-not-read-back.
func TestAConversionTheStoreKeptOtherwiseIsNotActivated(t *testing.T) {
	t.Parallel()
	r, file, mains := unconvertedRig(t)
	serving := storeBroker(t, r, file)
	if _, err := r.st.Pool.Exec(t.Context(), `create function altered_text() returns trigger language plpgsql as $$ begin new.text := new.text || E'\n'; return new; end $$;
		create trigger altered_text before insert on cedar_policies for each row execute function altered_text()`); err != nil {
		t.Fatalf("have the store keep another text: %v", err)
	}
	raised := converting(t, mains.ProfileGeneration+1, policytest.AppProfile(convertedApp), convertedApp)
	if _, err := r.raise(storeBrokerLoader(t, r, raised)); !errors.Is(err, policyrev.ErrConversionRows) {
		t.Errorf("the activation = %v; want %v", err, policyrev.ErrConversionRows)
	}
	if revisions, conversions := policyTables(t, r); revisions != 1 || conversions != 0 || policyRows(t, r) != 0 {
		t.Errorf("the refused activation left %d revisions, %d conversions and %d policy rows; want the earlier release's one revision and nothing else", revisions, conversions, policyRows(t, r))
	}
	mustRefresh(t, serving)
	requireOldRulesServe(t, r, "after the refused activation", serving, convertedApp)

	if _, err := r.st.Pool.Exec(t.Context(), `drop trigger altered_text on cedar_policies`); err != nil {
		t.Fatal(err)
	}
	requireConvertedHead(t, r, "once the store keeps what it is given", storeBroker(t, r, raised).Get(), raised)
}

// oldAnswers is what a session of the App's owner gets for the App from a process that serves current,
// asked for by its name and with the github_app field, while that process's own settings name both the
// App and its owner for the field, as they did before the conversion.
func oldAnswers(t *testing.T, r *revisionRig, current *policy.Current) [2]string {
	t.Helper()
	const owner = "ada@example.com"
	m := r.machineOf(current)
	m.GitHubAppFieldRequesters, m.GitHubAppFieldSecrets = []string{owner}, []string{convertedApp}
	enrollment, key := ciphertest.InsertSession(t, r.st.Pool, owner)
	request, err := m.CreateNarrowed(t.Context(), ciphertest.Principal(t, m, enrollment), r.signed(m, key, convertedApp), "", requests.GitHubAppNarrowing{Owner: "ada", ReadOnly: true}, "")
	field := request.State
	if err != nil {
		field = "refused: " + err.Error()
	}
	return [2]string{askState(t, r, m, owner, convertedApp), field}
}

// TestTakingTheStatementOutBringsNoOldRuleBack: once the store has converted, a raise to a file without
// the statement converts nothing a second time and brings no old rule back. An owner has taken the App's
// access away in the policy store, while its tags, its entry in the profiles file and the settings of the
// github_app field would each still give it. It stays refused, by its name and with the field, also where
// no row is left and the conversion record alone says that the store has converted.
//
// Its control is the source mutant policy-field-brings-back-the-old-rules. The answers before the
// conversion show that the old rules do give what the rows refuse.
func TestTakingTheStatementOutBringsNoOldRuleBack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		take func(*testing.T, *revisionRig) policyrev.Head
	}{
		{"the App's use permits", removeUsePermits},
		{"every row", removeEveryRow},
	} {
		t.Run("an owner took away "+c.name, func(t *testing.T) {
			t.Parallel()
			r, file, mains := unconvertedRig(t)
			if got, want := oldAnswers(t, r, storeBroker(t, r, file)), [2]string{"granted", "granted"}; got != want {
				t.Fatalf("before the conversion the App is answered %q by its name and with the field; want %q, or the rows below refuse nothing the old rules give", got, want)
			}
			storeBroker(t, r, converting(t, mains.ProfileGeneration+1, policytest.AppProfile(convertedApp), convertedApp))
			c.take(t, r)
			without := generation(t, mains.ProfileGeneration+2, policytest.AppProfile(convertedApp))
			current := storeBroker(t, r, without)
			for _, load := range []struct {
				name string
				run  func()
			}{
				{"after the raise without the statement", func() {}},
				{"after a reload", func() { mustRefresh(t, current) }},
			} {
				load.run()
				requireConvertedHead(t, r, load.name, current.Get(), without)
				if _, conversions := policyTables(t, r); conversions != 1 {
					t.Errorf("%s the store records %d conversions; want the first alone", load.name, conversions)
				}
				for i, answer := range oldAnswers(t, r, current) {
					if answer == "granted" || answer == "pending" {
						t.Errorf("%s the App is answered %q %s; want it refused, as the rows say", load.name, answer, []string{"by its name", "with the github_app field"}[i])
					}
				}
			}
		})
	}
}

// TestAnEmptyConversionCounts: a deployment with no GitHub App converts by stating that it has none. Its
// revision is a converted one while it holds the rows such a conversion writes, also where the conversion
// record is lost, and once every row is gone, when only the record says it. A set of no revision is
// unconverted.
//
// With neither a record nor a row the same head is refused, so the case before it rests on the record. A
// process that is given no reader of the record does not start, since it would answer from the tags
// there.
func TestAnEmptyConversionCounts(t *testing.T) {
	t.Parallel()
	if !(&policy.Set{}).Unconverted() || !policy.NewSet(nil).Unconverted() {
		t.Error("a set of no revision is converted; want it decided by the tag rules")
	}
	r := newRevisionRig(t)
	file := converting(t, 1, "")
	current := storeBroker(t, r, file)
	if _, conversions := policyTables(t, r); conversions != 1 || policyRows(t, r) == 0 {
		t.Fatalf("the first load left %d conversions and %d policy rows; want the one conversion of no App, and the rows it writes", conversions, policyRows(t, r))
	}
	requireConvertedHead(t, r, "after an empty conversion", current.Get(), file)

	start := func(recorded func(context.Context) (bool, error)) (*policy.Current, error) {
		loader := storeBrokerLoader(t, r, file)
		loader.Converted = recorded
		return policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, r.clock)
	}
	lost := func(context.Context) (bool, error) { return false, nil }
	rowsAlone, err := start(lost)
	if err != nil {
		t.Fatalf("a load whose conversion record is lost, over the rows: %v", err)
	}
	requireConvertedHead(t, r, "with rows and no record", rowsAlone.Get(), file)

	policytest.RemoveEveryPolicyRow(t.Context(), t, r.st, current, &cedarsource.Source{DB: r.st.Pool})
	if left := policyRows(t, r); left != 0 {
		t.Fatalf("the removal left %d policy rows; only the record may say that this store converted", left)
	}
	requireConvertedHead(t, r, "with the record and no row", storeBroker(t, r, file).Get(), file)
	if _, err := start(lost); !errors.Is(err, policy.ErrHeadConversionUnrecorded) {
		t.Errorf("a load of the same head with no record and no row = %v; want %v", err, policy.ErrHeadConversionUnrecorded)
	}
	if _, err := start(nil); !errors.Is(err, policy.ErrConversionRecordUnwired) {
		t.Errorf("a process that is given no reader of the conversion record = %v; want %v", err, policy.ErrConversionRecordUnwired)
	}
}
