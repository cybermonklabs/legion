package policy_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/cedarboot"
	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarsource"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// attemptFault makes the loader of one attempt fail. It changes that loader alone, so the process that
// serves the deployment meets no fault.
type attemptFault func(t *testing.T, r *revisionRig, loader *policy.Loader)

// failedOptIn is one way a raise that states the conversion fails before it commits.
type failedOptIn struct {
	name  string
	fault attemptFault
	want  error  // the error the attempt wraps, nil where it wraps none of its own
	says  string // what the refusal names
}

// run makes the attempt at raised over mains, the revision the release before this one left, which
// another process serves from file. It requires that the attempt is refused as c says and writes
// nothing, that the serving process goes on answering for the name serves by the old rules, and that the
// same raise with the fault gone converts.
func (c failedOptIn) run(t *testing.T, r *revisionRig, file policy.Profiles, mains policyrev.Head, raised policy.Profiles, serves string) {
	t.Helper()
	serving := storeBroker(t, r, file)
	loader := storeBrokerLoader(t, r, raised)
	c.fault(t, r, &loader)
	_, err := r.raise(loader)
	if err == nil || c.want != nil && !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.says) {
		t.Errorf("the attempt = %v; want %v, naming %q", err, c.want, c.says)
	}
	if head := r.head(); head.Revision != mains.Revision || head.SnapshotDigest != mains.SnapshotDigest {
		t.Errorf("the attempt left revision %d, digest %s, at the head; want the earlier release's revision %d, digest %s", head.Revision, head.SnapshotDigest, mains.Revision, mains.SnapshotDigest)
	}
	if revisions, conversions := policyTables(t, r); revisions != 1 || conversions != 0 || policyRows(t, r) != 0 {
		t.Errorf("the attempt left %d revisions, %d conversions and %d policy rows; want the earlier release's one revision and nothing else", revisions, conversions, policyRows(t, r))
	}
	mustRefresh(t, serving)
	requireOldRulesServe(t, r, "after the attempt", serving, serves)

	converted := storeBroker(t, r, raised)
	if revisions, conversions := policyTables(t, r); revisions != 2 || conversions != 1 {
		t.Errorf("the attempt with the fault gone left %d revisions and %d conversions; want one more revision, and the conversion", revisions, conversions)
	}
	requireConvertedHead(t, r, "with the fault gone", converted.Get(), raised)
}

// sourceOf is the policy store loader reads, whose inputs a fault changes.
func sourceOf(loader *policy.Loader) *cedarsource.Source { return loader.Policies.(*cedarsource.Source) }

// relisted gives the attempt a secret store that lists what change makes of the deployment's listing.
func relisted(change func(t *testing.T, listed []secretstore.Listing) []secretstore.Listing) attemptFault {
	return func(t *testing.T, r *revisionRig, loader *policy.Loader) {
		t.Helper()
		listed, err := r.secrets.List(t.Context(), policytest.Prefix, secretstore.ReadOptions{})
		if err != nil {
			t.Fatalf("list the deployment's secrets: %v", err)
		}
		loader.Store = &policytest.StaleStore{Store: r.secrets, Listed: change(t, listed)}
	}
}

// relistedEntry is relisted with the one entry of name changed.
func relistedEntry(name string, change func(*secretstore.Listing)) attemptFault {
	return relisted(func(t *testing.T, listed []secretstore.Listing) []secretstore.Listing {
		t.Helper()
		i := slices.IndexFunc(listed, func(ls secretstore.Listing) bool { return ls.ID == policytest.ID(name) })
		if i < 0 {
			t.Fatalf("the deployment lists no %s to change", name)
		}
		change(&listed[i])
		return listed
	})
}

