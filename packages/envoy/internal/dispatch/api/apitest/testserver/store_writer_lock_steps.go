//go:build testhooks

package testserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r *StoreWriterRig) CommentCreate(name, route string, owner apitest.StoreStep) apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: name,
		Steps: []apitest.StoreStep{
			owner,
			{
				Name: "the comment's node", Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the comment's row", Order: apitest.ProjectionStep, Names: "the comment's node",
				Hold: holdTableWrites(r, "comments"), At: apitest.CommentInsertStatement,
				Takes: []apitest.TableLock{{Table: "comments", Mode: apitest.RowExclusiveMode}},
			},
			r.eventAppendStep(),
			r.tupleAppendStep(),
			apitest.AuthorNodeStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			login := r.fresh("lockwriter")
			author := model.Actor{Kind: "user", ID: login}
			return apitest.StoreWriterRun{
				Made: graphstore.PersonNode(login, author, time.Now().UTC(), graphstore.NoEvent),
				Write: func() error {
					return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodPost, route,
						map[string]any{"body": "A remark the lock steps hold."}, login), http.StatusCreated)
				},
			}
		},
	}
}

func (r *StoreWriterRig) MentionReply() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "replyComment",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the reply's node", Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the reply's row", Order: apitest.ProjectionStep, Names: "the reply's node",
				Hold: holdTableWrites(r, "comments"), At: apitest.CommentInsertStatement,
				Takes: []apitest.TableLock{{Table: "comments", Mode: apitest.RowExclusiveMode}},
			},
			r.eventAppendStep(),
			r.tupleAppendStep(),
			apitest.AuthorNodeStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			answered := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, r.Handler, r.Issue, map[string]any{
				"body": "Does this ship, @s1?", "mentions": []map[string]any{{"target": "session:s1"}},
			}))
			r.SettleIntents(t, answered.ID)
			SettledCommentDeliveries(t, r.Database, answered.ID)
			session := r.usedSession(t, ctx, "lock-steps-session")
			if _, err := r.Database.Pool.Exec(ctx, `
				update comment_deliveries
				set state = 'failed', error = 'the send did not land', envelope_id = null, session_id = $2
				where comment_id = $1 and target = 'session:s1' and attempt = 1
			`, answered.ID, session); err != nil {
				t.Fatalf("leave the mention's attempt failed at session %s: %v", session, err)
			}
			author := model.Actor{Kind: "session", ID: session}
			return apitest.StoreWriterRun{
				Made:     graphstore.SessionNode(session, author, time.Now().UTC(), graphstore.NoEvent),
				Answered: answered.ID,
				Write: func() error {
					return apitest.StatusOrError(apitest.BearerRequest(t, r.call, http.MethodPost, "/api/v1/comments/"+answered.ID+"/reply", map[string]any{
						"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "Yes, it ships.",
					}), http.StatusCreated)
				},
			}
		},
	}
}

func (r *StoreWriterRig) RelayIntentSettle() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name:  "settleRelayIntent",
		Steps: r.settleSteps(),
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			session := r.fresh("lock-steps-session")
			var claimed time.Time
			var mode string
			if err := r.Database.Pool.QueryRow(ctx, `
				update comment_deliveries
				set state = 'pending', envelope_id = null, error = null, session_id = $2, claimed_at = now()
				where comment_id = $1 and target = 'session:s1' and attempt = 1
				returning claimed_at, delivery
			`, r.mentioned, session).Scan(&claimed, &mode); err != nil {
				t.Fatalf("leave the mention's attempt pending at session %s: %v", session, err)
			}
			var intentID string
			if err := r.Database.Pool.QueryRow(ctx, `
				insert into delivery_intents (
					post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, dedupe_id, claimed_at
				)
				values ('comment', $1, 'session:s1', 1, $2, 's1', 'mention', $3, $4, $5)
				on conflict (post_kind, post_id, target, attempt)
				do update set state = 'pending', settled_at = null, last_error = null, claimed_at = excluded.claimed_at
				returning id::text
			`, r.mentioned, "issue:"+r.Issue, mode, model.CommentMentionIdempotencyKey(r.mentioned, "session:s1", mode, 1), claimed).Scan(&intentID); err != nil {
				t.Fatalf("leave the mention's delivery intent pending: %v", err)
			}
			comment, err := api.ServerLoadCommentForTest(r.Direct, ctx, r.Database.Pool, r.mentioned)
			if err != nil {
				t.Fatalf("load the mentioned comment: %v", err)
			}
			actor := model.Actor{Kind: "user", ID: "alice"}
			envelope := "lock-steps-envelope"
			return apitest.StoreWriterRun{
				Made: graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				Write: func() error {
					intent := model.DeliveryIntent{
						ID: intentID, PostKind: model.IntentPostComment, PostID: comment.ID,
						Target: "session:s1", Attempt: 1,
					}
					outcome, err := api.ServerSettleRelayIntentForTest(r.Direct, ctx, intent,
						api.NewCommentRelayForTest(api.CommentRelayFieldsForTest{S: r.Direct, Intent: intent, Comment: comment, Actor: actor}),
						*conversations.NewRelaySettleForTest(conversations.RelaySettleFieldsForTest{
							Claim:         *conversations.NewAttemptClaimForTest(conversations.AttemptClaimFieldsForTest{Attempt: 1, ClaimedAt: claimed}),
							IntentState:   model.IntentSent,
							AttemptState:  model.DeliveryStateSent,
							EnvelopeID:    &envelope,
							UpdateAttempt: true,
						}), model.Fence{})
					if err != nil {
						return err
					}
					if !outcome.Settled || outcome.State != model.IntentSent {
						return fmt.Errorf("the intent settled %+v, want settled sent", outcome)
					}
					return nil
				},
			}
		},
	}
}

