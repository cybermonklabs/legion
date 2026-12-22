package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const expertPressCloneDSN = "postgres://legion_test@127.0.0.1:5433/dispatch_press_trace?sslmode=disable"

// MeasureExpertPress reads and writes a fresh, private clone of the expert-press seed. It does
// not migrate or reset the database. Run it once per clone, with server timings captured separately.
func MeasureExpertPress(ctx context.Context, out io.Writer, databaseURL, scale, responseDir string, pgServiceConfigured bool) error {
	logf := func(format string, args ...any) {
		fmt.Fprintf(out, format+"\n", args...)
	}
	database, err := openExpertPressClone(ctx, logf, databaseURL, scale, pgServiceConfigured)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	issues, asks, sessionID, err := expertPressSeedSubjects(ctx, logf, database, scale)
	if err != nil {
		return err
	}

	if responseDir != "" {
		responseDir, err = os.MkdirTemp(responseDir, "expert-press-")
		if err != nil {
			return fmt.Errorf("make raw response directory: %w", err)
		}
	}
	return measureExpertPressRoutes(ctx, logf, database, issues, asks, sessionID, responseDir)
}

func measureExpertPressRoutes(ctx context.Context, logf func(string, ...any), database *store.Store, issues, asks []expertPressSeedSubject, sessionID, responseDir string) (err error) {
	handlerPool, err := expertPressPool(ctx, database.Pool)
	if err != nil {
		return fmt.Errorf("open traced route pool: %w", err)
	}
	defer handlerPool.Close()
	sessionPool, err := expertPressPool(ctx, database.Pool)
	if err != nil {
		return fmt.Errorf("open traced session pool: %w", err)
	}
	defer sessionPool.Close()
	traced := &store.Store{Pool: handlerPool}

	signingKey := auth.SingleSigningKey("signing-key")
	sessions := peoplestore.NewPgSessionStore(sessionPool)
	generation, err := sessions.EnsureSession(ctx, expertPressOperatorLogin)
	if err != nil {
		return fmt.Errorf("establish cookie session: %w", err)
	}
	people := peoplestore.NewPgPeopleStore(handlerPool, signingKey, nil)
	for _, email := range []string{expertPressOperatorLogin, "alice", "bob"} {
		if err := people.Record(ctx, email); err != nil {
			return fmt.Errorf("seed person %q: %w", email, err)
		}
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(expertPressOperatorLogin, generation, signingKey, true))
	if err != nil {
		return fmt.Errorf("parse session cookie: %w", err)
	}
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		return err
	}

	rig := expertPressMeasurement{cookie: cookie}
	listener := rig.startListener(sessionID)
	defer listener.Close()
	tokenFile, err := os.CreateTemp("", "expert-press-listener-token-")
	if err != nil {
		return fmt.Errorf("create the loopback listener's stand-in token: %w", err)
	}
	defer os.Remove(tokenFile.Name())
	_, writeErr := tokenFile.WriteString("dispatch-test-account-token\n")
	if err := errors.Join(writeErr, tokenFile.Close()); err != nil {
		return fmt.Errorf("write the loopback listener's stand-in token: %w", err)
	}

	const serverURL = "https://dispatch.example"
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{
		Store: traced, Events: broker, Settle: 24 * time.Hour, Origins: text.ServerOrigins(serverURL, nil, nil),
	})
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if shutdownErr := documents.Shutdown(stopCtx); shutdownErr != nil {
			err = errors.Join(err, fmt.Errorf("shut down document service: %w", shutdownErr))
		}
	}()
	deps, err := NewDeps(DepsInput{
		Store: traced, Identity: identity.CookieIdentity{SigningKey: signingKey, Sessions: sessions},
		AgentTokens: tokens, ServerURL: serverURL, Docs: documents, Events: broker,
		EnvoyURL: listener.URL, EnvoyAccountTokenFile: tokenFile.Name(), ListenerTakeoverWindow: 750 * time.Millisecond,
		GitHubTokenKeys: signingKey, QuestionMapETagKeys: signingKey.Derive(QuestionMapETagKeyInfo),
		AgentPublisher: NewAgentPublishRecorder(),
	})
	if err != nil {
		return fmt.Errorf("create expert-press API dependencies: %w", err)
	}
	mux := http.NewServeMux()
	lifetime, stop := context.WithCancel(ctx)
	background := Register(mux, lifetime, deps)
	defer func() {
		stop()
		background.Wait()
	}()
	rig.handler = mux

	var writes []expertPressCase
	// Take both sets of reads before either set of writes can change an ask or its list.
	for i, label := range []string{"typical", "busy"} {
		issue, ask := issues[i], asks[i]
		logf("subject=%s comment_issue=%s comment_rows=%d ask_issue=%s ask_id=%s ask_reply_rows=%d",
			label, issue.id, issue.rows, ask.issueKey, ask.id, ask.rows)
		reads, subjectWrites := expertPressCases(issue.id, ask.id, ask.option)
		for _, tc := range reads {
			tc.name = label + "-" + tc.name
			response, err := rig.request(ctx, logf, tc, responseDir)
			if err != nil {
				return fmt.Errorf("%s: %w", tc.name, err)
			}
			if err := assertExpertPressRead(logf, tc, response, issue, ask); err != nil {
				return fmt.Errorf("%s: %w", tc.name, err)
			}
		}
		for _, tc := range subjectWrites {
			tc.name = label + "-" + tc.name
			writes = append(writes, tc)
		}
	}
	var failures []error
	for _, tc := range writes {
		if _, err := rig.request(ctx, logf, tc, responseDir); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", tc.name, err))
		}
	}
	if err := rig.send(ctx, logf, database, sessionID, responseDir); err != nil {
		failures = append(failures, fmt.Errorf("%s: %w", expertPressSendName, err))
	}
	return errors.Join(failures...)
}