// besideApp is relisted with one GitHub App more, called name.
func besideApp(name string) attemptFault {
	return relisted(func(t *testing.T, listed []secretstore.Listing) []secretstore.Listing {
		t.Helper()
		other := memory.New(policytest.TypeSecret(name, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		app, err := other.List(t.Context(), policytest.Prefix, secretstore.ReadOptions{})
		if err != nil || len(app) != 1 {
			t.Fatalf("list the App %s: %d entries, %v", name, len(app), err)
		}
		return append(listed, app...)
	})
}

func emptyListing(*testing.T, []secretstore.Listing) []secretstore.Listing {
	return []secretstore.Listing{}
}

// storedValue is a secret store's reader that answers every read alike.
type storedValue struct {
	value string
	err   error
}

func (v storedValue) Read(context.Context, string, secretstore.ReadOptions) (string, error) {
	return v.value, v.err
}

// compared gives the attempt a comparison that answers report and err.
func compared(report policygate.Report, err error) attemptFault {
	return func(_ *testing.T, _ *revisionRig, loader *policy.Loader) {
		sourceOf(loader).Gate = func(context.Context, policygate.Inputs, bool) (policygate.Report, error) { return report, err }
	}
}

// expected is a comparison that found one expected difference of kind, from before to after.
func expected(kind, before, after string) policygate.Report {
	return policygate.Report{ExpectedDifferences: []policygate.Difference{{Gate: "decisions", Kind: kind, Before: before, After: after}}}
}

// theOwnerTable gives the attempt an owner table that answers table and err.
func theOwnerTable(table map[string]string, err error) attemptFault {
	return func(_ *testing.T, _ *revisionRig, loader *policy.Loader) {
		sourceOf(loader).Owners = func() (map[string]string, error) { return table, err }
	}
}

// namedBy changes what the attempt's own policy store is wired with: a setting, or its secrets' reader.
func namedBy(set func(*cedarsource.Source)) attemptFault {
	return func(_ *testing.T, _ *revisionRig, loader *policy.Loader) { set(sourceOf(loader)) }
}

// leftoverReferences is each setting of the deployment that names secondApp, which no statement of these
// tests names.
func leftoverReferences() []failedOptIn {
	return []failedOptIn{
		{"BROKER_GITHUB_APP_OPERATIONS names another App", namedBy(func(s *cedarsource.Source) {
			s.Legacy.AppOperations = map[string]config.AppOperationBinding{"api": {Source: secondApp}}
		}), cedarsource.ErrConversionRefused, secondApp + ": BROKER_GITHUB_APP_OPERATIONS"},
		{"BROKER_GITHUB_APP_FIELD_SECRETS names another App", namedBy(func(s *cedarsource.Source) {
			s.Legacy.FieldSecrets = []string{secondApp}
		}), cedarsource.ErrConversionRefused, secondApp + ": BROKER_GITHUB_APP_FIELD_SECRETS"},
		{"BROKER_KMS_APP_SECRETS names another App", namedBy(func(s *cedarsource.Source) {
			s.KMSApps = []string{secondApp}
		}), cedarsource.ErrConversionRefused, secondApp + ": BROKER_KMS_APP_SECRETS"},
	}
}

// TestAFailedOptInLeavesNothing: a raise whose statement names the App, and where one thing the
// conversion must show does not hold, starts no process and writes nothing: no revision, no conversion
// and no policy row. Its refusal names what failed. The process that serves the deployment goes on
// serving the revision the release before this one left, by the old rules, and the same raise converts
// once the fault is gone.
//
// Its controls are the source mutants policy-failed-conversion-raises-anyway,
// policy-population-not-compared and policy-references-not-compared.
func TestAFailedOptInLeavesNothing(t *testing.T) {
	t.Parallel()
	const approver = "person by ada@example.com for 1h"
	refile := func(n int64, entries string) attemptFault {
		return func(t *testing.T, r *revisionRig, loader *policy.Loader) {
			t.Helper()
			*loader = storeBrokerLoader(t, r, converting(t, n, entries, convertedApp))
		}
	}
	for _, c := range append([]failedOptIn{
		{"the process reads no policy store", func(_ *testing.T, _ *revisionRig, loader *policy.Loader) {
			loader.Policies, loader.Converted = nil, nil
		}, policy.ErrPolicyStoreUnread, "policy_store"},
		{"the process reads no conversion record", func(_ *testing.T, _ *revisionRig, loader *policy.Loader) {
			loader.Converted = nil
		}, policy.ErrConversionRecordUnwired, "conversion record"},
		{"the statement is added and the generation is not raised", refile(1, appEntries(convertedApp)), policyrev.ErrConfiguration, "generation"},

		{"the listing is the store's last result", func(_ *testing.T, r *revisionRig, loader *policy.Loader) {
			loader.Store = &policytest.StaleStore{Store: r.secrets, Held: true}
		}, policy.ErrConversionListingHeld, "fresh listing"},
		{"the store lists nothing", relisted(emptyListing), cedarsource.ErrConversionRefused, "lists no secret at all"},
		{"a listed secret has no tag", relistedEntry("KEY", func(ls *secretstore.Listing) {
			ls.Tags = nil
		}), cedarsource.ErrConversionRefused, "KEY: the listing does not say what type it is"},
		{"a listed secret is of a type this build does not know", relistedEntry("KEY", func(ls *secretstore.Listing) {
			ls.Tags[policy.TagType] = "github-app-of-a-later-build"
		}), cedarsource.ErrConversionRefused, "KEY: the listing does not say what type it is"},

		{"the store does not list the App", relisted(func(_ *testing.T, listed []secretstore.Listing) []secretstore.Listing {
			return slices.DeleteFunc(listed, func(ls secretstore.Listing) bool { return ls.ID == policytest.ID(convertedApp) })
		}), cedarsource.ErrConversionRefused, convertedApp + ": policy_store names it, and the store lists no such secret"},
		{"the store spells the App otherwise", relistedEntry(convertedApp, func(ls *secretstore.Listing) {
			ls.ID = policytest.Prefix + strings.ReplaceAll(convertedApp, "_", "-")
		}), cedarsource.ErrConversionRefused, convertedApp + ": policy_store names it, and the store lists no such secret"},
		{"the load refuses the App's tags", relistedEntry(convertedApp, func(ls *secretstore.Listing) {
			ls.Tags[policy.TagTier] = "no-such-tier"
		}), cedarsource.ErrConversionRefused, convertedApp + ": the store holds it, and this deployment does not serve it"},
		{"no profile serves the App", refile(2, ""), cedarsource.ErrConversionRefused, convertedApp + ": the store holds it, and this deployment does not serve it"},
		{"the App is no GitHub App", relistedEntry(convertedApp, func(ls *secretstore.Listing) {
			ls.Tags[policy.TagType] = policy.TypeGoogleLogin
		}), cedarsource.ErrConversionRefused, convertedApp + ": policy_store names it, and it is no GitHub App"},
		{"the App's value cannot be read", namedBy(func(s *cedarsource.Source) {
			s.Secrets = storedValue{err: errors.New("the key is not granted")}
		}), cedarsource.ErrConversionRefused, convertedApp + ": its value cannot be read"},
		{"the App's value is no App's", namedBy(func(s *cedarsource.Source) {
			s.Secrets = storedValue{value: "a plain token"}
		}), cedarsource.ErrConversionRefused, convertedApp + ": its value is not a GitHub App credential's"},
		{"the store holds an App the statement does not name", besideApp(secondApp), cedarsource.ErrConversionRefused, secondApp + ": the store holds this GitHub App, and policy_store does not name it"},
		{"a profile is of another App", refile(2, appEntries(convertedApp, secondApp)), cedarsource.ErrConversionRefused, secondApp + ": the profile " + secondApp},

		// The boot answers a missing persons setting where the owner table is asked for (policySource).
		{"no persons source is set", theOwnerTable(nil, config.ErrGatePersonsUnset), cedarsource.ErrConversionRefused, "BROKER_POLICY_GATE_PERSONS"},
		{"the owner table cannot be read", theOwnerTable(nil, errors.New("the owner table is not there")), cedarsource.ErrConversionRefused, "the owner table is not there"},
		{"the owner table names another owner", theOwnerTable(map[string]string{convertedApp: "bob@example.com"}, nil), cedarsource.ErrConversionRefused, convertedApp + " (owner-table-differs)"},
		{"the owner table does not name the App", theOwnerTable(map[string]string{}, nil), cedarsource.ErrConversionRefused, convertedApp + " (missing from the owner table)"},

		{"the comparison finds a difference", compared(policygate.Report{
			Differences: []policygate.Difference{{Gate: "decisions", Before: "automatic", After: "deny"}},
		}, nil), cedarsource.ErrGateDifference, `"automatic" became "deny"`},
		{"the comparison meets a source it cannot read, on a database that records nothing", compared(policygate.Report{
			Unknown: []string{"the repositories of an installation"},
		}, nil), cedarsource.ErrGateDifference, "the repositories of an installation"},
		{"the comparison does not catch one of its controls", compared(policygate.Report{
			Controls: []policygate.ControlResult{{Name: "caught-control", Caught: true}, {Name: "missed-control"}},
		}, nil), cedarsource.ErrGateDifference, "missed-control"},
		{"the comparison does not catch one of its owner controls", compared(policygate.Report{
			OwnerControls: []policygate.OwnerControlResult{{Name: "missed-owner-control"}},
		}, nil), cedarsource.ErrGateDifference, "missed-owner-control"},
		{"the comparison does not finish", compared(policygate.Report{}, errors.New("the comparison ran out of time")), cedarsource.ErrGateDifference, "ran out of time"},
		{"an expected difference lets anybody approve", compared(expected(policygate.SharedApprovalByOwner, approver, "person by anyone for 1h"), nil),
			cedarsource.ErrGateDifference, "not approved"},
		{"an expected difference admits a request that was refused", compared(expected(policygate.InvalidRecordedRequest, "403 invalid-request", "allow a read"), nil),
			cedarsource.ErrGateDifference, "not approved"},
		{"an expected difference is of no known kind", compared(expected("", "person by anyone for 1h", approver), nil),
			cedarsource.ErrGateDifference, "not approved"},

		{"this process could not start on the rows", func(_ *testing.T, _ *revisionRig, loader *policy.Loader) {
			loader.CheckRows = func(policyrev.Rows) error { return errors.New("no proxy is set for a stored kind") }
		}, policy.ErrConversionUnservable, "no proxy is set for a stored kind"},
		{"the store refuses the conversion inside the commit", func(_ *testing.T, _ *revisionRig, loader *policy.Loader) {
			// The store takes a conversion from the broker's own author alone (checkPolicyConversion).
			loader.Policies = &steeredPolicies{PolicySource: loader.Policies,
				convert: &policyrev.PolicyChange{Name: "github-apps", Author: "ada@example.com", Via: "conversion"}}
		}, nil, "broker:conversion author"},
	}, leftoverReferences()...) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, file, mains := unconvertedRig(t)
			c.run(t, r, file, mains, converting(t, mains.ProfileGeneration+1, appEntries(convertedApp), convertedApp), convertedApp)
		})
	}
}