func (r *StoreWriterRig) GoingRecord() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "recordGoingRequest",
		Steps: []apitest.StoreStep{
			{
				Name: "the run's interaction node", Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the run's tuples", Order: apitest.TupleStep,
				Hold: holdTableWrites(r, "graph_tuples"), At: apitest.TupleAppendStatement,
				Takes: []apitest.TableLock{{Table: "graph_tuples", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the run's row", Order: apitest.ProjectionStep, Names: "the run's interaction node",
				Hold: holdTableWrites(r, "going_requests"), At: apitest.GoingRequestInsertStatement,
				Takes: []apitest.TableLock{{Table: "going_requests", Mode: apitest.RowExclusiveMode}},
			},
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			login := r.fresh("lockasker")
			asker := model.Actor{Kind: "user", ID: login}
			return apitest.StoreWriterRun{
				Made: graphstore.PersonNode(login, asker, time.Now().UTC(), graphstore.NoEvent),
				Write: func() error {
					_, err := api.ServerRecordGoingRequestForTest(r.Direct, ctx, asker, "LOCK", "What do the lock steps hold?")
					return err
				},
			}
		},
	}
}

func (r *StoreWriterRig) GoingFrame() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "appendGoingEvent",
		Steps: []apitest.StoreStep{
			{
				Name: "the run's interaction node", Order: apitest.NodeStep,
				Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run apitest.StoreWriterRun) {
					apitest.HoldRow(t, ctx, holder, `select 1 from graph_nodes where kind = 'interaction' and id = $1 for no key update`, run.Made.ID)
				},
				At:    graphstore.NodeRowLockSQL,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowShareMode}},
			},
			{
				Name: "the run's row", Order: apitest.ProjectionStep,
				Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run apitest.StoreWriterRun) {
					apitest.HoldRow(t, ctx, holder, `select 1 from going_requests where id = $1::uuid for update`, run.Made.ID)
				},
				At:    apiMoveGoing.GoingNextFrameForTest,
				Takes: []apitest.TableLock{{Table: "going_requests", Mode: apitest.RowShareMode}},
			},
			{
				Name: "the frame's value", Order: apitest.TupleStep,
				Hold: holdTableWrites(r, "graph_tuples"), At: apitest.FrameValueStatement,
				Takes: []apitest.TableLock{{Table: "graph_tuples", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the frame's row", Order: apitest.ProjectionStep, Names: "the run's interaction node",
				Hold: holdTableWrites(r, "going_events"), At: apitest.GoingEventInsertStatement,
				Takes: []apitest.TableLock{{Table: "going_events", Mode: apitest.RowExclusiveMode}},
			},
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			run, err := api.ServerRecordGoingRequestForTest(r.Direct, ctx, model.Actor{Kind: "user", ID: "alice"}, "LOCK", "Which frame do the lock steps hold?")
			if err != nil {
				t.Fatalf("record the run the frame is written of: %v", err)
			}
			return apitest.StoreWriterRun{
				Made: graphstore.Node{Kind: graphstore.KindInteraction, ID: run.ID},
				Write: func() error {
					_, err := apiMoveGoing.AppendGoingEventForTest(ctx, r.CallStore.Pool, run.ID, going.Text("A frame the lock steps hold."))
					return err
				},
			}
		},
	}
}

func (r *StoreWriterRig) GoingFrameOfARunWithNoNode() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "appendGoingEvent of a run with no node",
		Steps: []apitest.StoreStep{
			{
				Name: "the run's interaction node, which it finds missing", Order: apitest.NodeStep,
				Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ apitest.StoreWriterRun) {
					if _, err := holder.Exec(ctx, "lock table graph_nodes in exclusive mode"); err != nil {
						t.Fatalf("hold graph_nodes in exclusive mode: %v", err)
					}
				},
				At:    graphstore.NodeRowLockSQL,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowShareMode}},
			},
			{
				Name: "the run's row", Order: apitest.ProjectionStep,
				Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run apitest.StoreWriterRun) {
					apitest.HoldRow(t, ctx, holder, `select 1 from going_requests where id = $1::uuid for update`, run.Made.ID)
				},
				At:    apitest.RunRowReadStatement,
				Takes: []apitest.TableLock{{Table: "going_requests", Mode: apitest.RowShareMode}},
			},
			{
				Name: "the run's interaction node and its author's", Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the run's tuples", Order: apitest.TupleStep,
				Hold: holdTableWrites(r, "graph_tuples"), At: apitest.TupleAppendStatement,
				Takes: []apitest.TableLock{{Table: "graph_tuples", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the frame's row", Order: apitest.ProjectionStep, Names: "the run's interaction node and its author's",
				Hold: holdTableWrites(r, "going_events"), At: apitest.GoingEventInsertStatement,
				Takes: []apitest.TableLock{{Table: "going_events", Mode: apitest.RowExclusiveMode}},
			},
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			var id string
			if err := r.Database.Pool.QueryRow(ctx, `
				insert into going_requests (author, project, words, ends_at)
				values (jsonb_build_object('kind', 'user', 'id', $1::text), 'LOCK', 'Which node does the older pod''s run hold?',
				        now() + interval '1 hour')
				returning id::text
			`, r.fresh("lock-steps-older-pod-asker")).Scan(&id); err != nil {
				t.Fatalf("record a run as a pod of the release before: %v", err)
			}
			if _, err := r.Database.Pool.Exec(ctx, `
				insert into going_events (request_id, sequence, name, data) values ($1::uuid, 1, 'text', '{"text":"First "}'::jsonb)
			`, id); err != nil {
				t.Fatalf("store the older pod's frame of run %s: %v", id, err)
			}
			return apitest.StoreWriterRun{
				Made: graphstore.Node{Kind: graphstore.KindInteraction, ID: id},
				Write: func() error {
					sequence, err := apiMoveGoing.AppendGoingEventForTest(ctx, r.CallStore.Pool, id, going.Text("A frame of the older pod's run."))
					if err == nil && sequence != 2 {
						return fmt.Errorf("the frame took sequence %d, want 2, after the older pod's", sequence)
					}
					return err
				},
			}
		},
	}
}

