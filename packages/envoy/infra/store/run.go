package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/internal/restoreverify"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
)

// recoveryPoint is the stores' recovery point: a restore refuses the run it chose when that run's
// earliest cutoff lies more than this before the fault, and nothing overrides the refusal.
const recoveryPoint = time.Hour

// manifestLimit bounds the bytes a restore reads of one listed manifest. A manifest names one
// archive for each store the table marks for backup, a few hundred bytes each; a larger object
// under the prefix is refused rather than held in memory whole.
const manifestLimit = 1 << 20

// RestoreRunOptions choose one complete backup run and say what its restore may replace.
type RestoreRunOptions struct {
	// Bucket holds the run: the manifests listed under ManifestPrefix and every archive the chosen
	// manifest names.
	Bucket string
	// ManifestPrefix is the exact name prefix the restore lists, a backup's <prefix>/manifests/.
	// No other object of Bucket is listed.
	ManifestPrefix string
	// LostAt is the stated time of the fault: the restore takes the newest complete run whose every
	// archive was captured at or before it.
	LostAt time.Time
	// ReplaceEmpty deletes each store first that exists holding no message and no consumer. A store
	// holding either refuses the whole run, with or without it.
	ReplaceEmpty bool
	// PlacementBound is how long each store's restore JetStream refuses to place (code 10005) is
	// sent again (writerhold.RetryPlacement): writerhold.PodRestartLimit when zero.
	PlacementBound time.Duration
}

// RestoredRun is the line a complete-run restore prints last, once every store of its run is
// restored: the run, its manifest's exact name, the stated fault time (lost_at), the run's recovery
// point, its earliest cutoff (a captured_at as the manifest writes it), that point's age at lost_at,
// and each store restored, in the table's order, as its own line (Restored) named it.
type RestoredRun struct {
	Event              string     `json:"event"`
	RunID              string     `json:"run_id"`
	Bucket             string     `json:"bucket"`
	Manifest           string     `json:"manifest"`
	ManifestGeneration string     `json:"manifest_generation"`
	LostAt             string     `json:"lost_at"`
	RecoveryPoint      string     `json:"recovery_point"`
	Age                string     `json:"age"`
	Stores             []Restored `json:"stores"`
}