// TestAStatementOfNoAppIsHeldToTheDeployment: a statement that names no App is an answer the deployment
// must show, as any other is. It is refused where the store lists nothing, holds an App or a secret whose
// type it does not say, where anything of the deployment still names one, and where the owner table or
// the comparison fails. Nothing is written, and the same raise converts once the fault is gone.
//
// Its control is the source mutant policy-empty-listing-accepted: a store that lists nothing is taken for
// one that holds no App.
func TestAStatementOfNoAppIsHeldToTheDeployment(t *testing.T) {
	t.Parallel()
	for _, c := range append([]failedOptIn{
		{"the store lists nothing", relisted(emptyListing), cedarsource.ErrConversionRefused, "lists no secret at all"},
		{"a listed secret has no tag", relistedEntry("KEY", func(ls *secretstore.Listing) {
			ls.Tags = nil
		}), cedarsource.ErrConversionRefused, "KEY: the listing does not say what type it is"},
		{"the store holds an App", besideApp(convertedApp), cedarsource.ErrConversionRefused, convertedApp + ": the store holds this GitHub App"},
		{"a profile is of an App", func(t *testing.T, r *revisionRig, loader *policy.Loader) {
			*loader = storeBrokerLoader(t, r, converting(t, 2, appEntries(convertedApp)))
		}, cedarsource.ErrConversionRefused, convertedApp + ": the profile " + convertedApp},
		{"BROKER_GITHUB_APP_REPOSITORIES gives an App repositories", namedBy(func(s *cedarsource.Source) {
			s.Legacy.Repositories = map[string][]string{"acme": {"widgets"}}
		}), cedarsource.ErrConversionRefused, "BROKER_GITHUB_APP_REPOSITORIES"},
		{"the owner table cannot be read", theOwnerTable(nil, errors.New("the owner table is not there")), cedarsource.ErrConversionRefused, "the owner table is not there"},
		{"no persons source is set", theOwnerTable(nil, config.ErrGatePersonsUnset), cedarsource.ErrConversionRefused, "BROKER_POLICY_GATE_PERSONS"},
		{"the comparison does not catch one of its controls", compared(policygate.Report{
			Controls: []policygate.ControlResult{{Name: "missed-control"}},
		}, nil), cedarsource.ErrGateDifference, "missed-control"},
	}, leftoverReferences()...) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, file, mains := mainsRig(t)
			c.run(t, r, file, mains, converting(t, mains.ProfileGeneration+1, ""), "KEY")
		})
	}
}