func (r *StoreWriterRig) GoingRunGone() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "goRunGone",
		Steps: []apitest.StoreStep{
			{
				Name: "the run's interaction node", Order: apitest.NodeStep,
				Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run apitest.StoreWriterRun) {
					apitest.HoldRow(t, ctx, holder, `select 1 from graph_nodes where kind = 'interaction' and id = $1 for no key update`, run.Made.ID)
				},
				At:    graphstore.NodeRowLockSQL,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowShareMode}},
			},
			{
				Name: "the run's interaction node, written gone", Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the node's state tuple", Order: apitest.TupleStep,
				Hold: holdTableWrites(r, "graph_tuples"), At: apitest.KeptCauseMoveStatement,
				Takes: []apitest.TableLock{{Table: "graph_tuples", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the run's row", Order: apitest.ProjectionStep,
				Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run apitest.StoreWriterRun) {
					apitest.HoldRow(t, ctx, holder, `select 1 from going_requests where id = $1::uuid for update`, run.Made.ID)
				},
				At:    apitest.GoingRunDeleteStatement,
				Takes: []apitest.TableLock{{Table: "going_requests", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the run's frame's row", Order: apitest.ProjectionStep,
				Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run apitest.StoreWriterRun) {
					apitest.HoldRow(t, ctx, holder, `select 1 from going_events where request_id = $1::uuid and sequence = 1 for update`, run.Made.ID)
				},
				At:    apitest.GoingRunDeleteStatement,
				Takes: []apitest.TableLock{{Table: "going_events", Mode: apitest.RowExclusiveMode}},
			},
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			run, err := api.ServerRecordGoingRequestForTest(r.Direct, ctx, model.Actor{Kind: "user", ID: r.fresh("lock-steps-swept-asker")}, "LOCK",
				"Which run do the lock steps state gone?")
			if err != nil {
				t.Fatalf("record the run the sweep states gone: %v", err)
			}
			if _, err := apiMoveGoing.AppendGoingEventForTest(ctx, r.Database.Pool, run.ID, going.Text("A frame the sweep's cascade takes.")); err != nil {
				t.Fatalf("append the frame of run %s: %v", run.ID, err)
			}
			if _, err := r.Database.Pool.Exec(ctx, `
				update going_requests set created_at = now() - interval '61 minutes', ends_at = now() - interval '60 minutes'
				where id = $1::uuid
			`, run.ID); err != nil {
				t.Fatalf("date run %s an hour and a minute back: %v", run.ID, err)
			}
			return apitest.StoreWriterRun{
				Made: graphstore.Node{Kind: graphstore.KindInteraction, ID: run.ID},
				Write: func() error {
					done, err := apiMoveGoing.GoRunGoneForTest(ctx, r.CallStore.Pool, run.ID)
					if err == nil && (!apiMoveGoing.GoingRunGoneStatedForTest(&done) || !apiMoveGoing.GoingRunGoneRemovedForTest(&done)) {
						return fmt.Errorf("the sweep stated run %s gone %t and removed its rows %t, want both", run.ID, apiMoveGoing.GoingRunGoneStatedForTest(&done), apiMoveGoing.GoingRunGoneRemovedForTest(&done))
					}
					return err
				},
			}
		},
	}
}

func (r *StoreWriterRig) IssuePatchForRun() apitest.StoreWriter {
	event := r.eventAppendStep()
	event.Takes = append(event.Takes, apitest.TableLock{Table: "projects", Mode: apitest.RowShareMode})
	return apitest.StoreWriter{
		Name: "patchIssue under a run",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the issue's row", Order: apitest.ProjectionStep,
				Hold: holdTableWrites(r, "issues"), At: apitest.PatchRowStatement,
				Takes: []apitest.TableLock{{Table: "issues", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the issue's node", Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			event,
			r.tupleAppendStep(),
		},
		ProjectKeyShare: true,
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			login := r.fresh("lockpatcher")
			run, err := api.ServerRecordGoingRequestForTest(r.Direct, ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which labels do the lock steps hold?")
			if err != nil {
				t.Fatalf("record the run the PATCH is made for: %v", err)
			}
			apitest.RunWindowAhead(t, r.Database, run.ID)
			labels := []string{r.fresh("lock-label")}
			return apitest.StoreWriterRun{
				Made: graphstore.Node{Kind: graphstore.KindIssue, ID: r.Issue},
				Write: func() error {
					return apitest.StatusOrError(apitest.RequestForRun(t, r.call, http.MethodPatch, "/api/v2/issues/"+r.Issue,
						map[string]any{"labels": labels}, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

// NodeOperationUnsettle is a person's unsettle of a settled requirement through the node-operations
// route (conversationnodes.Apply): the issue's owner lock, then the issue's node row and the tuple
// append that states a node it makes (graphstore.TakeIssueNodes), then the requirement's row,
// which the op reads the node under (NodeRowLockSQL), then the write itself, whose node statement
// takes the issue's row again, beside the requirement's. The issue's node is written
// (RowExclusiveLock on graph_nodes) and the requirement's row only locked (RowShareLock), so the
// table locks show the order of the two rows.
func (r *StoreWriterRig) NodeOperationUnsettle() apitest.StoreWriter {
	var requirement string
	return apitest.StoreWriter{
		Name: "conversationnodes.Apply, an unsettle",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the issue's node", Order: apitest.NodeStep,
				Hold: apitest.HoldNodeRow(graphstore.KindIssue, &r.Issue), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the tuple append", Order: apitest.TupleStep,
				Hold: holdTableWrites(r, "graph_tuples"), At: apitest.TupleAppendStatement,
				Takes: []apitest.TableLock{{Table: "graph_tuples", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the requirement's node", Order: apitest.NodeStep,
				Hold: apitest.HoldNodeRow(graphstore.KindRequirement, &requirement), At: graphstore.NodeRowLockSQL,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowShareMode}},
			},
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			posted := apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v1/issues/"+r.Issue+"/comments",
				map[string]any{"body": r.fresh("What the requirement stands under")}, "alice")
			if posted.Code != http.StatusCreated {
				t.Fatalf("post the requirement's source: status=%d body=%s", posted.Code, posted.Body.String())
			}
			under := "dispatch://" + r.Issue + "/comment/" + apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, posted).ID
			created := apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v2/issues/"+r.Issue+"/node-operations", map[string]any{
				"ops": []map[string]any{{"op": "create", "kind": "requirement", "text": r.fresh("Writes keep their order"), "under": under}},
			}, "alice")
			if created.Code != http.StatusOK {
				t.Fatalf("write the settled requirement: status=%d body=%s", created.Code, created.Body.String())
			}
			address := apitest.DecodeBody[struct {
				Nodes []struct {
					Address string `json:"address"`
				} `json:"nodes"`
			}](t, created).Nodes[0].Address
			requirement = strings.TrimPrefix(address, "dispatch://requirement/")
			return apitest.StoreWriterRun{Write: func() error {
				return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodPost, "/api/v2/issues/"+r.Issue+"/node-operations",
					map[string]any{"ops": []map[string]any{{"op": "unsettle", "node": address}}}, "alice"), http.StatusOK)
			}}
		},
	}
}