func openExpertPressClone(ctx context.Context, logf func(string, ...any), dsn, scale string, pgServiceConfigured bool) (_ *store.Store, err error) {
	if dsn == "" {
		return nil, fmt.Errorf("expert-press requires --database-url pointing to a disposable expert-press clone: %s", expertPressCloneDSN)
	}
	// A literal match also refuses userinfo passwords, multiple hosts, query
	// overrides of the host or database, and any sslmode with TLS fallback.
	if dsn != expertPressCloneDSN {
		return nil, fmt.Errorf("--database-url must be exactly %s", expertPressCloneDSN)
	}
	if scale != "0.001" && scale != "1" {
		return nil, fmt.Errorf("--scale must be 0.001 or 1")
	}
	// pgx merges PostgreSQL environment and service-file settings with the URL.
	if pgServiceConfigured {
		return nil, fmt.Errorf("unset PGSERVICE before tracing the private expert-press clone")
	}
	config, err := store.ConnConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("read expert-press connection configuration: %w", err)
	}
	if config.Host != "127.0.0.1" || config.Port != 5433 || config.Database != "dispatch_press_trace" ||
		config.User != "legion_test" || config.TLSConfig != nil || len(config.Fallbacks) != 0 || config.ValidateConnect != nil ||
		len(config.RuntimeParams) != 1 || config.RuntimeParams["jit"] != "off" {
		return nil, fmt.Errorf("effective PostgreSQL configuration must use the private clone without connection fallbacks or extra startup parameters")
	}

	database, err := store.Open(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("open the expert-press clone: %w", err)
	}
	defer func() {
		if err != nil {
			database.Pool.Close()
		}
	}()
	var privateClone bool
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(current_database() = 'dispatch_press_trace'
			and current_user = 'legion_test' and session_user = 'legion_test'
			and inet_server_addr() = '127.0.0.1'::inet and inet_server_port() = 5433
			and current_schemas(false) = array['public']::name[]
			and current_setting('transaction_read_only') = 'off' and not pg_is_in_recovery(), false)
	`).Scan(&privateClone); err != nil {
		return nil, fmt.Errorf("read the connected database identity: %w", err)
	}
	if !privateClone {
		return nil, fmt.Errorf("connected database is not the expected writable loopback clone with the public schema")
	}
	versions, err := store.CheckVersions(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("check the clone's migration records: %w", err)
	}
	if !versions.OK() || len(versions.Pending) != 0 || len(versions.Backfills) != 0 {
		var report strings.Builder
		versions.Write(&report)
		return nil, fmt.Errorf("the clone must already be migrated for this build:\n%s", report.String())
	}
	logf("expert-press clone scale=%s schema_versions=%d", scale, versions.Recorded)
	return database, nil
}

type expertPressSeedSubject struct {
	id, issueKey, option string
	rows                 int
}

func expertPressSeedSubjects(ctx context.Context, logf func(string, ...any), database *store.Store, scale string) (issues, asks []expertPressSeedSubject, sessionID string, err error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, "", fmt.Errorf("open read-only census and subject transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := checkExpertPressCensus(ctx, logf, tx, scale); err != nil {
		return nil, nil, "", err
	}

	// The unpaged issue GET reads every row whose issue_key matches, including
	// ask-thread comments and replies. Restrict the subjects, not the counted rows.
	issues, err = rankExpertPressSubjects(ctx, tx, `
		select i.key as id, i.key as issue_key, '' as option_label, count(*) as n
		from comments c join issues i on i.key = c.issue_key
		join projects p on p.key = i.project_key
		where i.closed_at is null and p.visibility = 'public'
		group by i.key`)
	if err != nil {
		return nil, nil, "", err
	}
	// Match the ask GET's replyChainQuery: start at ask_id, then follow reply_to.
	// UNION counts a row once for each thread it belongs to, even if reached twice.
	asks, err = rankExpertPressSubjects(ctx, tx, `
		with recursive eligible as (
			select a.id, a.issue_key, coalesce(a.options->0->>'label', '') as option_label
			from asks a join issues i on i.key = a.issue_key
			join projects p on p.key = i.project_key
			where a.state = 'open' and a.kind = 'question' and a.artifact_id is null
				and a.block_artifact_id is null and a.block_id is null
				and i.closed_at is null and p.visibility = 'public'
		), replies as (
			select c.ask_id, c.id from comments c join eligible a on a.id = c.ask_id
			union
			select r.ask_id, c.id from comments c join replies r on c.reply_to = r.id
		)
		select a.id::text, a.issue_key, a.option_label, count(*) as n
		from eligible a join replies r on r.ask_id = a.id
		group by a.id, a.issue_key, a.option_label`)
	if err != nil {
		return nil, nil, "", err
	}

	var followers int
	if err := tx.QueryRow(ctx, `
		select session_id, count(*) from ask_followers where session_id like 'seed-session-%'
		group by session_id order by count(*) desc, session_id limit 1
	`).Scan(&sessionID, &followers); err != nil {
		return nil, nil, "", fmt.Errorf("select a seeded Send session: %w", err)
	}
	logf("send_session=%s followed_asks=%d", sessionID, followers)
	return issues, asks, sessionID, nil
}

func checkExpertPressCensus(ctx context.Context, logf func(string, ...any), tx pgx.Tx, scale string) error {
	// Exact totals from dispatch-seed's reportExpertPressCounts at the two
	// supported scales. Approximate graph and text-history projections are not gates.
	for _, table := range []struct {
		name          string
		reduced, full int
	}{
		{"issues", 16, 16_371},
		{"artifacts", 110, 110_090},
		{"asks", 12, 11_804},
		{"comments", 211, 210_709},
		{"messages", 35, 34_551},
		{"refs", 992, 991_424},
		{"block_refs", 1_303, 1_303_188},
		{"events", 1_671, 1_671_455},
		{"document_blocks", 4_460, 4_460_000},
		{"artifact_versions", 602, 602_385},
	} {
		want := table.full
		if scale == "0.001" {
			want = table.reduced
		}
		var got int
		if err := tx.QueryRow(ctx, "select count(*) from "+pgx.Identifier{"public", table.name}.Sanitize()).Scan(&got); err != nil {
			return fmt.Errorf("count seeded %s: %w", table.name, err)
		}
		if got != want {
			return fmt.Errorf("expert-press scale %s: %s has %d rows, want %d; use a fresh clone of the seed", scale, table.name, got, want)
		}
		logf("seed_census %s=%d", table.name, got)
	}
	var profile bool
	if err := tx.QueryRow(ctx, `
		select exists (select from people where email = 'seed-reader@dispatch.invalid')
			and (select count(*) from projects where visibility = 'private' and key in ('SEED9', 'SEED10')) = 2
			and to_regclass('public.text_trees') is not null
			and to_regclass('public.message_deliveries') is not null
	`).Scan(&profile); err != nil {
		return fmt.Errorf("check expert-press profile and route tables: %w", err)
	}
	if !profile {
		return fmt.Errorf("the expert-press reader, private projects or route tables are missing")
	}
	return nil
}

func rankExpertPressSubjects(ctx context.Context, tx pgx.Tx, subjects string) ([]expertPressSeedSubject, error) {
	// Use the seed report's lower median and maximum, ordered by (rows, id).
	rows, err := tx.Query(ctx, `
		with subjects (id, issue_key, option_label, n) as (`+subjects+`), ranked as (
			select *, row_number() over (order by n, id) as pos, count(*) over () as total from subjects
		)
		select id, issue_key, option_label, n from ranked where pos in ((total + 1) / 2, total) order by pos`)
	if err != nil {
		return nil, fmt.Errorf("rank expert-press subjects: %w", err)
	}
	selected, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (expertPressSeedSubject, error) {
		var subject expertPressSeedSubject
		err := row.Scan(&subject.id, &subject.issueKey, &subject.option, &subject.rows)
		return subject, err
	})
	if err != nil {
		return nil, fmt.Errorf("read ranked expert-press subjects: %w", err)
	}
	if len(selected) != 2 {
		return nil, fmt.Errorf("found %d distinct expert-press subjects, want a typical and a busy subject", len(selected))
	}
	return selected, nil
}

func assertExpertPressRead(logf func(string, ...any), tc expertPressCase, response *httptest.ResponseRecorder, issue, ask expertPressSeedSubject) error {
	if tc.treePath == expertPressCommentsTree {
		var comments []struct {
			BodyTree *struct{} `json:"body_tree"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &comments); err != nil {
			return fmt.Errorf("decode comment response: %w", err)
		}
		logf("response_comment_rows=%d", len(comments))
		if len(comments) != issue.rows {
			return fmt.Errorf("response has %d comments, want %d", len(comments), issue.rows)
		}
		if comments[0].BodyTree == nil {
			return fmt.Errorf("cookie comment response is missing the first comment's body_tree")
		}
		return nil
	}
	var read struct {
		Ask struct {
			ID           string    `json:"id"`
			State        string    `json:"state"`
			QuestionTree *struct{} `json:"question_tree"`
		} `json:"ask"`
		Replies []struct{} `json:"replies"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		return fmt.Errorf("decode ask response: %w", err)
	}
	logf("response_ask_reply_rows=%d", len(read.Replies))
	if read.Ask.ID != ask.id || read.Ask.State != "open" || len(read.Replies) != ask.rows {
		return fmt.Errorf("response ask=%s state=%s replies=%d, want %s open %d", read.Ask.ID, read.Ask.State, len(read.Replies), ask.id, ask.rows)
	}
	if present := read.Ask.QuestionTree != nil; present == tc.bearer {
		return fmt.Errorf("ask.question_tree present=%t, want %t", present, !tc.bearer)
	}
	return nil
}