// TestTheComparisonOfNoAppBringsItsOwnSubjects: a deployment that states it has no App converts on the
// real comparison, each of whose controls plants its fault in an App of the comparison's own. A control
// that has nothing to plant into counts as not caught: the same deployment is refused, naming it, and
// nothing is written where that App has no App-operation permit for two of them to widen.
func TestTheComparisonOfNoAppBringsItsOwnSubjects(t *testing.T) {
	t.Parallel()
	r, _, mains := mainsRig(t)
	raised := converting(t, mains.ProfileGeneration+1, "")
	attempt := func(convert func(cedarconvert.Inputs) (policyrev.PolicyChange, error)) (*policy.Current, policygate.Report, error) {
		loader := storeBrokerLoader(t, r, raised)
		var report policygate.Report
		sourceOf(&loader).Gate = func(ctx context.Context, in policygate.Inputs, controls bool) (policygate.Report, error) {
			in.Convert = convert
			var err error
			report, err = policygate.Run(ctx, in, controls)
			return report, err
		}
		current, err := r.raise(loader)
		return current, report, err
	}
	missed := func(report policygate.Report) []string {
		var names []string
		for _, control := range report.Controls {
			if !control.Caught {
				names = append(names, control.Name)
			}
		}
		for _, control := range report.OwnerControls {
			if !control.Caught {
				names = append(names, control.Name)
			}
		}
		return names
	}

	_, report, err := attempt(func(in cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		change, err := cedarconvert.Convert(in)
		change.Put.Policies = slices.DeleteFunc(change.Put.Policies, func(row policyrev.PolicyRow) bool {
			return strings.Contains(row.Text, `Action::"app-operation"`)
		})
		return change, err
	})
	if want := []string{"widen-repository", "widen-account"}; !slices.Equal(missed(report), want) {
		t.Errorf("with no App-operation permit to widen, the controls not caught are %q; want %q", missed(report), want)
	}
	if !errors.Is(err, cedarsource.ErrGateDifference) || !strings.Contains(err.Error(), "widen-repository; widen-account") {
		t.Errorf("the attempt with two controls that had nothing to plant into = %v; want %v, naming both", err, cedarsource.ErrGateDifference)
	}
	if revisions, conversions := policyTables(t, r); revisions != 1 || conversions != 0 || policyRows(t, r) != 0 {
		t.Errorf("that attempt left %d revisions, %d conversions and %d policy rows; want the earlier release's one revision and nothing else", revisions, conversions, policyRows(t, r))
	}

	current, report, err := attempt(nil)
	if err != nil {
		t.Fatalf("the conversion of a deployment with no App, on the real comparison: %v", err)
	}
	if len(report.Controls) == 0 || len(report.OwnerControls) == 0 || len(missed(report)) != 0 {
		t.Errorf("the comparison ran %d controls and %d owner controls, and did not catch %q; want some of each, all caught", len(report.Controls), len(report.OwnerControls), missed(report))
	}
	for _, control := range report.Controls {
		if !control.Fixture {
			t.Errorf("the control %s says it used an App of the deployment, which has none", control.Name)
		}
	}
	requireConvertedHead(t, r, "after the conversion of no App", current.Get(), raised)
}