func (r *StoreWriterRig) AskEditForRun() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "editAsk under a run",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the ask's words", Order: apitest.ProjectionStep,
				Hold: holdTableWrites(r, "asks"), At: apitest.AskWordsStatement,
				Takes: []apitest.TableLock{{Table: "asks", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the ask's node", Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			r.eventAppendStep(),
			r.tupleAppendStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			ask := apitest.CreateIssueAsk(t, r.Handler, r.Issue, r.fresh("Which words do the lock steps hold"))
			login := r.fresh("lockasker")
			run, err := api.ServerRecordGoingRequestForTest(r.Direct, ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which words of the ask do the lock steps hold?")
			if err != nil {
				t.Fatalf("record the run the ask's edit is made for: %v", err)
			}
			apitest.RunWindowAhead(t, r.Database, run.ID)
			question := r.fresh("Which words does the edit hold")
			return apitest.StoreWriterRun{
				Made: graphstore.Node{Kind: graphstore.KindAsk, ID: ask},
				Write: func() error {
					return apitest.StatusOrError(apitest.RequestForRun(t, r.call, http.MethodPatch, "/api/v1/asks/"+ask,
						map[string]any{"question": question}, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

func (r *StoreWriterRig) CommentEditForRun() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "editComment under a run",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the comment's words", Order: apitest.ProjectionStep,
				Hold: holdTableWrites(r, "comments"), At: apitest.CommentWordsStatement,
				Takes: []apitest.TableLock{{Table: "comments", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the comment's node", Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			r.eventAppendStep(),
			r.tupleAppendStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			login := r.fresh("lockcommenter")
			written := apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v1/issues/"+r.Issue+"/comments",
				map[string]any{"body": "A remark whose words the lock steps edit."}, login)
			if written.Code != http.StatusCreated {
				t.Fatalf("write the comment the edit is made of: status=%d body=%s", written.Code, written.Body.String())
			}
			comment := apitest.DecodeBody[apitest.WrittenRecord](t, written).ID
			run, err := api.ServerRecordGoingRequestForTest(r.Direct, ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which words of the comment do the lock steps hold?")
			if err != nil {
				t.Fatalf("record the run the comment's edit is made for: %v", err)
			}
			apitest.RunWindowAhead(t, r.Database, run.ID)
			body := r.fresh("The words the edit holds")
			return apitest.StoreWriterRun{
				Made: graphstore.Node{Kind: graphstore.KindComment, ID: comment},
				Write: func() error {
					return apitest.StatusOrError(apitest.RequestForRun(t, r.call, http.MethodPatch, "/api/v1/comments/"+comment,
						map[string]any{"body": body}, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

func (r *StoreWriterRig) MessageEditForRun() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "editMessage under a run",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the message's words", Order: apitest.ProjectionStep,
				Hold: holdTableWrites(r, "messages"), At: apitest.MessageWordsStatement,
				Takes: []apitest.TableLock{{Table: "messages", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the message's node", Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			r.eventAppendStep(),
			r.tupleAppendStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			login := r.fresh("lockmessager")
			message := apitest.CreateIssueMessage(t, r.Handler, r.Issue, map[string]any{"body": "A message whose words the lock steps edit."}, login)
			run, err := api.ServerRecordGoingRequestForTest(r.Direct, ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which words of the message do the lock steps hold?")
			if err != nil {
				t.Fatalf("record the run the message's edit is made for: %v", err)
			}
			apitest.RunWindowAhead(t, r.Database, run.ID)
			body := r.fresh("The words the message's edit holds")
			return apitest.StoreWriterRun{
				Made: graphstore.Node{Kind: graphstore.KindMessage, ID: message.ID},
				Write: func() error {
					return apitest.StatusOrError(apitest.RequestForRun(t, r.call, http.MethodPatch, "/api/v1/messages/"+message.ID,
						map[string]any{"body": body}, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

func (r *StoreWriterRig) CommentDeleteForRun() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "deleteComment under a run",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the comment's clear", Order: apitest.ProjectionStep,
				Hold: holdTableWrites(r, "comments"), At: apitest.CommentClearStatement,
				Takes: []apitest.TableLock{{Table: "comments", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the comment's node", Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			r.eventAppendStep(),
			r.tupleAppendStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			login := r.fresh("lockdeleter")
			written := apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v1/issues/"+r.Issue+"/comments",
				map[string]any{"body": "A remark the lock steps delete."}, login)
			if written.Code != http.StatusCreated {
				t.Fatalf("write the comment the delete is made of: status=%d body=%s", written.Code, written.Body.String())
			}
			comment := apitest.DecodeBody[apitest.WrittenRecord](t, written).ID
			run, err := api.ServerRecordGoingRequestForTest(r.Direct, ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which comment do the lock steps delete?")
			if err != nil {
				t.Fatalf("record the run the comment's delete is made for: %v", err)
			}
			apitest.RunWindowAhead(t, r.Database, run.ID)
			return apitest.StoreWriterRun{
				Made: graphstore.Node{Kind: graphstore.KindComment, ID: comment},
				Write: func() error {
					return apitest.StatusOrError(apitest.RequestForRun(t, r.call, http.MethodDelete, "/api/v1/comments/"+comment, nil, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

func (r *StoreWriterRig) MessageDeleteForRun() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "deleteMessage under a run",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the message's clear", Order: apitest.ProjectionStep,
				Hold: holdTableWrites(r, "messages"), At: apitest.MessageClearStatement,
				Takes: []apitest.TableLock{{Table: "messages", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the message's node", Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			r.eventAppendStep(),
			r.tupleAppendStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			login := r.fresh("lockunsender")
			message := apitest.CreateIssueMessage(t, r.Handler, r.Issue, map[string]any{"body": "A message the lock steps delete."}, login)
			run, err := api.ServerRecordGoingRequestForTest(r.Direct, ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which message do the lock steps delete?")
			if err != nil {
				t.Fatalf("record the run the message's delete is made for: %v", err)
			}
			apitest.RunWindowAhead(t, r.Database, run.ID)
			return apitest.StoreWriterRun{
				Made: graphstore.Node{Kind: graphstore.KindMessage, ID: message.ID},
				Write: func() error {
					return apitest.StatusOrError(apitest.RequestForRun(t, r.call, http.MethodDelete, "/api/v1/messages/"+message.ID, nil, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

func (r *StoreWriterRig) AskFollow() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "the ask follow route",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			apitest.FollowNodeStep("the follower's node"),
			r.eventAppendStep(),
			r.tupleAppendStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			session := r.usedSession(t, ctx, "lock-steps-follower")
			actor := model.Actor{Kind: "session", ID: session}
			return apitest.StoreWriterRun{
				Made: graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				Write: func() error {
					return apitest.StatusOrError(apitest.SessionRequest(t, r.call, http.MethodPut, "/api/v1/asks/"+r.ask+"/followers/"+session,
						map[string]any{"actor": map[string]any{"kind": "session", "id": session}}), http.StatusNoContent)
				},
			}
		},
	}
}

func (r *StoreWriterRig) AskCreate() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "the ask create",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the asker's node", Order: apitest.NodeStep,
				Hold: apitest.HoldNewNode, At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			r.eventAppendStep(),
			r.tupleAppendStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			session := r.usedSession(t, ctx, "lock-steps-asker")
			actor := model.Actor{Kind: "session", ID: session}
			return apitest.StoreWriterRun{
				Made: graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				Write: func() error {
					return apitest.StatusOrError(apitest.SessionRequest(t, r.call, http.MethodPost, "/api/v1/issues/"+r.Issue+"/asks",
						map[string]any{"question": "Which way do the lock steps run?", "actor": map[string]any{"kind": "session", "id": session}}),
						http.StatusCreated)
				},
			}
		},
	}
}

func (r *StoreWriterRig) ApprovalRetry() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "an approval request on a retry",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			apitest.FollowNodeStep("the requester's node"),
			r.eventAppendStep(),
			r.tupleAppendStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			session := r.usedSession(t, ctx, "lock-steps-requester")
			actor := model.Actor{Kind: "session", ID: session}
			return apitest.StoreWriterRun{
				Made: graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				Write: func() error {
					return apitest.StatusOrError(apitest.SessionRequest(t, r.call, http.MethodPost, "/api/v1/artifacts/"+r.spec+"/approval-requests",
						map[string]any{"actor": map[string]any{"kind": "session", "id": session}}), http.StatusOK)
				},
			}
		},
	}
}

func (r *StoreWriterRig) ApprovalFollowerRetry() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "an approval request on a retry by a follower",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			{
				Name: "the tuple append", Order: apitest.TupleStep,
				Hold: holdTableWrites(r, "graph_tuples"), At: apitest.TupleAppendStatement,
				Takes: []apitest.TableLock{{Table: "graph_tuples", Mode: apitest.RowExclusiveMode}},
			},
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			session := r.fresh("lock-steps-follower-requester")
			actor := model.Actor{Kind: "session", ID: session}
			renew := func(handler http.Handler) error {
				return apitest.StatusOrError(apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+r.spec+"/approval-requests",
					map[string]any{"actor": map[string]any{"kind": "session", "id": session}}), http.StatusOK)
			}
			if err := renew(r.Handler); err != nil {
				t.Fatalf("make %s a follower of the approval request: %v", session, err)
			}
			return apitest.StoreWriterRun{
				Made:  graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				Write: func() error { return renew(r.call) },
			}
		},
	}
}

func (r *StoreWriterRig) ApprovalHandBack() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "an approval request handed back",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
			r.eventAppendStep(),
			{
				Name: "the requester's node", Order: apitest.NodeStep, Caused: true,
				Hold: apitest.HoldNewNode, At: apitest.FollowStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}, {Table: "graph_tuples", Mode: apitest.RowExclusiveMode}},
			},
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			session := r.usedSession(t, ctx, "lock-steps-requester")
			apitest.Created(t, "write the version that moves the approval request to its agent", apitest.DispatchRequest(t, r.Handler, http.MethodPost,
				"/api/v1/issues/"+r.Issue+"/artifacts", map[string]any{
					"name": "spec.md", "content": "# Spec\n\nWhat the writers write, as " + session + " reads it.\n",
					"precondition": apitest.UploadBase(t, r.Handler, r.spec),
				}, "alice"))
			actor := model.Actor{Kind: "session", ID: session}
			return apitest.StoreWriterRun{
				Made: graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				Write: func() error {
					return apitest.StatusOrError(apitest.SessionRequest(t, r.call, http.MethodPost, "/api/v1/artifacts/"+r.spec+"/approval-requests",
						map[string]any{"actor": map[string]any{"kind": "session", "id": session}}), http.StatusCreated)
				},
			}
		},
	}
}

func (r *StoreWriterRig) DocumentUpload() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "storeArtifact creating a document", ProjectKeyShare: true,
		Steps: append(append([]apitest.StoreStep{apitest.OwnerLockStep(store.IssueOwner(r.Issue))},
			r.ObjectNodeSteps("the document", "artifacts", "insert into artifacts (")[:2]...),
			r.newFenceStep(),
			r.heldBlockNodesStep(),
			r.blockRowsStep(),
			r.eventAppendStep(),
			r.blockTuplesStep(),
		),
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			name := r.fresh("Lock steps upload")
			return apitest.StoreWriterRun{
				Made: r.heldBlockNode(graphstore.ArtifactRefKey(r.Issue, "", "", model.ArtifactSlug(name))),
				Write: func() error {
					return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodPost, "/api/v1/issues/"+r.Issue+"/artifacts", map[string]any{
						"name": name, "content": "# " + name + "\n\n" + apitest.HeldBlockMarkdown("What the upload indexes."),
					}, "alice"), http.StatusCreated)
				},
			}
		},
	}
}

func (r *StoreWriterRig) DocumentEdit() apitest.StoreWriter {
	return apitest.StoreWriter{
		Name: "commitArtifactVersionEvent after an edit",
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.ArtifactOwner(r.Document)),
			{
				Name: "the revision fence", Order: apitest.FenceStep,
				Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ apitest.StoreWriterRun) {
					apitest.HoldRow(t, ctx, holder, `select 1 from document_block_versions where artifact_id = $1::uuid for no key update`, r.Document)
				},
				At:    apitest.VersionStatement,
				Takes: []apitest.TableLock{{Table: "document_block_versions", Mode: apitest.RowExclusiveMode}},
			},
			r.blockNodesStep(),
			r.blockRowsStep(),
			r.eventAppendStep(),
			r.blockTuplesStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			paragraph := r.fresh("A paragraph the lock steps edit adds, number")
			return apitest.StoreWriterRun{Write: func() error {
				return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodPost, "/api/v1/artifacts/"+r.Document+"/edits", map[string]any{
					"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": paragraph + "."}},
				}, "alice"), http.StatusOK)
			}}
		},
	}
}

func (r *StoreWriterRig) IssueCreate() apitest.StoreWriter {
	const nodes = "the issue's and its spec's nodes"
	return apitest.StoreWriter{
		Name: "createIssue", ProjectOwner: true,
		Steps: []apitest.StoreStep{
			apitest.OwnerLockStep(store.ProjectOwner(r.project)),
			{
				Name: nodes, Order: apitest.NodeStep,
				Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
				Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the issue's row", Order: apitest.ProjectionStep, Names: nodes,
				Hold: holdTableWrites(r, "issues"), At: "insert into issues (",
				Takes: []apitest.TableLock{{Table: "issues", Mode: apitest.RowExclusiveMode}},
			},
			{
				Name: "the spec's row", Order: apitest.ProjectionStep, Names: nodes,
				Hold: holdTableWrites(r, "artifacts"), At: "insert into artifacts (",
				Takes: []apitest.TableLock{{Table: "artifacts", Mode: apitest.RowExclusiveMode}},
			},
			r.newFenceStep(),
			r.heldBlockNodesStep(),
			r.blockRowsStep(),
			r.eventAppendStep(),
			r.blockTuplesStep(),
		},
		Ready: func(t *testing.T, ctx context.Context) apitest.StoreWriterRun {
			title := r.fresh("The lock steps of a created issue")
			var next int
			if err := r.Database.Pool.QueryRow(ctx, `select next_number from projects where key = $1`, r.project).Scan(&next); err != nil {
				t.Fatalf("read the number project %s gives its next issue: %v", r.project, err)
			}
			key := fmt.Sprintf("%s-%d", r.project, next)
			return apitest.StoreWriterRun{
				Made: r.heldBlockNode(graphstore.ArtifactRefKey(key, r.project, "", "spec")),
				Write: func() error {
					return apitest.StatusOrError(apitest.DispatchRequest(t, r.call, http.MethodPost, "/api/v2/issues", map[string]any{
						"project": r.project, "title": title, "spec": "# Spec\n\n" + apitest.HeldBlockMarkdown("What "+title+" holds."), "force": true,
					}, "alice"), http.StatusCreated)
				},
			}
		},
	}
}

func (r *StoreWriterRig) settleSteps() []apitest.StoreStep {
	return []apitest.StoreStep{
		apitest.OwnerLockStep(store.IssueOwner(r.Issue)),
		r.eventAppendStep(),
		{
			Name: "the session's node", Order: apitest.NodeStep, Caused: true,
			Hold: apitest.HoldNewNode, At: apitest.ArmsStatement,
			Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}, {Table: "graph_tuples", Mode: apitest.RowExclusiveMode}},
		},
	}
}

func (r *StoreWriterRig) eventAppendStep() apitest.StoreStep {
	return apitest.StoreStep{
		Name: "the event", Order: apitest.EventStep,
		Hold: holdTableWrites(r, "events"), At: apitest.EventAppendStatement,
		Takes: []apitest.TableLock{{Table: "events", Mode: apitest.RowExclusiveMode}},
	}
}

func (r *StoreWriterRig) tupleAppendStep() apitest.StoreStep {
	return apitest.StoreStep{
		Name: "the tuple append", Order: apitest.TupleStep, Caused: true,
		Hold: holdTableWrites(r, "graph_tuples"), At: apitest.TupleAppendStatement,
		Takes: []apitest.TableLock{{Table: "graph_tuples", Mode: apitest.RowExclusiveMode}},
	}
}

func (r *StoreWriterRig) newFenceStep() apitest.StoreStep {
	return apitest.StoreStep{
		Name: "the revision fence", Order: apitest.FenceStep,
		Hold: holdTableWrites(r, "document_block_versions"), At: apitest.VersionStatement,
		Takes: []apitest.TableLock{{Table: "document_block_versions", Mode: apitest.RowExclusiveMode}},
	}
}

func (r *StoreWriterRig) blockNodesStep() apitest.StoreStep {
	return apitest.StoreStep{
		Name: "the block nodes", Order: apitest.NodeStep, Fenced: true,
		Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
		Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
	}
}

func (r *StoreWriterRig) heldBlockNodesStep() apitest.StoreStep {
	step := r.blockNodesStep()
	step.Hold = apitest.HoldNewNode
	return step
}

func (r *StoreWriterRig) heldBlockNode(refKey string) graphstore.Node {
	return graphstore.Node{
		Kind: refs.BlockNodeKind, ID: refKey + "#" + apitest.HeldBlockID, Supertag: refs.BlockSupertag,
		Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: r.project,
		MadeAt: time.Now().UTC(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
	}
}

func (r *StoreWriterRig) blockRowsStep() apitest.StoreStep {
	return apitest.StoreStep{
		Name: "the block rows", Order: apitest.ProjectionStep, Names: "the block nodes", Fenced: true,
		Hold: holdTableWrites(r, "document_blocks"), At: apitest.BlockRowStatement,
		Takes: []apitest.TableLock{{Table: "document_blocks", Mode: apitest.RowExclusiveMode}},
	}
}

func (r *StoreWriterRig) blockTuplesStep() apitest.StoreStep {
	step := r.tupleAppendStep()
	step.Name = "the block index's tuple append"
	step.Fenced = true
	return step
}

func holdTableWrites(r *StoreWriterRig, table string) func(t *testing.T, ctx context.Context, holder pgx.Tx, run apitest.StoreWriterRun) {
	return func(t *testing.T, ctx context.Context, holder pgx.Tx, _ apitest.StoreWriterRun) {
		t.Helper()
		key := 1_150_000_000 + apitest.GateKeys.Add(1)
		trigger := fmt.Sprintf(`create trigger lock_steps_gate_%d before insert or update or delete on %s for each statement execute function lock_steps_gate('%d')`,
			key, table, key)
		for _, statement := range []string{apitest.GateFunction, trigger} {
			if _, err := r.Database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("make the gate of the writes of %s: %v", table, err)
			}
		}
		if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, key); err != nil {
			t.Fatalf("hold the writes of %s: %v", table, err)
		}
	}
}

