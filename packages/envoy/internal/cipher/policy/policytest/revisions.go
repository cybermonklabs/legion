package policytest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Bind configures a loader before its first load: its revisions are st's, and a configuration
// that names no store is the fixture's memory store, under the configuration's prefix. A test of
// another store or other options sets them in the loader's Configuration, which the loader runs
// with and the descriptor covers, as a real boot takes config.Load's.
//
// A fixture policy source with no record reader records no conversion, so its rows alone say
// whether it has converted. A test of the record sets the loader's Converted itself.
func Bind(loader policy.Loader, st *store.Store) policy.Loader {
	loader.Revisions = st
	if loader.Configuration.StoreProvider == "" {
		loader.Configuration.StoreProvider = memory.Name
		loader.Configuration.SourcePrefix = "memory:" + loader.Configuration.Prefix
	}
	if loader.Policies != nil && loader.Converted == nil {
		loader.Converted = func(context.Context) (bool, error) { return false, nil }
	}
	return loader
}

// Bound loads a serving fixture on st's revision head, using the request machine's clock for
// listing starts and pending values as well as its ticker. Nil keeps the real clock. A loader of a
// profile generation above the head's is activated first (ActivateGeneration), since no load
// raises the generation.
func Bound(t testing.TB, loader policy.Loader, st *store.Store, clk clock.Clock) *policy.Current {
	t.Helper()
	if err := ActivateGeneration(t.Context(), loader, st, clk); err != nil {
		t.Fatalf("activate the bound policy's profile generation: %v", err)
	}
	current, err := policy.NewCurrentOn(t.Context(), Bind(loader, st), 24*time.Hour, clk)
	if err != nil {
		t.Fatalf("bound policy: %v", err)
	}
	return current
}

// activationProcess and activationAddress are the process and the address Activate
// records while its activation runs.
const (
	activationProcess = "policytest-activation"
	activationAddress = "https://policytest-activation.example"
)

// ActivateGeneration raises st's head to loader's profile generation, where that is above the
// head's, through the one transaction that may (store.ActivatePolicy): a process that holds
// loader's complete load as its candidate is recorded at an address of its own, and the request
// names that candidate and every address st records. So each process a test has recorded must hold
// the candidate too, or the activation is refused. A database with no head, and a head of loader's
// generation or above, stay as they are, for the next load to commit over or be refused by. It
// leaves no process and no address of its own, and no Current: a policy the test holds publishes
// what it did.
//
// The store holds a candidate's age to the database's clock, and clk may be a fake that stands
// elsewhere, so the activation runs on a listing dated by the database, and the head's validation
// is then dated by clk, which is the clock a fence reads its age on.
//
// It fails nothing itself, for a hook that runs off the test's goroutine.
func ActivateGeneration(ctx context.Context, loader policy.Loader, st *store.Store, clk clock.Clock) error {
	return ActivateLoader(ctx, Bind(loader, st), st, clk)
}

// ActivateLoader is ActivateGeneration of a loader that is bound already and is taken as it stands, for
// a test of what a loader lacks, which Bind would give it. A conversion the activation commits is
// written to the log as the broker's own activation writes it (policy.NoteConversion).
func ActivateLoader(ctx context.Context, loader policy.Loader, st *store.Store, clk clock.Clock) error {
	head, err := st.PolicyIdentity(ctx)
	if err != nil || head.Revision == 0 || loader.Profiles.Generation() <= head.ProfileGeneration {
		return err
	}
	loader.Activation = nil
	holder, err := policy.NewCandidateOn(ctx, loader, clk)
	if err != nil {
		return fmt.Errorf("load the candidate: %w", err)
	}
	candidate, listed, _ := holder.PreparedCandidate()
	receipt, err := Activate(ctx, st, head, candidate, listed)
	if err != nil {
		return err
	}
	policy.NoteConversion(candidate, receipt.Revision)
	_, err = st.Pool.Exec(ctx, `update policy_head set validated_at = $1 where singleton and validated_revision = $2`, listed, receipt.Revision)
	return err
}

// Activate commits candidate, whose generation is above head's, over head through the one
// transaction that may (store.ActivatePolicy), for a test that builds its candidate itself. A
// process that holds candidate is recorded at an address of its own while it runs, and neither is
// left behind. The activation runs on a listing dated by the database's clock, as the head's
// validation then is.
//
// head is the one read before candidate was built, and not one read again for this call. The request
// of a candidate that converts names it as the head the conversion was checked over, so a test that
// moves the head in between is refused (policyrev.ErrCheckedHead), as a deployment is.
func Activate(ctx context.Context, st *store.Store, head policyrev.Head, candidate policyrev.Candidate, listed time.Time) (receipt policyrev.ActivationReceipt, err error) {
	none := policyrev.ActivationReceipt{}
	defer func() {
		ctx := context.WithoutCancel(ctx)
		ended := st.EndPolicyReplica(ctx, activationProcess)
		_, _, retired := st.RetirePolicyAddress(ctx, activationAddress)
		err = errors.Join(err, ended, retired)
	}()
	if _, err := st.RegisterPolicyReplica(ctx, store.PolicyReplica{
		Process: activationProcess, Serves: activationAddress, Serving: true, LiveFor: time.Hour,
		ProfileGeneration: head.ProfileGeneration, ProfileFileDigest: head.ProfileFileDigest,
		ConfigurationDigest: head.ConfigurationDigest, SnapshotDigest: head.SnapshotDigest,
		PreparedGeneration: candidate.ProfileGeneration, PreparedProfileFileDigest: candidate.ProfileFileDigest,
		PreparedConfigurationDigest: candidate.ConfigurationDigest, PreparedSnapshotDigest: candidate.SnapshotDigest, PreparedAt: listed,
	}); err != nil {
		return none, fmt.Errorf("record the process that holds the candidate: %w", err)
	}
	addresses, err := st.PolicyAddresses(ctx)
	if err != nil {
		return none, err
	}
	serves := make([]string, len(addresses))
	for i, address := range addresses {
		serves[i] = address.Serves
	}
	if err := st.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&candidate.Started); err != nil {
		return none, err
	}
	request := ActivationRequest(candidate, serves...)
	if candidate.Conversion != nil {
		request.CheckedHead = head.Checked()
	}
	receipt, _, err = st.ActivatePolicy(ctx, request, candidate)
	return receipt, err
}

