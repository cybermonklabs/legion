package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	enterPostAttemptArchive    = "testdata/release1-mapping/release1-mapping-migrations-34daf9c6.tar.gz"
	enterPostAttemptArchiveSum = "2aeb7f5e15fde443ed380005f9175c07c7cd56ad5220e542572a7983f71c10b3"
	enterPostAttemptArmVersion = 20261224170109

	enterPostAttemptValidators = `
		create trigger test_comment_attempt_pair before insert or update on public.comment_deliveries
		  for each row execute function public.validate_comment_attempt_pair();
		create trigger test_message_attempt_pair before insert or update on public.message_deliveries
		  for each row execute function public.validate_message_attempt_pair()`
)

var enterPostAttemptRelease = sync.OnceValues(func() (fs.FS, error) {
	archive, err := os.ReadFile(enterPostAttemptArchive)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(archive)
	if got := hex.EncodeToString(sum[:]); got != enterPostAttemptArchiveSum {
		return nil, fmt.Errorf("%s has sha256 %s, want %s", enterPostAttemptArchive, got, enterPostAttemptArchiveSum)
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("unzip %s: %w", enterPostAttemptArchive, err)
	}
	set := fstest.MapFS{}
	for files := tar.NewReader(unzipped); ; {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			return set, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", enterPostAttemptArchive, err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		text, err := io.ReadAll(files)
		if err != nil {
			return nil, fmt.Errorf("read %s of %s: %w", header.Name, enterPostAttemptArchive, err)
		}
		set[path.Base(header.Name)] = &fstest.MapFile{Data: text}
	}
})

func enterPostAttemptUnarmed(t testing.TB) *store.Store {
	t.Helper()
	return storetest.OpenFilled(t, storetest.Filled{
		Key: "release 1's mapping migrations before their arm",
		Fill: func(ctx context.Context, database *store.Store) error {
			set, err := enterPostAttemptRelease()
			if err != nil {
				return err
			}
			migrations, err := pgmigrate.LoadBuilt(set, ".")
			if err != nil {
				return err
			}
			var versions []int
			for _, migration := range migrations {
				if migration.Version != enterPostAttemptArmVersion {
					versions = append(versions, migration.Version)
				}
			}
			if err := database.MigrateVersions(ctx, set, versions); err != nil {
				return err
			}
			if _, err := database.Pool.Exec(ctx, enterPostAttemptValidators); err != nil {
				return fmt.Errorf("attach release 1's two attempt checks: %w", err)
			}
			return nil
		},
	})
}

func enterPostAttemptArm(t *testing.T, database *store.Store) {
	t.Helper()
	set, err := enterPostAttemptRelease()
	if err != nil {
		t.Fatal(err)
	}
	if err := database.MigrateVersions(testwait.Context(t), set, []int{enterPostAttemptArmVersion}); err != nil {
		t.Fatalf("run release 1's arm migration: %v", err)
	}
}

func enterPostAttemptCopy(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		active, err := store.EnterPostAttemptWrite(ctx, tx, posts)
		if err != nil || !active {
			return fmt.Errorf("enter the copy's transaction: active %t: %w", active, err)
		}
		var mirroring string
		if err := tx.QueryRow(ctx, `select public.mirror_enter()`).Scan(&mirroring); err != nil {
			return err
		}
		for _, post := range posts {
			if _, err := tx.Exec(ctx, `select public.mirror_carry_message($1)`, post); err != nil {
				return fmt.Errorf("carry %s: %w", post, err)
			}
			if _, err := tx.Exec(ctx, `
				select public.assign_comment_attempt_alias(comment_id, target, attempt)
				from (select comment_id, target, attempt from comment_deliveries
				      where comment_id = $1 and post_attempt is null
				      order by target, attempt offset 0) unassigned
			`, post); err != nil {
				return fmt.Errorf("number the attempts of %s: %w", post, err)
			}
		}
		_, err = tx.Exec(ctx, `select public.mirror_leave($1)`, mirroring)
		return err
	}); err != nil {
		t.Fatalf("copy %v as release 1 does: %v", posts, err)
	}
}

func enterPostAttemptRig(t *testing.T, opened *store.Store) *inventoryRig {
	t.Helper()
	database := storetest.Reopened(t, opened, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams[model.DeliveryClaimLapseSetting] = "1 hour"
	})
	steer := []string{"steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-alpha": {title: "alpha", capabilities: steer},
		"s-beta":  {title: "beta", capabilities: steer},
		"s-gamma": {title: "gamma", capabilities: steer},
	}, map[string]string{"r-alpha": "s-alpha"})
	rig := &inventoryRig{
		intentRig: newIntentRig(t, "PAIR", listener, nil, testServerOptions{store: database}),
		commits:   &deliveryCommits{database: database},
	}
	rig.served.beforeDeliveryCommit = rig.commits.beforeCommit
	return rig
}