func RequireEachStepIsWaitedAtInTurn(t *testing.T, ctx context.Context, rig *StoreWriterRig, writer apitest.StoreWriter) {
	t.Helper()
	first := apitest.FirstTakers(writer.Steps)
	for index, step := range writer.Steps {
		run := writer.Ready(t, ctx)
		holder, release := rig.beginHolder(t, ctx)
		step.Hold(t, ctx, holder, run)
		backend := apitest.SingleConnectionBackend(t, ctx, rig.CallStore)
		done := make(chan error, 1)
		go func() { done <- run.Write() }()
		rig.waitQueued(t, holder, backend, done, writer.Name+" held at "+step.Name)

		running, err := rig.runningStatement(ctx, backend)
		if err != nil {
			t.Fatal(err)
		}
		held := rig.LocksHeld(t, ctx, backend)
		t.Logf("held at %s, %s waits at: %s", step.Name, writer.Name, running)
		t.Logf("held at %s, %s holds: %v", step.Name, writer.Name, held)
		if !strings.HasPrefix(running, apitest.NormalizedStatement(step.At)) {
			t.Errorf("%s held at %s waits at %q, which is not the statement that takes %s (%q)",
				writer.Name, step.Name, running, step.Name, step.At)
		}
		for position, other := range writer.Steps {
			for _, lock := range other.Takes {
				if first[lock] != position || position == index {
					continue
				}
				switch {
				case position < index && !slices.Contains(held, lock):
					t.Errorf("%s held at %s holds no %s, which %s takes, an earlier step: it reached %s before it took %s (it holds %v)",
						writer.Name, step.Name, lock, other.Name, step.Name, other.Name, held)
				case position > index:
					if !apitest.ParseTimeMode(lock.Mode) && slices.Contains(held, lock) {
						t.Errorf("%s held at %s already holds %s, which %s takes, a later step: it took %s before %s (it holds %v)",
							writer.Name, step.Name, lock, other.Name, other.Name, step.Name, held)
					}
					// The rows of a table this step or an earlier one takes may be that step's, which
					// this read cannot tell apart; the later step's own table lock, above, still shows
					// whether it came early.
					if locked := rig.rowsLocked(t, ctx, backend, lock.Table); len(locked) > 0 && !takesTable(writer.Steps[:index+1], lock.Table) {
						t.Errorf("%s held at %s has locked rows %v of %s, which %s takes, a later step: it took %s before %s",
							writer.Name, step.Name, locked, lock.Table, other.Name, other.Name, step.Name)
					}
				}
			}
		}
		if !writer.ProjectOwner && !writer.ProjectKeyShare {
			if locked := rig.rowsLocked(t, ctx, backend, "projects"); len(locked) > 0 {
				t.Errorf("%s held at %s has locked projects rows %v: it took the project of its event, which an issue's or a document's event does not name",
					writer.Name, step.Name, locked)
			}
		}
		release()
		if err := testwait.Receive(t, fmt.Sprintf("%s to commit once let go at %s", writer.Name, step.Name), done); err != nil {
			t.Fatalf("%s, once let go at %s: %v", writer.Name, step.Name, err)
		}
		storetest.RequireNoMarkedCause(t, rig.Database, writer.Name+" let go at "+step.Name)
	}
}