// ActivationRequest is the request that activates candidate at addresses, as an apply renders one.
func ActivationRequest(candidate policyrev.Candidate, addresses ...string) policyrev.ActivationRequest {
	generation := strconv.FormatInt(candidate.ProfileGeneration, 10)
	return policyrev.ActivationRequest{
		Version:             policyrev.ActivationRequestVersion,
		ID:                  "activate-" + generation + "-" + candidate.ProfileFileDigest + "-" + candidate.ConfigurationDigest,
		ProfileGeneration:   generation,
		ProfileFileDigest:   candidate.ProfileFileDigest,
		ConfigurationDigest: candidate.ConfigurationDigest,
		Addresses:           addresses,
		Apply:               policyrev.ActivationApply{Repository: "example/deploy", Commit: "0123abcd", WorkflowRun: "1", Attempt: "1"},
	}
}

// BoundCurrent is a bound memory-store policy with no profiles file.
func BoundCurrent(t testing.TB, secrets secretstore.Store, st *store.Store, services ...string) *policy.Current {
	t.Helper()
	return Bound(t, Loader(secrets, services...), st, nil)
}

// BoundProfiled is a bound memory-store policy with the exact file bytes a fixture deploys.
func BoundProfiled(t testing.TB, secrets secretstore.Store, st *store.Store, file string, services ...string) *policy.Current {
	t.Helper()
	loader := Loader(secrets, services...)
	loader.Profiles = Profiles(t, file, services...)
	return Bound(t, loader, st, nil)
}

// BoundMetered wires the broker's four policy metrics: broker_policy_store_reads_total before the
// first committed load (policy.NewStoreReads), broker_policy_revision and
// broker_policy_age_seconds after it (policy.NewPolicyGauges), and broker_unservable_secrets
// beside them (policy.NewUnservableSecrets).
func BoundMetered(t testing.TB, loader policy.Loader, st *store.Store, registry *metrics.Registry, clk clock.Clock) *policy.Current {
	t.Helper()
	loader.StoreReads = policy.NewStoreReads(registry)
	current := Bound(t, loader, st, clk)
	policy.NewPolicyGauges(registry, current)
	policy.NewUnservableSecrets(registry, current)
	return current
}

// Roll deploys file through a new bound Current at the next generation, even for a rollback. It
// activates that generation (Bound), and current, which holds no candidate, stays at its own.
func Roll(t testing.TB, current *policy.Current, secrets secretstore.Store, st *store.Store, file string, services ...string) *policy.Current {
	t.Helper()
	return BoundProfiled(t, secrets, st, NextGeneration(t, current, file), services...)
}

// NextGeneration keeps file's entries at a generation above current's published head, including
// when restoring earlier content. Its bytes are then parsed by the real reader. It activates
// nothing: Bound and ActivateGeneration do.
func NextGeneration(t testing.TB, current *policy.Current, file string) string {
	t.Helper()
	var document map[string]json.RawMessage
	if err := json.Unmarshal([]byte(file), &document); err != nil {
		t.Fatal(err)
	}
	document["generation"] = json.RawMessage(fmt.Sprint(current.Get().Head.ProfileGeneration + 1))
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// CommitThrough runs change, an edit of the store ahead reads, and ahead's full load, which
// commits the revision it makes and so moves st's head past the one every other replica on st
// publishes, and answers that head. It fails nothing itself, for a hook that runs off the test's
// goroutine: a load that commits no new revision is its error.
func CommitThrough(ctx context.Context, st *store.Store, ahead *policy.Current, change func()) (policyrev.Head, error) {
	before, err := store.ReadPolicyIdentity(ctx, st.Pool)
	if err != nil {
		return policyrev.Head{}, err
	}
	change()
	if err := ahead.Refresh(ctx); err != nil {
		return policyrev.Head{}, err
	}
	head, err := store.ReadPolicyIdentity(ctx, st.Pool)
	if err != nil {
		return policyrev.Head{}, err
	}
	if head.Revision <= before.Revision {
		return policyrev.Head{}, errors.New("the other replica's load committed no new revision")
	}
	return head, nil
}