// RestoreRun restores on nc every store of the newest complete backup run in opts.Bucket whose
// every archive was captured at or before opts.LostAt. It chooses the run (chooseRun) and downloads
// and checks every archive the run names into a scratch directory of its own (stageRun) before
// anything reaches the hub; then it reads every store it restores and restores each in the table's
// order (restoreStores), verifying each restored store's records against its archive as its
// restore returns and printing each store's Restored line once it verified, and last the
// RestoredRun line, which it returns. It is `restore --as rehearsal`, on the connection of the
// rehearsal's synthetic held operator; `restore --as operator` runs the same steps inside a
// store-recovery hold (runHeldRestore), whose postcheck verifies each store again. A failure after
// the hub changed is a *writerhold.Left naming what the restore left (restoreStores).
func RestoreRun(ctx context.Context, nc *nats.Conn, storage *Storage, opts RestoreRunOptions, stdout io.Writer) (_ RestoredRun, err error) {
	scratch, err := os.MkdirTemp("", "envoy-store-restore-")
	if err != nil {
		return RestoredRun{}, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	run, err := stageNewestRun(ctx, storage, opts, scratch)
	if err != nil {
		return RestoredRun{}, err
	}
	restored, _, err := restoreStores(ctx, nc, run, opts.ReplaceEmpty, opts.PlacementBound, stdout)
	if err != nil {
		return RestoredRun{}, err
	}
	line := run.restoredRun(restored)
	if err := printJSON(stdout, line); err != nil {
		return line, &writerhold.Left{What: restoredLeft(restored), Err: err}
	}
	return line, nil
}

// stageNewestRun chooses the run opts names as of now (chooseRun) and stages it in scratch
// (stageRun).
func stageNewestRun(ctx context.Context, storage *Storage, opts RestoreRunOptions, scratch string) (stagedRun, error) {
	chosen, err := chooseRun(ctx, storage, opts, time.Now())
	if err != nil {
		return stagedRun{}, err
	}
	return stageRun(ctx, storage, chosen, scratch)
}

// chosenRun is a complete run a restore may take: its manifest's exact name, the manifest, the
// stated fault time, and the run's recovery point, its earliest cutoff, as parsed and as the
// manifest writes it.
type chosenRun struct {
	manifest ObjectRef
	run      Manifest
	lostAt   time.Time
	earliest time.Time
	cutoff   string
}

// age is how far the run's recovery point lies before the fault.
func (c chosenRun) age() time.Duration { return c.lostAt.Sub(c.earliest) }

// refusal is the error that refuses c, naming its run and its manifest, and then why.
func (c chosenRun) refusal(format string, args ...any) error {
	return fmt.Errorf("refusing the complete run %s, gs://%s/%s#%s: "+format,
		append([]any{c.run.RunID, c.manifest.Bucket, c.manifest.Object, c.manifest.Generation}, args...)...)
}

// chooseRun lists opts.ManifestPrefix in opts.Bucket (Storage.List), reads each listed manifest at
// its listed generation (readManifest), and chooses the newest complete run whose every archive was
// captured at or before opts.LostAt: the one whose recovery point, its earliest cutoff, is latest.
// A run's cutoffs choose it, never its object's generation, its name or when its upload ended, so
// a run with a capture after the fault is never chosen, and archives with no manifest are no run.
// It refuses an opts.LostAt after now, before any request; a listed object that is no manifest
// (readManifest), since it cannot tell that run is not the newest; two runs at the newest recovery
// point; no eligible run; and the chosen run when its recovery point lies more than recoveryPoint
// before opts.LostAt. It never takes an older run in the chosen one's place.
func chooseRun(ctx context.Context, storage *Storage, opts RestoreRunOptions, now time.Time) (chosenRun, error) {
	if !bucketName(opts.Bucket) || opts.ManifestPrefix == "" || opts.LostAt.IsZero() {
		return chosenRun{}, errors.New("a restore requires a bucket, an explicit manifest prefix and a fault time")
	}
	if opts.LostAt.After(now) {
		return chosenRun{}, fmt.Errorf("refusing --lost-at %s: it is later than now, %s, and names no fault that happened", stamp(opts.LostAt), stamp(now))
	}
	where := "gs://" + opts.Bucket + "/" + opts.ManifestPrefix
	listed, err := storage.List(ctx, opts.Bucket, opts.ManifestPrefix)
	if err != nil {
		return chosenRun{}, err
	}
	var chosen chosenRun
	var tied []string
	for _, ref := range listed {
		candidate, latest, err := readManifest(ctx, storage, ref, opts.LostAt)
		if err != nil {
			return chosenRun{}, fmt.Errorf("refusing to choose a run in %s: gs://%s/%s#%s: %w", where, ref.Bucket, ref.Object, ref.Generation, err)
		}
		switch {
		case latest.After(opts.LostAt):
			// A capture after the fault: the run is never chosen.
		case chosen.run.RunID == "" || candidate.earliest.After(chosen.earliest):
			chosen, tied = candidate, nil
		case candidate.earliest.Equal(chosen.earliest):
			tied = append(tied, candidate.manifest.Object)
		}
	}
	switch {
	case chosen.run.RunID == "":
		return chosenRun{}, fmt.Errorf("refusing to restore: no complete run of the %d listed in %s was captured whole at or before --lost-at %s", len(listed), where, stamp(opts.LostAt))
	case len(tied) > 0:
		return chosenRun{}, chosen.refusal("%s share its recovery point %s, so no run is the newest", strings.Join(tied, ", "), chosen.cutoff)
	case chosen.age() > recoveryPoint:
		return chosenRun{}, chosen.refusal("it is the newest complete run captured whole at or before --lost-at %s, and its earliest cutoff %s lies %s before it, past the one-hour recovery point: the one-hour guarantee is broken, and neither an older run nor an override restores in its place",
			stamp(opts.LostAt), chosen.cutoff, chosen.age())
	}
	return chosen, nil
}

// readManifest reads the manifest ref names at its exact generation, at most manifestLimit bytes,
// and decodes it whole: one JSON value holding this schema's fields alone, with ManifestSchema, a
// run id, at least one archive, and each archive's captured_at in RFC 3339. It returns the manifest
// as a run that may be chosen at lostAt, and its latest cutoff. Any other object is an error.
func readManifest(ctx context.Context, storage *Storage, ref ObjectRef, lostAt time.Time) (chosenRun, time.Time, error) {
	raw := boundedBuffer{limit: manifestLimit}
	if err := storage.Download(ctx, ref.Bucket, ref.Object, ref.Generation, &raw); err != nil {
		return chosenRun{}, time.Time{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw.data))
	decoder.DisallowUnknownFields()
	var manifest Manifest
	if err := decoder.Decode(&manifest); err != nil {
		return chosenRun{}, time.Time{}, fmt.Errorf("it is no manifest of %s: %w", ManifestSchema, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return chosenRun{}, time.Time{}, fmt.Errorf("it is no manifest of %s: more follows its JSON value", ManifestSchema)
	}
	switch {
	case manifest.Schema != ManifestSchema:
		return chosenRun{}, time.Time{}, fmt.Errorf("its schema is %q, not %s", manifest.Schema, ManifestSchema)
	case manifest.RunID == "":
		return chosenRun{}, time.Time{}, errors.New("it names no run id")
	case len(manifest.Archives) == 0:
		return chosenRun{}, time.Time{}, errors.New("it names no archive")
	}
	run := chosenRun{manifest: ref, run: manifest, lostAt: lostAt}
	var latest time.Time
	for i, archive := range manifest.Archives {
		captured, err := time.Parse(time.RFC3339Nano, archive.CapturedAt)
		if err != nil {
			return chosenRun{}, time.Time{}, fmt.Errorf("its captured_at of %s: %w", archive.Store, err)
		}
		if i == 0 || captured.Before(run.earliest) {
			run.earliest, run.cutoff = captured, archive.CapturedAt
		}
		if i == 0 || captured.After(latest) {
			latest = captured
		}
	}
	return run, latest, nil
}

// boundedBuffer holds what it is written up to limit bytes in all, and refuses a write past it.
type boundedBuffer struct {
	data  []byte
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(b.data)+len(p) > b.limit {
		return 0, fmt.Errorf("it is larger than %d bytes, more than any manifest", b.limit)
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

// stagedRun is a chosen run whose every archive is downloaded and checked, one for each store the
// table marks for backup, in the table's order.
type stagedRun struct {
	chosenRun
	stores []stagedStore
	// owned is non-nil only for an intent-owned restart. Each store accepts only these live IDs.
	owned map[string][]string
	// preflight IDs belong to targets read empty before the original intent, not restored data.
	preflight map[string][]string
}

// stagedStore is one store of a staged run: its manifest entry and its archive, extracted and
// checked.
type stagedStore struct {
	entry     ManifestArchive
	archive   unpacked
	plannedID string
}

// ref is the archive's exact name.
func (a ManifestArchive) ref() ObjectRef {
	return ObjectRef{Bucket: a.Bucket, Object: a.Object, Generation: a.Generation}
}

// stageRun checks the chosen run's manifest whole, and then downloads and checks each archive it
// names into scratch (stageArchive), all before any hold and any change to the hub. The manifest
// names exactly the stores BackedUpStores names, each once, each archive in the manifest's bucket
// by an object and a decimal generation. A run that fails a check is refused and never replaced by
// an older one: a mixed, partial or corrupt run restores nothing.
func stageRun(ctx context.Context, storage *Storage, run chosenRun, scratch string) (stagedRun, error) {
	rows := declaredStores(ctx)
	stores := backedUpStores(rows)
	entries := make(map[string]ManifestArchive, len(stores))
	for _, entry := range run.run.Archives {
		_, twice := entries[entry.Store]
		switch {
		case !slices.Contains(stores, entry.Store):
			return stagedRun{}, run.refusal("it names %q, which is no store the topology table marks for backup", entry.Store)
		case twice:
			return stagedRun{}, run.refusal("it names %s twice", entry.Store)
		case entry.Bucket != run.manifest.Bucket:
			return stagedRun{}, run.refusal("it names %s's archive in gs://%s, not in the run's bucket %s", entry.Store, entry.Bucket, run.manifest.Bucket)
		case entry.Object == "" || !decimal(entry.Generation):
			return stagedRun{}, run.refusal("it names %s's archive as object %q at generation %q, not an object at its decimal generation", entry.Store, entry.Object, entry.Generation)
		}
		entries[entry.Store] = entry
	}
	var missing []string
	for _, store := range stores {
		if _, ok := entries[store]; !ok {
			missing = append(missing, store)
		}
	}
	if len(missing) > 0 {
		return stagedRun{}, run.refusal("it lacks %s, which the topology table marks for backup: a partial run is never restored", strings.Join(missing, ", "))
	}
	staged := stagedRun{chosenRun: run, stores: make([]stagedStore, 0, len(stores))}
	for _, store := range stores {
		entry := entries[store]
		archive, err := stageArchive(ctx, storage, run.run.RunID, entry, filepath.Join(scratch, store))
		if err != nil {
			return stagedRun{}, run.refusal("its archive of %s, gs://%s/%s#%s: %w", store, entry.Bucket, entry.Object, entry.Generation, err)
		}
		if sourcePairContains(rows, store) {
			if err := checkSourceArchive(ctx, archive); err != nil {
				return stagedRun{}, run.refusal("its archive of %s: %w", store, err)
			}
		}
		staged.stores = append(staged.stores, stagedStore{entry: entry, archive: archive,
			plannedID: newStreamID(archive.request.Config.Metadata[bus.StreamIDMetadataKey])})
	}
	return staged, nil
}

// stageArchive downloads entry's archive at its exact generation into dir, a directory it makes,
// hashing it as it writes (download), and checks it before anything reaches the hub: the whole
// archive hashes to entry's archive_sha256; it extracts into dir/snapshot and passes readArchive's
// checks; and its metadata binds it to the run and to entry by the run id, the store, captured_at
// and last_seq. The downloaded file is removed once extracted, so a staged run holds each snapshot
// once.
func stageArchive(ctx context.Context, storage *Storage, runID string, entry ManifestArchive, dir string) (unpacked, error) {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return unpacked{}, err
	}
	archivePath := filepath.Join(dir, "archive"+archiveSuffix)
	sum, err := download(ctx, storage, entry.ref(), archivePath)
	if err != nil {
		return unpacked{}, err
	}
	if sum != entry.ArchiveSHA256 {
		return unpacked{}, fmt.Errorf("the archive hashes to %s, and the manifest records archive_sha256 %s", sum, entry.ArchiveSHA256)
	}
	snapshot := filepath.Join(dir, "snapshot")
	if err := os.Mkdir(snapshot, 0o700); err != nil {
		return unpacked{}, err
	}
	archive, err := readArchive(archivePath, snapshot)
	if err != nil {
		return unpacked{}, err
	}
	if err := os.Remove(archivePath); err != nil {
		return unpacked{}, err
	}
	meta := archive.meta
	switch {
	case meta.RunID != runID:
		return unpacked{}, fmt.Errorf("its %s names run %q, not the manifest's run %q: a mixed run is never restored", MetadataFile, meta.RunID, runID)
	case meta.Store != entry.Store:
		return unpacked{}, fmt.Errorf("its %s names store %q, not %s", MetadataFile, meta.Store, entry.Store)
	case meta.CapturedAt != entry.CapturedAt:
		return unpacked{}, fmt.Errorf("its %s records captured_at %s, and the manifest %s", MetadataFile, meta.CapturedAt, entry.CapturedAt)
	case meta.LastSeq != entry.LastSeq:
		return unpacked{}, fmt.Errorf("its %s records last_seq %d, and the manifest %d", MetadataFile, meta.LastSeq, entry.LastSeq)
	}
	return archive, nil
}

// preflightInputs reads every target before the intent, naming every refusal before returning.
// Restart readings validate journaled authority only and never record preflight identities from
// a later read. Fresh restore runs record each present empty target's readable identity.
func (r *stagedRun) preflightInputs(ctx context.Context, nc *nats.Conn, replaceEmpty bool, inputs map[string]string) error {
	js, err := nc.JetStream()
	if err != nil {
		return err
	}
	empty := map[string][]string{}
	recorded := map[string]string{}
	var refused []error
	for _, store := range r.stores {
		name := store.entry.Store
		empty[name] = []string{}
		opts := restoreOptions{replaceEmpty: replaceEmpty, restart: r.owned != nil,
			ownedIDs: r.owned[name], preflightIDs: r.preflight[name]}
		info, err := readRestoreTarget(ctx, js, name, opts)
		if err != nil {
			refused = append(refused, err)
			continue
		}
		if r.owned != nil || info == nil || info.State.Msgs != 0 || info.State.Consumers != 0 {
			continue
		}
		id := info.Config.Metadata[bus.StreamIDMetadataKey]
		if id == "" {
			refused = append(refused, fmt.Errorf("refusing to restore %s: the empty target has no readable envoy_stream_id", name))
			continue
		}
		recorded["preflight_empty_stream_id."+name] = id
		empty[name] = []string{id}
	}
	if len(refused) > 0 {
		return errors.Join(refused...)
	}
	if r.owned == nil {
		for k, v := range recorded {
			inputs[k] = v
		}
		r.preflight = empty
	}
	return nil
}

// restoreStores restores every store of run on nc in the table's order. It first reads every store
// it restores (checkTarget): one that exists is refused, unless replaceEmpty finds it holding no
// message and no consumer, and any refusal refuses the whole run, naming each, before the first
// store is cleared or restored. Then it restores each store (restoreUnpacked: the store read again
// and cleared, restored under a new stream id, its placement sent again within placementBound,
// and its records verified against its archive as its restore returns). A store whose restore or
// verification fails stops the run, and no later store is started: after a change the error is a
// *writerhold.Left naming what the run left (stagedRun.stopped). Nothing continues a stopped run;
// it runs again from empty stores. It returns each store's Restored line and its verifier, at the
// same index.
func restoreStores(ctx context.Context, nc *nats.Conn, run stagedRun, replaceEmpty bool, placementBound time.Duration, stdout io.Writer) ([]Restored, []*restoreverify.Verifier, error) {
	js, err := nc.JetStream()
	if err != nil {
		return nil, nil, err
	}
	var refused []error
	for _, store := range run.stores {
		if _, err := checkRestoreTarget(ctx, js, store.entry.Store, restoreOptions{replaceEmpty: replaceEmpty, restart: run.owned != nil, ownedIDs: run.owned[store.entry.Store], preflightIDs: run.preflight[store.entry.Store]}); err != nil {
			refused = append(refused, err)
		}
	}
	if len(refused) > 0 {
		return nil, nil, errors.Join(refused...)
	}
	var cleared []string
	if run.owned != nil {
		// Delete every owned target first, rechecking live ownership immediately before each
		// delete, so all restores then run from empty stores.
		for i, store := range run.stores {
			what, err := clearTarget(ctx, nc, store.entry.Store, restoreOptions{restart: true, ownedIDs: run.owned[store.entry.Store], preflightIDs: run.preflight[store.entry.Store]})
			if err != nil {
				return nil, nil, run.stoppedDelete(err, cleared, i)
			}
			if what != "" {
				cleared = append(cleared, what)
			}
		}
	}
	restored := make([]Restored, 0, len(run.stores))
	verifiers := make([]*restoreverify.Verifier, 0, len(run.stores))
	restoreReplaceEmpty := replaceEmpty && run.owned == nil
	for i, store := range run.stores {
		one, verifier, err := restoreUnpacked(ctx, nc, store.archive, restoreOptions{
			archive: store.entry.ref(), replaceEmpty: restoreReplaceEmpty, placementBound: placementBound,
			plannedID: store.plannedID, preflightIDs: run.preflight[store.entry.Store],
		}, stdout)
		if err != nil {
			return nil, nil, run.stopped(err, cleared, restored, i)
		}
		restored = append(restored, one)
		verifiers = append(verifiers, verifier)
	}
	return restored, verifiers, nil
}

// stoppedDelete accounts for a failure while deleting intent-owned targets before restoring.
func (r stagedRun) stoppedDelete(err error, cleared []string, at int) error {
	store := r.stores[at].entry.Store
	var left []string
	left = append(left, cleared...)
	var partial *writerhold.Left
	if errors.As(err, &partial) {
		left = append(left, partial.What)
	}
	if len(left) == 0 {
		return err
	}
	if partial == nil {
		left = append(left, store+" left as it was by its failed delete")
	}
	var unstarted []string
	for _, later := range r.stores[at+1:] {
		unstarted = append(unstarted, later.entry.Store)
	}
	if len(unstarted) > 0 {
		left = append(left, "not started: "+strings.Join(unstarted, ", "))
	}
	return &writerhold.Left{What: strings.Join(left, "; "), Err: fmt.Errorf("the restore-restart of run %s stopped while deleting %s: %w",
		r.run.RunID, store, err)}
}

// stopped is err, the failed restore of r's store at, with what r's restore left before it stopped,
// as a *writerhold.Left: each store restored and verified before it under its new stream id, what
// the failed store's restore left (a stream it may have made part way under the new stream id it
// planned, or one it restored and could not verify, among it), or that it left that store as it
// was, and each later store, not started. With no store restored and nothing left by the failed
// one, the hub is as it was and err is returned alone.
func (r stagedRun) stopped(err error, cleared []string, restored []Restored, at int) error {
	store := r.stores[at].entry.Store
	var left []string
	left = append(left, cleared...)
	if len(restored) > 0 {
		left = append(left, restoredLeft(restored))
	}
	var partial *writerhold.Left
	if errors.As(err, &partial) {
		left = append(left, partial.What)
	}
	if len(left) == 0 {
		return err
	}
	if partial == nil {
		left = append(left, store+" left as it was by its failed restore")
	}
	var unstarted []string
	for _, later := range r.stores[at+1:] {
		unstarted = append(unstarted, later.entry.Store)
	}
	if len(unstarted) > 0 {
		left = append(left, "not started: "+strings.Join(unstarted, ", "))
	}
	return &writerhold.Left{What: strings.Join(left, "; "), Err: fmt.Errorf("the restore of run %s stopped at %s after %d of its %d stores, and nothing continues it: %w",
		r.run.RunID, store, len(restored), len(r.stores), err)}
}

// restoredLeft names each store of restored under its new stream id.
func restoredLeft(restored []Restored) string {
	parts := make([]string, len(restored))
	for i, one := range restored {
		parts[i] = one.Store + " restored under the new stream id " + one.StreamID
	}
	return strings.Join(parts, "; ")
}

// inputs are a held restore's intent record of r: the stated fault time (lost_at), the run's
// recovery point and its age at lost_at, the chosen manifest's exact name, each store's archive's
// exact name and captured_at, and whether an empty store may be replaced.
func (r stagedRun) inputs(replaceEmpty bool) map[string]string {
	inputs := map[string]string{
		"run_id": r.run.RunID, "bucket": r.manifest.Bucket, "manifest": r.manifest.Object, "manifest_generation": r.manifest.Generation,
		"lost_at": stamp(r.lostAt), "recovery_point": r.cutoff, "age": r.age().String(), "replace_empty": strconv.FormatBool(replaceEmpty),
	}
	for _, store := range r.stores {
		inputs["object."+store.entry.Store] = store.entry.Object
		inputs["generation."+store.entry.Store] = store.entry.Generation
		inputs["captured_at."+store.entry.Store] = store.entry.CapturedAt
		inputs["planned_stream_id."+store.entry.Store] = store.plannedID
	}
	return inputs
}

// changes are a held restore's account of restored, every store of r, each with its verifier at
// the same index of verifiers: each restored, with its archive's state, the state its restore
// answered, and its verifier's Verify, which the postcheck runs again.
func (r stagedRun) changes(restored []Restored, verifiers []*restoreverify.Verifier) map[string]writerhold.Change {
	changes := make(map[string]writerhold.Change, len(restored))
	for i, one := range restored {
		meta := r.stores[i].archive.meta
		changes[one.Store] = writerhold.Change{Kind: writerhold.ChangeRestored,
			Archive:  writerhold.ArchiveState{LastSeq: meta.LastSeq, Messages: meta.Messages},
			Restored: writerhold.ArchiveState{LastSeq: one.LastSeq, Messages: one.Messages},
			Verify:   verifiers[i].Verify}
	}
	return changes
}

// outputs are a held restore's done record of restored, every store of r: the run, and each
// store's previous and new stream id, message count and last sequence.
func (r stagedRun) outputs(restored []Restored) map[string]string {
	outputs := map[string]string{"run_id": r.run.RunID}
	for _, one := range restored {
		outputs["previous_stream_id."+one.Store] = one.PreviousStreamID
		outputs["stream_id."+one.Store] = one.StreamID
		outputs["messages."+one.Store] = strconv.FormatUint(one.Messages, 10)
		outputs["last_seq."+one.Store] = strconv.FormatUint(one.LastSeq, 10)
	}
	return outputs
}

// restoredRun is the RestoredRun line of r's restore, restored every store of it.
func (r stagedRun) restoredRun(restored []Restored) RestoredRun {
	return RestoredRun{Event: RestoreRunEvent, RunID: r.run.RunID, Bucket: r.manifest.Bucket, Manifest: r.manifest.Object,
		ManifestGeneration: r.manifest.Generation, LostAt: stamp(r.lostAt), RecoveryPoint: r.cutoff, Age: r.age().String(), Stores: restored}
}

// stamp is t in UTC as RFC 3339 with its nanoseconds, as a cutoff is written.
func stamp(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}