// TestARecordOfAnotherAppStopsTheConversion: a live grant or a waiting request of an App keeps the
// deployment from converting without it, though the store lists the App no longer and the new profiles
// file holds no profile of it: the record names it by itself. The refusal says which record it is, also
// where the statement names no App at all. Once the record has ended, the same raise converts.
//
// The records are read from the database as the boot reads them (cedarboot.ReadEvidence). Whether a grant
// is live is read there against the database's clock, so the brokers that make one run at the present
// time.
func TestARecordOfAnotherAppStopsTheConversion(t *testing.T) {
	t.Parallel()
	const (
		endGrants   = `update grants set revoked_at = now(), revoked_by = 'ada@example.com' where revoked_at is null`
		endRequests = `update requests set state = 'cancelled', decided_at = now(), decided_by = 'broker' where state = 'pending'`
	)
	for _, c := range []struct {
		name  string
		moves []string // the Apps the statement names
		tier  string   // the other App's
		state string   // what its owner is answered, which leaves the record
		says  string
		ends  string
	}{
		{"a live grant, beside an App that converts", []string{convertedApp}, policy.TierAgent, "granted", "a live grant of " + secondApp, endGrants},
		{"a waiting request, beside an App that converts", []string{convertedApp}, policy.TierHuman, "pending", "a waiting request for " + secondApp, endRequests},
		{"a live grant, where no App is left", nil, policy.TierAgent, "granted", "a live grant of " + secondApp, endGrants},
		{"a waiting request, where no App is left", nil, policy.TierHuman, "pending", "a waiting request for " + secondApp, endRequests},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, file, mains := mainsRig(t, append(slices.Clone(c.moves), secondApp)...)
			r.clock = clocktest.New(time.Now())
			r.retag(secondApp, policy.TagTier, c.tier)
			if state := askState(t, r, r.machineOf(storeBroker(t, r, file)), "ada@example.com", secondApp); state != c.state {
				t.Fatalf("%s's owner asks for it and is answered %q; want %q, the record this case rests on", secondApp, state, c.state)
			}
			r.secrets.Delete(policytest.ID(secondApp))
			before := r.head()

			raised := converting(t, mains.ProfileGeneration+1, appEntries(c.moves...), c.moves...)
			attempt := func() (*policy.Current, error) {
				loader := storeBrokerLoader(t, r, raised)
				sourceOf(&loader).Evidence = func(ctx context.Context) (cedarsource.Evidence, error) {
					found, err := cedarboot.ReadEvidence(ctx, r.st, config.GateInputs{})
					return found.Gate(), err
				}
				return r.raise(loader)
			}
			if _, err := attempt(); !errors.Is(err, cedarsource.ErrConversionRefused) || !strings.Contains(err.Error(), c.says) {
				t.Errorf("the attempt = %v; want %v, naming %s", err, cedarsource.ErrConversionRefused, c.says)
			}
			if head := r.head(); head.Revision != before.Revision || policyRows(t, r) != 0 {
				t.Errorf("the attempt left revision %d at the head and %d policy rows; want revision %d still, and none", head.Revision, policyRows(t, r), before.Revision)
			}
			if _, conversions := policyTables(t, r); conversions != 0 {
				t.Errorf("the attempt left %d conversions; want none", conversions)
			}

			ended, err := r.st.Pool.Exec(t.Context(), c.ends)
			if err != nil || ended.RowsAffected() != 1 {
				t.Fatalf("end the record: %d rows, %v; want the one", ended.RowsAffected(), err)
			}
			converted, err := attempt()
			if err != nil {
				t.Fatalf("the same raise once the record has ended: %v", err)
			}
			requireConvertedHead(t, r, "once the record has ended", converted.Get(), raised)
		})
	}
}