// takesTable reports whether one of steps takes a lock on table.
func takesTable(steps []apitest.StoreStep, table string) bool {
	return slices.ContainsFunc(steps, func(step apitest.StoreStep) bool {
		return slices.ContainsFunc(step.Takes, func(lock apitest.TableLock) bool { return lock.Table == table })
	})
}

func (r *StoreWriterRig) rowsLocked(t *testing.T, ctx context.Context, backend uint32, table string) []string {
	t.Helper()
	rows, err := r.Database.Pool.Query(ctx, `select locked.ctid::text from `+pgx.Identifier{table}.Sanitize()+` locked
		where locked.xmax::text = (select backend_xid::text from pg_stat_activity where pid = $1)
		order by 1`, backend)
	if err != nil {
		t.Fatalf("read the rows of %s backend %d has locked: %v", table, backend, err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the rows of %s backend %d has locked: %v", table, backend, err)
	}
	return locked
}

type StoreWriterRig struct {
	Handler   http.Handler
	Database  *store.Store
	Served    *api.ServerForTest
	Broker    *ciphertokentest.StubBroker
	call      http.Handler
	Direct    *api.ServerForTest
	CallStore *store.Store
	project   string
	Issue     string
	spec      string
	Document  string
	mentioned string
	message   model.Message
	ask       string
	named     int
}

func NewStoreWriterRig(t *testing.T) *StoreWriterRig {
	t.Helper()
	return NewStoreWriterRigServing(t, nil)
}

func NewStoreWriterRigServing(t *testing.T, register RegisterServer) *StoreWriterRig {
	t.Helper()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"lock-steps-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	broker := ciphertokentest.NewStubBroker(t)
	handler, database, deps, served := NewRegisteredTestServer(t, TestServerOptions{
		EnvoyURL: listener.URL, DocumentClock: clocktest.New(time.Now()), BrokerTokens: apitest.StubBrokerTokens(t, broker),
		Register: register,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "LOCK", "The store writers' lock steps", "# Spec\n\nWhat the writers write.\n")
	document := CreateProjectDocument(t, handler, "LOCK", "Lock steps", "# Lock steps\n\nWhat the writers write.\n")
	rig := &StoreWriterRig{
		Handler: handler, Database: database, Served: served, Broker: broker,
		project: "LOCK", Issue: issue.Key, spec: issue.PrimaryArtifactID, Document: document.ID,
	}

	rig.CallStore = storetest.SingleConnection(t, database)
	callDeps := deps
	callDeps.Store = rig.CallStore
	call := http.NewServeMux()
	testcleanup.Add(t, api.Register(call, t.Context(), callDeps).Wait)
	rig.call = call
	rig.Direct = DirectServer(callDeps)

	mentioned := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, rig.Issue, map[string]any{
		"body": "Can this ship, @s1?", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	rig.mentioned = mentioned.ID
	rig.message = apitest.CreateIssueMessage(t, handler, rig.Issue, map[string]any{
		"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
	}, "alice")
	rig.SettleIntents(t, mentioned.ID, rig.message.ID)
	SettledCommentDeliveries(t, database, mentioned.ID)
	rig.ask = apitest.DecodeBody[model.Ask](t, apitest.Created(t, "open the ask the follows follow", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+rig.Issue+"/asks", map[string]any{"question": "Who follows the lock steps?"}, "alice"))).ID
	apitest.Created(t, "request the approval of the spec the renewals renew", apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+rig.spec+"/approval-requests", map[string]any{"actor": apitest.SessionActor()}))
	return rig
}

func (r *StoreWriterRig) SettleIntents(t *testing.T, posts ...string) {
	t.Helper()
	RelaySeededIntents(t, r.Served, r.Database, posts...)
}

func (r *StoreWriterRig) fresh(prefix string) string {
	r.named++
	return fmt.Sprintf("%s-%d", prefix, r.named)
}

func (r *StoreWriterRig) usedSession(t *testing.T, ctx context.Context, prefix string) string {
	t.Helper()
	session := r.fresh(prefix)
	if _, err := store.RecordSessionUse(ctx, r.Database.Pool, store.SessionUse{Session: session}); err != nil {
		t.Fatalf("record the first use of %s: %v", session, err)
	}
	return session
}

func (r *StoreWriterRig) beginHolder(t *testing.T, ctx context.Context) (pgx.Tx, func()) {
	t.Helper()
	holder, err := r.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a holder: %v", err)
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		_ = holder.Rollback(context.Background())
	}
	testcleanup.Add(t, release)
	return holder, release
}