func enterPostAttemptDirectMessage(t *testing.T, rig *inventoryRig) string {
	t.Helper()
	return writtenPostID(t, "set up a direct message", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/s-alpha/messages",
		map[string]any{"body": "Can you look at the build?", "delivery": "steer"}, "alice"), http.StatusCreated)
}

func enterPostAttemptRoleMessage(t *testing.T, rig *inventoryRig) string {
	t.Helper()
	return createIssueMessage(t, rig.handler, rig.issue, map[string]any{
		"body": "Who takes the release?", "target": "role:r-alpha", "delivery": "steer",
	}, "alice").ID
}

func enterPostAttemptComment(t *testing.T, rig *inventoryRig, targets ...string) string {
	t.Helper()
	mentions := make([]map[string]any, len(targets))
	for index, target := range targets {
		mentions[index] = map[string]any{"target": target}
	}
	return writtenPostID(t, "set up a comment", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
		map[string]any{"body": "Please review the plan.", "mentions": mentions}, "alice"), http.StatusCreated)
}

func enterPostAttemptMessageRetry(t *testing.T, handler http.Handler, post, delivery string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+post+"/deliveries",
		map[string]any{"delivery": delivery}, "alice")
}

func enterPostAttemptCommentRetry(t *testing.T, handler http.Handler, post, target string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
		map[string]any{"delivery": "steer", "target": target}, "alice")
}

func enterPostAttemptStrand(t *testing.T, database *store.Store, post, session string) {
	t.Helper()
	ctx := testwait.Context(t)
	message, err := database.Pool.Exec(ctx, `
		update message_deliveries set claimed_at = now() - interval '2 hours', session_id = $2
		where message_id = $1 and attempt = 1 and state = 'pending'
	`, post, session)
	if err != nil {
		t.Fatalf("strand the message's first attempt: %v", err)
	}
	comment, err := database.Pool.Exec(ctx, `
		update comment_deliveries set claimed_at = now() - interval '2 hours'
		where comment_id = $1 and attempt = 1 and state = 'pending'
	`, post)
	if err != nil {
		t.Fatalf("strand the comment's first attempt: %v", err)
	}
	if message.RowsAffected()+comment.RowsAffected() != 1 {
		t.Fatalf("stranded %d message and %d comment attempts of %s, want its one pending attempt",
			message.RowsAffected(), comment.RowsAffected(), post)
	}
}

type enterPostAttemptOpened struct {
	comment  bool
	post     string
	target   string
	attempt  int
	row      map[string]any
	pair     map[string]any
	envelope map[string]any
	answered json.RawMessage
}

func enterPostAttemptRetried(opened enterPostAttemptOpened) enterPostAttemptOpened {
	opened.envelope = map[string]any{
		"write_recipients": map[string]any{"known": true, "items": []any{}, "event_ids": []any{}},
	}
	return opened
}

func enterPostAttemptMessageOpened(post, target string, attempt, commentAttempt int, session string, answered json.RawMessage) enterPostAttemptOpened {
	return enterPostAttemptOpened{
		post: post, target: target, attempt: attempt, answered: answered,
		row: map[string]any{
			"message_id": post, "attempt": float64(attempt), "delivery": "steer", "session_id": session,
			"state": "pending", "duplicate": false,
			"requested_by": map[string]any{"kind": "user", "id": "alice", "proven": true},
		},
		pair: map[string]any{"comment_target": target, "comment_attempt": float64(commentAttempt)},
	}
}

func enterPostAttemptCommentOpened(post, target string, attempt int, answered json.RawMessage) enterPostAttemptOpened {
	return enterPostAttemptOpened{
		comment: true, post: post, target: target, attempt: attempt, answered: answered,
		row: map[string]any{
			"comment_id": post, "target": target, "attempt": float64(attempt), "delivery": "steer",
			"state": "pending", "duplicate": false,
		},
	}
}

type enterPostAttemptOutcome struct {
	intents inventoryExpectation
	opened  []enterPostAttemptOpened
	aliases []int
}

type enterPostAttemptSite struct {
	name   string
	owned  bool
	status int
	setup  func(t *testing.T) string
	send   func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder
	read   func(t *testing.T, post string, response *httptest.ResponseRecorder) enterPostAttemptOutcome
}

func enterPostAttemptAnswerTo(t *testing.T, response *httptest.ResponseRecorder, target string) json.RawMessage {
	t.Helper()
	for _, delivery := range decodeBody[struct {
		Deliveries []json.RawMessage `json:"deliveries"`
	}](t, response).Deliveries {
		var named struct {
			Target string `json:"target"`
		}
		if err := json.Unmarshal(delivery, &named); err != nil {
			t.Fatalf("decode the answered delivery %s: %v", delivery, err)
		}
		if named.Target == target {
			return delivery
		}
	}
	t.Fatalf("the answer holds no delivery to %s: %s", target, response.Body.String())
	return nil
}

