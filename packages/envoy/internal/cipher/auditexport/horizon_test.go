package auditexport_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachEmptyDiscoveryWritesTheHorizon(t *testing.T) {
	t.Parallel()

	t.Run("active and sealed generations", func(t *testing.T) {
		r := newHorizonRig(t)
		sealed := activeGeneration(t, r.st)
		release(t, r.st, "sealed")
		sealedRow := localRow(t, r.st, "sealed")
		active := rotate(t, r.st)
		release(t, r.st, "active")
		activeRow := localRow(t, r.st, "active")
		r.awaitCandidates(t, active, 1)
		r.drain(t)
		for _, line := range r.horizons(t) {
			if line.Generation == active {
				t.Fatal("the active generation certified its first discovery without an earlier snapshot")
			}
		}
		requireArchivedOnce(t, r.st, r.archive, r.bucket, sealed, sealedRow)
		requireArchivedOnce(t, r.st, r.archive, r.bucket, active, activeRow)

		var previous time.Time
		for round := range 3 {
			r.awaitEligibleSnapshot(t, active)
			r.drain(t)
			lines := r.horizons(t)
			if len(lines) != 2 {
				t.Fatalf("round %d wrote %d horizon lines; want both generations", round, len(lines))
			}
			seen := map[audit.SourceGeneration]bool{}
			for _, line := range lines {
				if seen[line.Generation] {
					t.Fatalf("round %d repeated generation %s", round, line.Generation)
				}
				seen[line.Generation] = true
				switch line.Generation {
				case sealed:
					if !line.Sealed || line.Cursor != sealedRow.Cursor {
						t.Fatalf("sealed horizon: %+v; want the generation's end %s", line, sealedRow.Cursor.Position())
					}
				case active:
					if line.Sealed || line.Cursor != activeRow.Cursor || !line.CompleteThrough.After(previous) {
						t.Fatalf("active horizon: %+v; want cursor %s and progress past %s", line, activeRow.Cursor.Position(), previous)
					}
					previous = line.CompleteThrough
				default:
					t.Fatalf("horizon of an unknown generation: %+v", line)
				}
			}
		}
	})

	t.Run("no earlier snapshot reaches xmin", func(t *testing.T) {
		r := newHorizonRig(t)
		holder := begin(t, r.st)
		if _, err := holder.Exec(t.Context(), `select pg_current_xact_id()`); err != nil {
			t.Fatal(err)
		}
		release(t, r.st, "behind-holder")
		for range 3 {
			r.drain(t)
			if lines := r.horizons(t); len(lines) != 0 {
				t.Fatalf("snapshots above the held xmin wrote horizons: %+v", lines)
			}
		}
	})

	t.Run("stopped generation", func(t *testing.T) {
		r := newHorizonRig(t)
		generation := activeGeneration(t, r.st)
		release(t, r.st, "anchor")
		r.awaitCandidates(t, generation, 1)
		r.drain(t)
		r.awaitEligibleSnapshot(t, generation)
		r.drain(t)
		if lines := r.horizons(t); len(lines) != 1 {
			t.Fatalf("before the stop got %d horizons; want one", len(lines))
		}
		missing := localRow(t, r.st, "anchor").Cursor
		missing.AuditID += 1_000_000
		setCursor(t, r.st, missing)
		for range 2 {
			if err := r.exporter.Drain(t.Context()); !errors.Is(err, store.ErrAuditExportAnchorMissing) {
				t.Fatalf("the stopped generation answered %v; want ErrAuditExportAnchorMissing", err)
			}
			if lines := r.horizons(t); len(lines) != 0 {
				t.Fatalf("the stopped generation wrote horizons: %+v", lines)
			}
		}
	})

	t.Run("busy generation", func(t *testing.T) {
		r := newHorizonRig(t)
		generation := activeGeneration(t, r.st)
		r.drain(t)
		if lines := r.horizons(t); len(lines) != 0 {
			t.Fatal("the first discovery wrote a horizon")
		}
		beforeRows := r.now(t)
		var rows []store.AuditExportCandidate
		var previousRoundStart, previousRoundEnd time.Time
		for round := range 4 {
			name := fmt.Sprintf("busy-%d", round)
			release(t, r.st, name)
			rows = append(rows, localRow(t, r.st, name))
			r.awaitCandidates(t, generation, 1)
			start := r.now(t)
			r.drain(t)
			end := r.now(t)
			lines := r.horizons(t)
			if len(lines) != 1 {
				t.Fatalf("busy round %d wrote %d horizon lines; want one after its confirmed short batch", round, len(lines))
			}
			line := lines[0]
			if line.Generation != generation || line.Sealed || line.Cursor != rows[round].Cursor {
				t.Fatalf("busy round %d horizon: %+v; want cursor %s", round, line, rows[round].Cursor.Position())
			}
			if round > 0 && (!line.CompleteThrough.After(beforeRows) || line.CompleteThrough.Before(previousRoundStart) || line.CompleteThrough.After(previousRoundEnd)) {
				t.Fatalf("busy round %d complete_through %s; want its newest earlier discovery in [%s, %s], past %s", round, line.CompleteThrough, previousRoundStart, previousRoundEnd, beforeRows)
			}
			previousRoundStart, previousRoundEnd = start, end
		}
		requireArchivedOnce(t, r.st, r.archive, r.bucket, generation, rows...)
	})

	t.Run("held transaction", func(t *testing.T) {
		r := newHorizonRig(t)
		generation := activeGeneration(t, r.st)
		r.drain(t)
		_ = r.horizons(t)
		holder := begin(t, r.st)
		if _, err := holder.Exec(t.Context(), `select pg_current_xact_id()`); err != nil {
			t.Fatal(err)
		}
		grant := r.commitJudgedGrant(t)
		committedBy := r.now(t)
		for round := range 3 {
			r.drain(t)
			rows, _ := archived(t, r.archive, r.bucket, generation)
			if len(rows) != 0 {
				t.Fatalf("held round %d archived %d rows above xmin", round, len(rows))
			}
			for _, line := range r.horizons(t) {
				if line.CompleteThrough.After(committedBy) {
					t.Fatalf("held round %d certified complete_through %s after the unexported judged grant committed by %s", round, line.CompleteThrough.Format(time.RFC3339Nano), committedBy.Format(time.RFC3339Nano))
				}
			}
		}
		if err := holder.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the archived judged grant and a later horizon", func() bool {
			r.drain(t)
			rows, _ := archived(t, r.archive, r.bucket, generation)
			archivedGrant := false
			for _, row := range rows {
				archivedGrant = archivedGrant || row.Cursor() == grant.Cursor
			}
			passed := false
			for _, line := range r.horizons(t) {
				if line.CompleteThrough.After(committedBy) {
					if !archivedGrant {
						t.Fatalf("complete_through %s passed the judged grant's commit %s before its row reached the archive", line.CompleteThrough, committedBy)
					}
					passed = true
				}
			}
			return archivedGrant && passed
		})
	})

	t.Run("unconfirmed batch", func(t *testing.T) {
		r := newHorizonRig(t)
		generation := activeGeneration(t, r.st)
		r.drain(t)
		_ = r.horizons(t)
		release(t, r.st, "refused-upload")
		r.awaitCandidates(t, generation, 1)
		r.bucket.Grant("storage.objects.get")
		if err := r.exporter.Drain(t.Context()); err == nil {
			t.Fatal("the bucket's write refusal answered no error")
		}
		if lines := r.horizons(t); len(lines) != 0 {
			t.Fatalf("the unconfirmed batch wrote horizons: %+v", lines)
		}
	})
}