func (r *StoreWriterRig) waitQueued(t *testing.T, holder pgx.Tx, backend uint32, done <-chan error, what string) {
	t.Helper()
	var answer error
	answered := false
	ctx := testwait.ReadingContext(t)
	testwait.Until(t, what+" to queue behind the hold", func() (string, bool) {
		select {
		case answer = <-done:
			answered = true
			return "answered", true
		default:
		}
		queued, err := storetest.QueuedBehind(ctx, holder, backend)
		if err != nil {
			return err.Error(), false
		}
		if queued {
			return "queued", true
		}
		running, err := r.runningStatement(ctx, backend)
		if errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("%s: %v", what, err)
		}
		if err != nil {
			return err.Error(), false
		}
		return "it runs " + running, false
	})
	if answered {
		t.Fatalf("%s finished without waiting there: %v", what, answer)
	}
}

func (r *StoreWriterRig) runningStatement(ctx context.Context, backend uint32) (string, error) {
	var query string
	if err := r.Database.Pool.QueryRow(ctx,
		`select query from pg_stat_activity where pid = $1`, backend).Scan(&query); err != nil {
		return "", fmt.Errorf("read the statement backend %d runs: %w", backend, err)
	}
	return apitest.NormalizedStatement(query), nil
}

func (r *StoreWriterRig) LocksHeld(t *testing.T, ctx context.Context, backend uint32) []apitest.TableLock {
	t.Helper()
	rows, err := r.Database.Pool.Query(ctx, `
		select distinct c.relname::text, l.mode from pg_locks l
		join pg_class c on c.oid = l.relation
		where l.pid = $1 and l.granted and l.locktype = 'relation' and c.relkind in ('r', 'p')
			and l.mode <> 'AccessShareLock'
		order by 1, 2`, backend)
	if err != nil {
		t.Fatalf("read the locks backend %d holds: %v", backend, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (apitest.TableLock, error) {
		var lock apitest.TableLock
		err := row.Scan(&lock.Table, &lock.Mode)
		return lock, err
	})
	if err != nil {
		t.Fatalf("read the locks backend %d holds: %v", backend, err)
	}
	return held
}

func (r *StoreWriterRig) askRowWrittenStep() apitest.StoreStep {
	return apitest.StoreStep{
		Name: "the ask's row written", Order: apitest.ProjectionStep,
		Hold: holdTableWrites(r, "asks"), At: apitest.SettledRowStatement,
		Takes: []apitest.TableLock{{Table: "asks", Mode: apitest.RowExclusiveMode}},
	}
}

func (r *StoreWriterRig) patchIssueSteps(issue *string) []apitest.StoreStep {
	return []apitest.StoreStep{apitest.RunOwnerLockStep(issue), r.askRowWrittenStep(), r.eventAppendStep(), r.plainTupleAppendStep()}
}

func (r *StoreWriterRig) plainTupleAppendStep() apitest.StoreStep {
	step := r.tupleAppendStep()
	step.At = apitest.PlainTupleAppendStatement
	return step
}

func (r *StoreWriterRig) ObjectNodeSteps(object, table, insert string) []apitest.StoreStep {
	node := object + "'s node"
	return []apitest.StoreStep{
		{
			Name: node, Order: apitest.NodeStep,
			Hold: holdTableWrites(r, "graph_nodes"), At: apitest.NodeWriteStatement,
			Takes: []apitest.TableLock{{Table: "graph_nodes", Mode: apitest.RowExclusiveMode}},
		},
		{
			Name: object + "'s row", Order: apitest.ProjectionStep, Names: node,
			Hold: holdTableWrites(r, table), At: insert,
			Takes: []apitest.TableLock{{Table: table, Mode: apitest.RowExclusiveMode}},
		},
		r.eventAppendStep(),
		r.tupleAppendStep(),
	}
}