func enterPostAttemptRetries(rig *inventoryRig) []enterPostAttemptSite {
	const target = "session:s-alpha"
	return []enterPostAttemptSite{
		{
			name: "a message Retry", status: http.StatusCreated,
			setup: func(t *testing.T) string { return enterPostAttemptDirectMessage(t, rig) },
			send: func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return enterPostAttemptMessageRetry(t, handler, post, "steer")
			},
			read: func(_ *testing.T, post string, response *httptest.ResponseRecorder) enterPostAttemptOutcome {
				return enterPostAttemptOutcome{
					intents: inventoryExpectation{postKind: model.IntentPostMessage, postID: post, intents: []wantIntent{
						messageIntent(model.IntentPostMessage, post, target, 2, model.IntentReasonDirect, "agent:s-alpha"),
					}},
					opened: []enterPostAttemptOpened{enterPostAttemptRetried(enterPostAttemptMessageOpened(post, target, 2, 2, "", response.Body.Bytes()))},
				}
			},
		},
		{
			name: "a comment Retry", owned: true, status: http.StatusCreated,
			setup: func(t *testing.T) string { return enterPostAttemptComment(t, rig, target) },
			send: func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return enterPostAttemptCommentRetry(t, handler, post, target)
			},
			read: func(_ *testing.T, post string, response *httptest.ResponseRecorder) enterPostAttemptOutcome {
				opened := enterPostAttemptCommentOpened(post, target, 2, response.Body.Bytes())
				opened.row["requested_by"] = map[string]any{"kind": "user", "id": "alice", "proven": true}
				return enterPostAttemptOutcome{
					intents: inventoryExpectation{postKind: model.IntentPostComment, postID: post, intents: []wantIntent{
						mentionIntent(post, target, 2, "comment.created", "issue:"+rig.issue),
					}},
					opened: []enterPostAttemptOpened{enterPostAttemptRetried(opened)}, aliases: []int{2},
				}
			},
		},
	}
}

func enterPostAttemptMentions(rig *inventoryRig, eventType string, aliases []int, targets ...string) func(*testing.T, string, *httptest.ResponseRecorder) enterPostAttemptOutcome {
	return func(t *testing.T, _ string, response *httptest.ResponseRecorder) enterPostAttemptOutcome {
		t.Helper()
		post := decodeBody[model.Comment](t, response).ID
		outcome := enterPostAttemptOutcome{
			intents: inventoryExpectation{postKind: model.IntentPostComment, postID: post}, aliases: aliases,
		}
		for _, target := range targets {
			outcome.intents.intents = append(outcome.intents.intents, mentionIntent(post, target, 1, eventType, "issue:"+rig.issue))
			outcome.opened = append(outcome.opened, enterPostAttemptCommentOpened(post, target, 1, enterPostAttemptAnswerTo(t, response, target)))
		}
		return outcome
	}
}

func enterPostAttemptRoleMessageCreated(rig *inventoryRig, eventType string) func(*testing.T, string, *httptest.ResponseRecorder) enterPostAttemptOutcome {
	return func(t *testing.T, _ string, response *httptest.ResponseRecorder) enterPostAttemptOutcome {
		t.Helper()
		answer := decodeBody[struct {
			ID         string            `json:"id"`
			Deliveries []json.RawMessage `json:"deliveries"`
		}](t, response)
		if len(answer.Deliveries) != 1 {
			t.Fatalf("the new message answered %d deliveries, want one: %s", len(answer.Deliveries), response.Body.String())
		}
		intent := messageIntent(model.IntentPostMessage, answer.ID, "role:r-alpha", 1, model.IntentReasonDirect, "issue:"+rig.issue)
		intent.eventType = eventType
		return enterPostAttemptOutcome{
			intents: inventoryExpectation{postKind: model.IntentPostMessage, postID: answer.ID, intents: []wantIntent{intent}},
			opened:  []enterPostAttemptOpened{enterPostAttemptMessageOpened(answer.ID, "role:r-alpha", 1, 1, "", answer.Deliveries[0])},
		}
	}
}