// TestTheApprovedDifferencesAreCountedApart: the two kinds of decision a conversion may make stricter
// stop nothing, and the line the load writes once it has committed counts each by its own name, so an
// operator reads neither count as the other. It runs alone, since it reads the process's log.
func TestTheApprovedDifferencesAreCountedApart(t *testing.T) {
	r, _, mains := unconvertedRig(t)
	raised := converting(t, mains.ProfileGeneration+1, appEntries(convertedApp), convertedApp)
	loader := storeBrokerLoader(t, r, raised)
	shared := expected(policygate.SharedApprovalByOwner, "person by anyone for 1h", "person by ada@example.com for 1h")
	invalid := expected(policygate.InvalidRecordedRequest, "allow a read", "403 invalid-request")
	compared(policygate.Report{ExpectedDifferences: slices.Concat(shared.ExpectedDifferences, invalid.ExpectedDifferences)}, nil)(t, r, &loader)
	logged := policytest.CaptureLog(t)
	current, err := r.raise(loader)
	if err != nil {
		t.Fatalf("a conversion whose only differences are one of each approved kind: %v", err)
	}
	requireConvertedHead(t, r, "after the conversion", current.Get(), raised)
	var said []string
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, policy.PolicyConversionMessage) {
			said = append(said, line)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], "shared_approval_by_owner=1 ") || !strings.HasSuffix(said[0], "invalid_recorded_request=1") {
		t.Errorf("the load says %q of the conversion; want one line that counts one decision of each kind", said)
	}
}
