package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func priorityRecomputeRouteTemplate(databaseURL string) error {
	ctx := context.Background()
	db, err := store.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer db.Pool.Close()
	if err := db.MigrateThrough(ctx, 20261212195309); err != nil {
		return err
	}
	if _, err := db.Pool.Exec(ctx, `insert into people(email,member_kind) values ('alice','full');
		insert into projects(key,name,owner) values ('ACME','ACME','alice'),('BETA','BETA','alice');
		insert into issues(key,project_key,number,title,parent_key,created_by,rank) values
		('ACME-1','ACME',1,'Root',null,'{"kind":"user","id":"alice"}','a0'),
		('BETA-1','BETA',1,'Leaf','ACME-1','{"kind":"user","id":"alice"}','a0'),
		('BETA-2','BETA',2,'Other',null,'{"kind":"user","id":"alice"}','a0')`); err != nil {
		return err
	}
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		at := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
		if err := prioritystore.Create(ctx, tx, "route-priority", prioritystore.Attributes{Title: "Route priority", Rank: "a0"}, by, at); err != nil {
			return err
		}
		return prioritystore.Advance(ctx, tx, "ACME-1", "route-priority", by, at)
	}); err != nil {
		return err
	}
	_, err = db.Pool.Exec(ctx, `update priority_members_fill set done=true;update priority_members_fields_fill set done=true;update priority_members_order_fill set done=true`)
	return err
}

type priorityRouteAnswer struct {
	status     int
	header     http.Header
	body       []byte
	statements []string
}

var priorityRouteTime = regexp.MustCompile(`"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+(?:Z|[+-][0-9]{2}:[0-9]{2})"`)

func priorityRouteBody(body []byte) []byte {
	matches := priorityRouteTime.FindAllString(string(body), -1)
	sort.Strings(matches)
	matches = slices.Compact(matches)
	text := string(body)
	for i, stamp := range matches {
		text = strings.ReplaceAll(text, stamp, fmt.Sprintf("\"database-time-rank-%d\"", i))
	}
	return []byte(text)
}

func priorityRouteAnswersEqual(a, b priorityRouteAnswer) bool {
	return a.status == b.status && fmt.Sprint(a.header) == fmt.Sprint(b.header) && bytes.Equal(priorityRouteBody(a.body), priorityRouteBody(b.body)) && slices.Equal(a.statements, b.statements)
}

func priorityProjectRecomputeRouteStatements(t *testing.T) {
	t.Helper()
	for _, private := range []bool{false, true} {
		for _, route := range []struct {
			name, target, key string
			patch             map[string]any
		}{
			{"reparent", "/api/v1/issues/BETA-1", "BETA-1", map[string]any{"parent": "BETA-2"}},
			{"advances", "/api/v1/issues/BETA-2", "BETA-2", map[string]any{"advances": []string{"route-priority"}}},
		} {
			t.Run(fmt.Sprintf("private=%t/%s", private, route.name), func(t *testing.T) {
				run := func(head bool) priorityRouteAnswer {
					db := storetest.OpenFrom(t, "priority routes before chain copies at 20261212195309", priorityRecomputeRouteTemplate)
					if head {
						if err := db.Migrate(t.Context()); err != nil {
							t.Fatal(err)
						}
						priorityProjectDriveExec(t, db, `update priority_member_projects_fill set migration_xid='0'::xid8`)
						if _, err := db.FillPriorityMemberProjects(t.Context()); err != nil {
							t.Fatal(err)
						}
						drainPriorityProjectsForAPI(t, db)
					}
					if private {
						priorityProjectDriveExec(t, db, `update projects set visibility='private' where key='ACME'`)
					}
					trace := &storetest.StatementRecorder{}
					s := newRLSServer(t, db, rlsServerConfig{requestTracer: trace})
					s.awaitWork(t)
					before := len(trace.Statements())
					response := s.asOK(t, rlsOwner, http.MethodPatch, route.target, route.patch, http.StatusOK)
					sent := trace.Statements()[before:]
					if head {
						var owed bool
						if err := db.Pool.QueryRow(t.Context(), `select exists(select from priority_member_projects_owed where issue_key=$1)`, route.key).Scan(&owed); err != nil {
							t.Fatal(err)
						}
						if !owed {
							t.Fatal("the route's real recompute did not owe its root")
						}
						var rewritten int64
						for {
							var pending bool
							if err := db.Pool.QueryRow(t.Context(), `select exists(select from priority_member_projects_owed)`).Scan(&pending); err != nil {
								t.Fatal(err)
							}
							if !pending {
								break
							}
							n, err := db.DrainPriorityMemberProjects(t.Context())
							if err != nil {
								t.Fatal(err)
							}
							rewritten += n
						}
						if rewritten != 0 {
							t.Fatalf("a route's already-right copies needed %d rewrites", rewritten)
						}
					}
					return priorityRouteAnswer{response.Code, response.Header().Clone(), slices.Clone(response.Body.Bytes()), sent}
				}
				base, control := run(false), run(false)
				if !priorityRouteAnswersEqual(base, control) {
					t.Fatalf("base/base route comparison is unstable:\n%+v\n%+v", base, control)
				}
				head := run(true)
				if !priorityRouteAnswersEqual(base, head) {
					t.Fatalf("chain-copy upkeep changed the route's response or request SQL:\nbase=%+v\nhead=%+v", base, head)
				}
				mutated := head
				mutated.body = regexp.MustCompile(`"title":"[^"]*"`).ReplaceAll(head.body, []byte(`"title":"Changed control"`))
				if bytes.Equal(mutated.body, head.body) || priorityRouteAnswersEqual(base, mutated) {
					t.Fatal("a changed response field escaped the route comparator")
				}
			})
		}
	}
}