func enterPostAttemptSites(rig *inventoryRig) []enterPostAttemptSite {
	none := func(*testing.T) string { return "" }
	return append(enterPostAttemptRetries(rig),
		enterPostAttemptSite{
			name: "a new message", owned: true, status: http.StatusCreated, setup: none,
			send: func(t *testing.T, handler http.Handler, _ string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages",
					map[string]any{"body": "Who takes the release?", "target": "role:r-alpha", "delivery": "steer"}, "alice")
			},
			read: enterPostAttemptRoleMessageCreated(rig, "message.created"),
		},
		enterPostAttemptSite{
			name: "a reply that inherits its thread's target", owned: true, status: http.StatusCreated,
			setup: func(t *testing.T) string { return enterPostAttemptRoleMessage(t, rig) },
			send: func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages",
					map[string]any{"body": "I can take it.", "in_reply_to": post}, "alice")
			},
			read: enterPostAttemptRoleMessageCreated(rig, "message.answered"),
		},
		enterPostAttemptSite{
			name: "each copy of a broadcast", status: http.StatusCreated, setup: none,
			send: func(t *testing.T, handler http.Handler, _ string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, "/api/v1/broadcasts", map[string]any{
					"body": "The release starts now.", "delivery": "steer", "session_ids": []string{"s-alpha", "s-beta", "s-gamma"},
				}, "alice")
			},
			read: func(t *testing.T, _ string, response *httptest.ResponseRecorder) enterPostAttemptOutcome {
				answer := decodeBody[struct {
					ID         string `json:"id"`
					Recipients []struct {
						SessionID string `json:"session_id"`
						Message   struct {
							ID         string            `json:"id"`
							Deliveries []json.RawMessage `json:"deliveries"`
						} `json:"message"`
					} `json:"recipients"`
				}](t, response)
				outcome := enterPostAttemptOutcome{intents: inventoryExpectation{postKind: model.IntentPostBroadcast, postID: answer.ID}}
				var sessions []string
				for _, recipient := range answer.Recipients {
					sessions = append(sessions, recipient.SessionID)
					if len(recipient.Message.Deliveries) != 1 {
						t.Fatalf("the copy to %s answered %d deliveries, want one: %s",
							recipient.SessionID, len(recipient.Message.Deliveries), response.Body.String())
					}
					target := "session:" + recipient.SessionID
					outcome.intents.intents = append(outcome.intents.intents, messageIntent(model.IntentPostBroadcast, recipient.Message.ID,
						target, 1, model.IntentReasonBroadcast, "agent:"+recipient.SessionID))
					outcome.opened = append(outcome.opened, enterPostAttemptMessageOpened(recipient.Message.ID,
						target, 1, 1, recipient.SessionID, recipient.Message.Deliveries[0]))
				}
				if want := []string{"s-alpha", "s-beta", "s-gamma"}; !slices.Equal(sessions, want) {
					t.Fatalf("the broadcast answered copies to %v, want %v", sessions, want)
				}
				return outcome
			},
		},
		enterPostAttemptSite{
			name: "a new comment's mentions", owned: true, status: http.StatusCreated, setup: none,
			send: func(t *testing.T, handler http.Handler, _ string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{
					"body": "Please review the plan.",
					"mentions": []map[string]any{
						{"target": "session:s-alpha"}, {"target": "session:s-beta"}, {"target": "role:r-alpha"},
					},
				}, "alice")
			},
			read: enterPostAttemptMentions(rig, "comment.created", []int{1, 2, 3}, "session:s-alpha", "session:s-beta", "role:r-alpha"),
		},
		enterPostAttemptSite{
			name: "the mentions an edit adds", owned: true, status: http.StatusOK,
			setup: func(t *testing.T) string { return enterPostAttemptComment(t, rig, "session:s-alpha") },
			send: func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+post, map[string]any{
					"body": "Now for [beta](dispatch://agent/s-beta) and [gamma](dispatch://agent/s-gamma) as well.",
				}, "alice")
			},
			read: enterPostAttemptMentions(rig, "comment.edited", []int{2, 3}, "session:s-beta", "session:s-gamma"),
		},
	)
}

func enterPostAttemptObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("decode the attempt %s: %v", raw, err)
	}
	maps.DeleteFunc(object, func(name string, value any) bool {
		return value == nil || name == "created_at" || name == "claimed_at"
	})
	return object
}

func enterPostAttemptRow(t *testing.T, database *store.Store, opened enterPostAttemptOpened) map[string]any {
	t.Helper()
	statement := `select to_jsonb(d) from message_deliveries d where message_id = $1 and attempt = $2`
	args := []any{opened.post, opened.attempt}
	if opened.comment {
		statement = `select to_jsonb(d) - 'queues_unknown_session' from comment_deliveries d
			where comment_id = $1 and attempt = $2 and target = $3`
		args = append(args, opened.target)
	}
	var row []byte
	if err := database.Pool.QueryRow(testwait.Context(t), statement, args...).Scan(&row); err != nil {
		t.Fatalf("read attempt %d of %s to %s: %v", opened.attempt, opened.post, opened.target, err)
	}
	return enterPostAttemptObject(t, row)
}