type horizonRig struct {
	st       *store.Store
	pool     *pgxpool.Pool
	archive  *auditexport.Archive
	bucket   *gcstest.GCS
	exporter *auditexport.Exporter
	log      bytes.Buffer
}

func newHorizonRig(t *testing.T) *horizonRig {
	t.Helper()
	r := &horizonRig{}
	r.st, r.pool = exportDB(t)
	r.archive, r.bucket = newArchive(t)
	var err error
	r.exporter, err = auditexport.NewExporter(auditexport.ExporterConfig{
		Pool: r.pool, Archive: r.archive, Rows: storeRows(r.st), Runs: storeRuns(r.st),
		Log: slog.New(slog.NewJSONHandler(&r.log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *horizonRig) drain(t *testing.T) {
	t.Helper()
	if err := r.exporter.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (r *horizonRig) now(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	if err := r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at.UTC()
}

func (r *horizonRig) awaitCandidates(t *testing.T, generation audit.SourceGeneration, want int) {
	t.Helper()
	testwait.Eventually(t, "the committed rows below xmin", func() bool {
		found, err := store.DiscoverAuditExport(t.Context(), r.pool, generation, auditexport.MaxIndexRows, nil)
		return err == nil && len(found.Candidates) == want
	})
}

// awaitEligibleSnapshot waits until the previous drain's discovery can set a horizon.
// A later snapshot's xmax bounds that drain's xmax from above. Transactions in other
// databases can hold xmin back, so wait until xmin covers that observed bound.
func (r *horizonRig) awaitEligibleSnapshot(t *testing.T, generation audit.SourceGeneration) {
	t.Helper()
	observed, err := store.DiscoverAuditExport(t.Context(), r.pool, generation, auditexport.MaxIndexRows, nil)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, fmt.Sprintf("xmin to reach the observed xmax %d", observed.Xmax), func() (uint64, bool) {
		found, err := store.DiscoverAuditExport(t.Context(), r.pool, generation, auditexport.MaxIndexRows, nil)
		if err != nil {
			t.Fatal(err)
		}
		return found.Xmin, found.Xmin >= observed.Xmax
	})
}

// horizons wraps the actual slog JSON in Cloud Logging's entry envelope, without changing any
// evidence attribute, and reads it through the production evidence decoder. Every line must have
// exactly the five HorizonLine attributes, in their forms, and the generation row's created_at.
func (r *horizonRig) horizons(t *testing.T) []audit.HorizonLine {
	t.Helper()
	defer r.log.Reset()
	type logEntry struct {
		Timestamp json.RawMessage            `json:"timestamp"`
		Payload   map[string]json.RawMessage `json:"jsonPayload"`
	}
	var entries []logEntry
	decoder := json.NewDecoder(bytes.NewReader(r.log.Bytes()))
	for {
		var payload map[string]json.RawMessage
		if err := decoder.Decode(&payload); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("decode emitted JSON log: %v", err)
		}
		var message, level string
		if err := json.Unmarshal(payload[slog.MessageKey], &message); err != nil {
			t.Fatal(err)
		}
		if message != audit.HorizonMessage {
			continue
		}
		if err := json.Unmarshal(payload[slog.LevelKey], &level); err != nil {
			t.Fatal(err)
		}
		if level != "INFO" || len(payload) != 8 {
			t.Fatalf("horizon has level %q and %d attributes; want INFO and exactly five evidence attributes beside slog's three", level, len(payload))
		}
		payload["message"] = payload[slog.MessageKey]
		delete(payload, slog.MessageKey)
		entries = append(entries, logEntry{Timestamp: payload[slog.TimeKey], Payload: payload})
	}
	if len(entries) == 0 {
		return nil
	}
	encoded, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	var lines []audit.HorizonLine
	if err := audit.ReadEvidenceEntries(bytes.NewReader(encoded), func(entry audit.EvidenceEntry) error {
		if entry.Line != audit.LineHorizon || entry.Horizon == nil {
			t.Fatalf("the emitted horizon decoded as %+v", entry)
		}
		line := *entry.Horizon
		var created time.Time
		if err := r.pool.QueryRow(t.Context(), `select created_at from audit_generations where id = $1`, uuid.UUID(line.Generation)).Scan(&created); err != nil {
			t.Fatal(err)
		}
		if !line.CreatedAt.Equal(created) || line.CompleteThrough.IsZero() || line.CompleteThrough.After(entry.Time) {
			t.Fatalf("horizon %+v at %s; want the generation row's created_at %s and a nonzero complete_through no later than its log", line, entry.Time, created)
		}
		if cursor, _ := committed(t, r.st, line.Generation); line.Cursor != cursor {
			t.Fatalf("horizon cursor %s differs from confirmed cursor %s", line.Cursor.Position(), cursor.Position())
		}
		lines = append(lines, line)
		return nil
	}); err != nil {
		t.Fatalf("emitted horizons must decode as audit.HorizonLine with zero form errors: %v", err)
	}
	return lines
}

func (r *horizonRig) commitJudgedGrant(t *testing.T) store.AuditExportCandidate {
	t.Helper()
	ctx := t.Context()
	tx := begin(t, r.st)
	credential, enrollment := uuid.NewString(), uuid.NewString()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`insert into launcher_credentials (id, host, key_thumbprint, public_jwk, expires_at) values ($1, 'devbox', $2, '{}', now() + interval '1 hour')`, []any{credential, uuid.NewString()}},
		{`insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at) values ($1, 'session', 'horizon-test', 'tp', $2, now() + interval '1 hour')`, []any{enrollment, credential}},
		{`insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds) values ($1, $2, 'within ACME-1', 'granted', 'v1', 3600)`, []any{copyRequest, enrollment}},
		{`insert into grants (id, request_id, enrollment_id, approver, expires_at) values ($1, $2, $3, 'judge:acme-model-1', now() + interval '1 hour')`, []any{copyGrant, copyRequest, enrollment}},
	} {
		if _, err := tx.Exec(ctx, statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	evidence := copyGrantEvidence()
	if err := store.AppendAudit(ctx, tx,
		audit.RequestJudged{EnrollmentID: enrollment, RequestID: copyRequest, GrantID: copyGrant, Actor: "judge:acme-model-1",
			Judged: audit.Judged{Model: evidence.Model, Reason: "within ACME-1", Applied: audit.AppliedTrue, Verdict: "granted"}},
		audit.RequestDecided{Kind: audit.KindRequestGranted, EnrollmentID: enrollment, RequestID: copyRequest, GrantID: copyGrant, Actor: "judge:acme-model-1",
			Detail: audit.RequestDecisionDetail{JudgeEvidence: &evidence, PolicyRevision: evidence.Policy.Revision, ScopeDigest: evidence.ScopeDigest}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	row := store.AuditExportCandidate{Cursor: audit.Cursor{Generation: activeGeneration(t, r.st), Phase: audit.CursorXact}}
	var xact string
	if err := r.pool.QueryRow(ctx, `select id, xact_id::text, at from audit where kind = 'request.granted' and grant_id = $1`, copyGrant).Scan(&row.Cursor.AuditID, &xact, &row.At); err != nil {
		t.Fatal(err)
	}
	var err error
	row.Cursor.XactID, err = strconv.ParseUint(xact, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return row
}