func enterPostAttemptRequireSite(t *testing.T, rig *inventoryRig, site enterPostAttemptSite, post string, active bool) {
	t.Helper()
	response, held, _ := rig.during(false, func() *httptest.ResponseRecorder { return site.send(t, rig.handler, post) })
	if response.Code != site.status {
		t.Fatalf("%s answered %d %s, want %d", site.name, response.Code, response.Body.String(), site.status)
	}
	if len(held) != 1 || held[0].err != nil {
		t.Fatalf("%s reached its commit with %+v, want one readable write", site.name, held)
	}
	want := site.read(t, post, response)
	requireHeldIntents(t, held[0], want.intents)
	var aliases []int
	for _, opened := range want.opened {
		answer := maps.Clone(opened.row)
		if opened.comment {
			delete(answer, "requested_by")
		}
		maps.Copy(answer, opened.envelope)
		if got := enterPostAttemptObject(t, opened.answered); !reflect.DeepEqual(got, answer) {
			t.Errorf("%s answered the attempt to %s\n  %v\nwant\n  %v", site.name, opened.target, got, answer)
		}
		row := enterPostAttemptRow(t, rig.database, opened)
		stored := maps.Clone(opened.row)
		if active {
			maps.Copy(stored, opened.pair)
		}
		if active && opened.comment {
			alias, _ := row["post_attempt"].(float64)
			aliases = append(aliases, int(alias))
			delete(row, "post_attempt")
		}
		if !reflect.DeepEqual(row, stored) {
			t.Errorf("%s stored the attempt to %s\n  %v\nwant\n  %v", site.name, opened.target, row, stored)
		}
		if active && !opened.comment {
			enterPostAttemptRequireSidesAgree(t, rig.database, opened.post)
		}
	}
	slices.Sort(aliases)
	if active && !slices.Equal(aliases, want.aliases) {
		t.Errorf("%s numbered its comment attempts %v across the post, want %v", site.name, aliases, want.aliases)
	}
}

func enterPostAttemptRequireSidesAgree(t *testing.T, database *store.Store, post string) {
	t.Helper()
	var attempts, differing int
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select count(*), count(*) filter (where
			(m.message_id, m.comment_target, m.comment_attempt, m.delivery, nullif(m.session_id, ''), m.state, m.error, m.claimed_at, m.requested_by)
			is distinct from
			(c.comment_id, c.target, c.attempt, c.delivery, c.session_id, c.state, c.error, c.claimed_at, c.requested_by))
		from message_deliveries m
		full join comment_deliveries c on c.comment_id = m.message_id and c.post_attempt = m.attempt
		where coalesce(m.message_id, c.comment_id) = $1
	`, post).Scan(&attempts, &differing); err != nil {
		t.Fatalf("compare the message and comment sides of %s: %v", post, err)
	}
	if attempts == 0 || differing != 0 {
		t.Errorf("%d of the %d attempts of %s differ between its message and comment sides, want every attempt the same on both",
			differing, attempts, post)
	}
}

func enterPostAttemptAddresses(t *testing.T, database *store.Store, statement, post string) []string {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), statement, post)
	if err != nil {
		t.Fatalf("read the attempt addresses of %s: %v", post, err)
	}
	addresses, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("decode the attempt addresses of %s: %v", post, err)
	}
	return addresses
}

func enterPostAttemptRequireComment(t *testing.T, database *store.Store, post string, want ...string) {
	t.Helper()
	if got := enterPostAttemptAddresses(t, database, `
		select format('%s=%s/%s', post_attempt, target, attempt) from comment_deliveries
		where comment_id = $1 order by post_attempt, target, attempt
	`, post); !slices.Equal(got, want) {
		t.Fatalf("the comment side of %s holds the attempts %q, want %q", post, got, want)
	}
}

func enterPostAttemptRequireMessage(t *testing.T, database *store.Store, post string, want ...string) {
	t.Helper()
	if got := enterPostAttemptAddresses(t, database, `
		select format('%s=%s/%s', attempt, comment_target, comment_attempt) from message_deliveries
		where message_id = $1 order by attempt
	`, post); !slices.Equal(got, want) {
		t.Fatalf("the message side of %s holds the attempts %q, want %q", post, got, want)
	}
	enterPostAttemptRequireComment(t, database, post, want...)
	enterPostAttemptRequireSidesAgree(t, database, post)
}

func enterPostAttemptRequireUncopied(t *testing.T, database *store.Store, post string) {
	t.Helper()
	var copied bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select exists (select from comments where id = $1)`, post).Scan(&copied); err != nil {
		t.Fatalf("read whether %s has a comment: %v", post, err)
	}
	if copied {
		t.Fatalf("message %s has a comment, want none", post)
	}
}

func TestEnterPostAttemptSitesStoreTheReservedPair(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, enterPostAttemptUnarmed(t))
	bystander := enterPostAttemptDirectMessage(t, rig)
	sites := enterPostAttemptSites(rig)
	posts := make([]string, len(sites))
	var existing []string
	for index, site := range sites {
		if posts[index] = site.setup(t); posts[index] != "" {
			existing = append(existing, posts[index])
		}
	}
	enterPostAttemptArm(t, rig.database)
	enterPostAttemptCopy(t, rig.database, existing...)
	for index, site := range sites {
		t.Run(site.name, func(t *testing.T) {
			enterPostAttemptRequireSite(t, rig, site, posts[index], true)
			enterPostAttemptRequireUncopied(t, rig.database, bystander)
		})
	}
}

func TestEnterPostAttemptSitesStayAsTheyAreWhileInactive(t *testing.T) {
	t.Parallel()
	for _, schema := range []struct {
		name string
		open func(testing.TB) *store.Store
	}{
		{"without release 1's migrations", storetest.Open},
		{"with release 1's migrations before the arm", enterPostAttemptUnarmed},
	} {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			rig := enterPostAttemptRig(t, schema.open(t))
			for _, site := range enterPostAttemptSites(rig) {
				t.Run(site.name, func(t *testing.T) {
					enterPostAttemptRequireSite(t, rig, site, site.setup(t), false)
				})
			}
		})
	}
}

func TestEnterPostAttemptSitesEnterAfterTheOwnerAndBeforeThePost(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.Open(t))
	for _, site := range enterPostAttemptSites(rig) {
		t.Run(site.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			post := site.setup(t)
			handler, pid := oneConnectionHandler(t, rig.served.deps)
			arming, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the arming transaction: %v", err)
			}
			testcleanup.Add(t, func() { _ = arming.Rollback(context.Background()) })
			if _, err := arming.Exec(ctx, `select pg_advisory_xact_lock(x'41524D44'::int, 0)`); err != nil {
				t.Fatalf("hold the arm's key: %v", err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- site.send(t, handler, post) }()
			if response, early := storetest.WaitForQueuedBehind(t, arming, pid, answered); early {
				t.Fatalf("%s answered %d without waiting for the arm's key: %s", site.name, response.Code, response.Body.String())
			}
			var touched []string
			var owned bool
			if err := arming.QueryRow(ctx, `
				select coalesce(array_agg(relation::regclass::text || ' ' || mode) filter (where locktype = 'relation' and mode <> 'AccessShareLock'
				           and relation = any(array['messages', 'message_deliveries', 'comments', 'comment_mentions', 'comment_deliveries']::regclass[])), '{}'),
				       coalesce(bool_or(locktype = 'advisory' and granted and classid = x'4F574E52'::int::oid), false)
				from pg_locks where pid = $1
			`, pid).Scan(&touched, &owned); err != nil {
				t.Fatalf("read the locks of backend %d: %v", pid, err)
			}
			if len(touched) != 0 {
				t.Errorf("%s entered after it locked or wrote %v, want no post, mention or attempt row touched first", site.name, touched)
			}
			if site.owned && !owned {
				t.Errorf("%s entered without its owner's lock, want the owner locked first", site.name)
			}
			if err := arming.Rollback(ctx); err != nil {
				t.Fatalf("release the arm's key: %v", err)
			}
			if response := awaitResponse(t, answered); response.Code != site.status {
				t.Fatalf("%s answered %d %s once the key was free, want %d", site.name, response.Code, response.Body.String(), site.status)
			}
		})
	}
}

func TestEnterPostAttemptMessageRetryCarriesAnUncopiedOriginal(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, enterPostAttemptUnarmed(t))
	claimed, stranded := enterPostAttemptDirectMessage(t, rig), enterPostAttemptDirectMessage(t, rig)
	enterPostAttemptStrand(t, rig.database, stranded, "")
	enterPostAttemptArm(t, rig.database)
	for _, retry := range []struct {
		name, post string
		attempt    int
		want       []string
	}{
		{"a new attempt", claimed, 2, []string{"1=session:s-alpha/1", "2=session:s-alpha/2"}},
		{"a resumed attempt", stranded, 1, []string{"1=session:s-alpha/1"}},
	} {
		t.Run(retry.name, func(t *testing.T) {
			enterPostAttemptRequireUncopied(t, rig.database, retry.post)
			response := enterPostAttemptMessageRetry(t, rig.handler, retry.post, "steer")
			if response.Code != http.StatusCreated {
				t.Fatalf("the Retry answered %d %s, want 201", response.Code, response.Body.String())
			}
			if attempt := decodeBody[model.MessageDelivery](t, response).Attempt; attempt != retry.attempt {
				t.Errorf("the Retry answered attempt %d, want %d", attempt, retry.attempt)
			}
			enterPostAttemptRequireMessage(t, rig.database, retry.post, retry.want...)
		})
	}
}

func TestEnterPostAttemptRetryOfARoleMessageThatReachedASessionStaysUnderTheRole(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, enterPostAttemptUnarmed(t))
	message := func() string {
		post := enterPostAttemptRoleMessage(t, rig)
		enterPostAttemptStrand(t, rig.database, post, "s-alpha")
		return post
	}
	copied, uncopied := message(), message()
	enterPostAttemptArm(t, rig.database)
	enterPostAttemptCopy(t, rig.database, copied)
	for _, original := range []struct{ name, post string }{{"copied", copied}, {"not copied", uncopied}} {
		t.Run(original.name, func(t *testing.T) {
			response := enterPostAttemptMessageRetry(t, rig.handler, original.post, "btw")
			if response.Code != http.StatusCreated {
				t.Fatalf("the Retry in another mode answered %d %s, want 201", response.Code, response.Body.String())
			}
			if answer := decodeBody[model.MessageDelivery](t, response); answer.Attempt != 2 || answer.SessionID != "s-alpha" || answer.Delivery != "btw" {
				t.Errorf("the Retry answered %+v, want attempt 2 to s-alpha as btw", answer)
			}
			enterPostAttemptRequireMessage(t, rig.database, original.post, "1=role:r-alpha/1", "2=role:r-alpha/2")
			if superseded := readMessageDelivery(t, rig.database, original.post, 1); superseded.State != "failed" {
				t.Errorf("the attempt the Retry replaced is %s, want failed", superseded.State)
			}
			intents := intentsOf(t, rig.database, original.post)
			if len(intents) != 2 || intents[1].Attempt != 2 || intents[1].Target != "role:r-alpha" || intents[1].DedupeID != original.post+":btw" {
				t.Errorf("the message holds the intents %+v, want its second for attempt 2 to role:r-alpha under %s:btw", intents, original.post)
			}
		})
	}
}

func TestEnterPostAttemptResumedRetryKeepsItsPair(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, enterPostAttemptUnarmed(t))
	message, comment := enterPostAttemptDirectMessage(t, rig), enterPostAttemptComment(t, rig, "session:s-alpha")
	enterPostAttemptStrand(t, rig.database, message, "")
	enterPostAttemptStrand(t, rig.database, comment, "")
	enterPostAttemptArm(t, rig.database)
	enterPostAttemptCopy(t, rig.database, message, comment)
	for index, site := range enterPostAttemptRetries(rig) {
		post := []string{message, comment}[index]
		require := []func(*testing.T, *store.Store, string, ...string){enterPostAttemptRequireMessage, enterPostAttemptRequireComment}[index]
		t.Run(site.name, func(t *testing.T) {
			var entered, reserved string
			rig.served.beforeDeliveryCommit = func(ctx context.Context, tx pgx.Tx, _ deliveryWrite) error {
				return tx.QueryRow(ctx, `select coalesce(current_setting('dispatch.post_attempt_active', true), ''),
					coalesce(current_setting('dispatch.post_attempt_reservations', true), '')`).Scan(&entered, &reserved)
			}
			response := site.send(t, rig.handler, post)
			if response.Code != http.StatusCreated {
				t.Fatalf("%s of a stranded attempt answered %d %s, want 201", site.name, response.Code, response.Body.String())
			}
			if attempt := enterPostAttemptObject(t, response.Body.Bytes())["attempt"]; attempt != float64(1) {
				t.Errorf("%s answered attempt %v, want the stranded attempt 1", site.name, attempt)
			}
			if entered != "on" || reserved != "" {
				t.Errorf("%s resumed with entry %q and reservations %q, want an active entry that reserves nothing", site.name, entered, reserved)
			}
			require(t, rig.database, post, "1=session:s-alpha/1")
			var taken bool
			if err := rig.database.Pool.QueryRow(testwait.Context(t), `
				select bool_and(claimed_at > now() - interval '1 hour') from (
					select claimed_at from message_deliveries where message_id = $1
					union all select claimed_at from comment_deliveries where comment_id = $1) attempts
			`, post).Scan(&taken); err != nil {
				t.Fatalf("read the resumed claim: %v", err)
			}
			if !taken {
				t.Errorf("%s left the stranded claim as it was, want it taken again", site.name)
			}
		})
	}
}

func TestEnterPostAttemptAbortedRetryLeavesNoNumber(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, enterPostAttemptUnarmed(t))
	message, comment := enterPostAttemptDirectMessage(t, rig), enterPostAttemptComment(t, rig, "session:s-alpha")
	enterPostAttemptArm(t, rig.database)
	enterPostAttemptCopy(t, rig.database, message, comment)
	for index, site := range enterPostAttemptRetries(rig) {
		post := []string{message, comment}[index]
		require := []func(*testing.T, *store.Store, string, ...string){enterPostAttemptRequireMessage, enterPostAttemptRequireComment}[index]
		t.Run(site.name, func(t *testing.T) {
			response, held, _ := rig.during(true, func() *httptest.ResponseRecorder { return site.send(t, rig.handler, post) })
			if len(held) != 1 || held[0].err != nil {
				t.Fatalf("%s answered %d %s before the commit the test aborts: %+v", site.name, response.Code, response.Body.String(), held)
			}
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s answered %d %s for the aborted commit, want 503", site.name, response.Code, response.Body.String())
			}
			requireRolledBack(t, rig.database, held[0])
			require(t, rig.database, post, "1=session:s-alpha/1")
			enterPostAttemptRequireSite(t, rig, site, post, true)
			require(t, rig.database, post, "1=session:s-alpha/1", "2=session:s-alpha/2")
		})
	}
}

func TestEnterPostAttemptConcurrentRetriesTakeSeparateNumbers(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, enterPostAttemptUnarmed(t))
	message := enterPostAttemptDirectMessage(t, rig)
	comment := enterPostAttemptComment(t, rig, "session:s-alpha", "session:s-beta")
	enterPostAttemptArm(t, rig.database)
	enterPostAttemptCopy(t, rig.database, message, comment)
	for _, race := range []struct {
		name          string
		first, second func(http.Handler) *httptest.ResponseRecorder
		waitsOn       string
		answered      []int
		require       func(*testing.T)
	}{
		{
			name: "of one message",
			first: func(h http.Handler) *httptest.ResponseRecorder {
				return enterPostAttemptMessageRetry(t, h, message, "steer")
			},
			second: func(h http.Handler) *httptest.ResponseRecorder {
				return enterPostAttemptMessageRetry(t, h, message, "steer")
			},
			waitsOn:  "50415454",
			answered: []int{2, 3},
			require: func(t *testing.T) {
				enterPostAttemptRequireMessage(t, rig.database, message, "1=session:s-alpha/1", "2=session:s-alpha/2", "3=session:s-alpha/3")
			},
		},
		{
			name: "of two mentions of one comment",
			first: func(h http.Handler) *httptest.ResponseRecorder {
				return enterPostAttemptCommentRetry(t, h, comment, "session:s-alpha")
			},
			second: func(h http.Handler) *httptest.ResponseRecorder {
				return enterPostAttemptCommentRetry(t, h, comment, "session:s-beta")
			},
			answered: []int{2, 2},
			require: func(t *testing.T) {
				enterPostAttemptRequireComment(t, rig.database, comment,
					"1=session:s-alpha/1", "2=session:s-beta/1", "3=session:s-alpha/2", "4=session:s-beta/2")
			},
		},
	} {
		t.Run(race.name, func(t *testing.T) {
			handler, pid := oneConnectionHandler(t, rig.served.deps)
			answered := make(chan *httptest.ResponseRecorder, 1)
			var waitsOn string
			rig.served.beforeDeliveryCommit = func(ctx context.Context, tx pgx.Tx, _ deliveryWrite) error {
				go func() { answered <- race.second(handler) }()
				if response, early := storetest.WaitForQueuedBehind(t, tx, pid, answered); early {
					return fmt.Errorf("the second Retry answered %d before the first committed: %s", response.Code, response.Body.String())
				}
				return tx.QueryRow(ctx, `
					select coalesce(max(to_hex(classid::bigint)), 'no advisory lock') from pg_locks
					where pid = $1 and not granted and locktype = 'advisory'
				`, pid).Scan(&waitsOn)
			}
			first := race.first(rig.handler)
			if first.Code != http.StatusCreated {
				t.Fatalf("the first Retry answered %d %s, want 201", first.Code, first.Body.String())
			}
			second := awaitResponse(t, answered)
			if second.Code != http.StatusCreated {
				t.Fatalf("the second Retry answered %d %s, want 201", second.Code, second.Body.String())
			}
			if race.waitsOn != "" && waitsOn != race.waitsOn {
				t.Errorf("the second Retry waited on %s, want the advisory lock %s", waitsOn, race.waitsOn)
			}
			var attempts []int
			for _, response := range []*httptest.ResponseRecorder{first, second} {
				attempts = append(attempts, decodeBody[struct {
					Attempt int `json:"attempt"`
				}](t, response).Attempt)
			}
			if !slices.Equal(attempts, race.answered) {
				t.Errorf("the Retries answered attempts %v, want %v", attempts, race.answered)
			}
			race.require(t)
		})
	}
}

func TestEnterPostAttemptReleaseRefusesAnAttemptWithoutItsPair(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, enterPostAttemptUnarmed(t))
	message, comment := enterPostAttemptDirectMessage(t, rig), enterPostAttemptComment(t, rig, "session:s-alpha")
	enterPostAttemptArm(t, rig.database)
	enterPostAttemptCopy(t, rig.database, message, comment)
	for _, write := range []struct{ name, statement, post, code string }{
		{"a message attempt", `insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at)
			values ($1, 2, 'steer', '', 'pending', now())`, message, "23514"},
		{"a comment attempt", `insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
			values ($1, 'session:s-alpha', 2, 'steer', 'pending', now())`, comment, "23514"},
		{"a reservation with no entry", `select public.reserve_post_attempt($1, 'session:s-alpha')`, message, "55000"},
	} {
		t.Run(write.name, func(t *testing.T) {
			_, err := rig.database.Pool.Exec(testwait.Context(t), write.statement, write.post)
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != write.code {
				t.Fatalf("%s on the armed schema answered %v, want SQLSTATE %s", write.name, err, write.code)
			}
		})
	}
}
