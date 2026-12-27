package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestLegionLiveMetadataDoesNotDependOnHiddenIssues(t *testing.T) {
	t.Parallel()
	t.Run("scoped_readers", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob", "carol@example.com")
		clock := clocktest.New(noonToday())
		rig := newLiveSocketRig(t, testServerOptions{
			store: database, clock: clock,
			liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		}, nil)
		hub := rig.hubOnClock(clock)
		visibleP1 := createPlainIssue(t, rig.handler, "OPEN")
		visibleP0 := createProjectIssue(t, rig.handler, "OPEN", "Visible P0", "Plan")
		hiddenP0 := createPlainIssue(t, rig.handler, "VAULT")
		setIssuePriority(t, rig.handler, visibleP1, 1)
		setIssuePriority(t, rig.handler, visibleP0, 0)
		setIssuePriority(t, rig.handler, hiddenP0, 0)
		hideSocketProject(t, rig)
		seedMember(t, database, rig.served.deps, "carol@example.com", "restricted", "OPEN")
		nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.example:13370")
		readAt := clock.Now().Add(-(legion.ReadRetention + time.Hour)).Truncate(time.Microsecond)
		seedLegionRead(t, database, "OPEN", readAt.Add(-time.Hour), "")
		seedLegionRead(t, database, "OPEN", readAt, "")
		for i, key := range []string{visibleP1, visibleP0, hiddenP0} {
			seedLegionObservation(t, database, "OPEN", key, legion.FieldPhase, `"implementing"`, readAt)
			seedLegionObservation(t, database, "OPEN", key, legion.FieldSlot, fmt.Sprintf("%d", i), readAt)
		}
		admission := fmt.Sprintf(`{"cap":2,"p0Holders":2,"active":[%q,%q,%q],"trees":[%q,%q,%q]}`,
			visibleP1, visibleP0, hiddenP0, visibleP1, visibleP0, hiddenP0)
		seedLegionObservation(t, database, "OPEN", legion.AdmissionKey, legion.FieldAdmission, admission, readAt)

		type page struct {
			client *socketClient
			board  legionBoardResponse
		}
		pages := map[string]page{}
		for _, login := range []string{"bob", "carol@example.com", "alice"} {
			client := rig.dialBuild(t, "dev", asUser(login))
			client.send(t, deliverySubscribe("board", legionView("OPEN")))
			var board legionBoardResponse
			if err := json.Unmarshal(client.snapshot(t, "board").Body, &board); err != nil {
				t.Fatal(err)
			}
			wantP0 := 1
			if login == "alice" {
				wantP0 = 2
			}
			if board.Header.P0Holders == nil || *board.Header.P0Holders != wantP0 {
				t.Fatalf("%s p0_holders = %v, want %d", login, board.Header.P0Holders, wantP0)
			}
			if board.Header.ReadAt == nil || !board.Header.ReadAt.Equal(readAt) || !board.Header.ReadOK || board.Header.ReadError != nil {
				t.Fatalf("%s header read = at:%v ok:%t err:%v, want at:%v ok:true err:nil",
					login, board.Header.ReadAt, board.Header.ReadOK, board.Header.ReadError, readAt)
			}
			_, seesHidden := legionCardHeld(board, hiddenP0)
			if seesHidden != (login == "alice") {
				t.Fatalf("%s hidden card visibility = %t", login, seesHidden)
			}
			client.send(t, deliverySubscribe("issue", legionIssueSubscription(visibleP1)))
			var issue legionIssueResponse
			if err := json.Unmarshal(client.snapshot(t, "issue").Body, &issue); err != nil {
				t.Fatal(err)
			}
			if issue.Read == nil || !issue.Read.At.Equal(readAt) || !issue.Read.OK || issue.Read.Error != nil {
				t.Fatalf("%s issue read = %+v, want whole-read time %v with ok:true err:nil", login, issue.Read, readAt)
			}
			pages[login] = page{client: client, board: board}
			hub.settleConnected(t)
		}
		hub.settlePastQuiet(t)

		// Also verify /api/v2/legion/admission-blocks computes filtered p0_holders identically.
		for _, tc := range []struct {
			login  string
			wantP0 int
		}{
			{login: "bob", wantP0: 1},
			{login: "alice", wantP0: 2},
		} {
			resp := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/legion/admission-blocks", nil, tc.login)
			if resp.Code != http.StatusOK {
				t.Fatalf("%s GET admission-blocks: %d %s", tc.login, resp.Code, resp.Body.String())
			}
			blocks := decodeBody[legionAdmissionBlocksResponse](t, resp)
			found := false
			for _, entry := range blocks.Projects {
				if entry.Project == "OPEN" {
					found = true
					if entry.Admission == nil || entry.Admission.P0Holders == nil || *entry.Admission.P0Holders != tc.wantP0 {
						t.Fatalf("%s OPEN admission-blocks p0_holders = %+v, want %d", tc.login, entry.Admission, tc.wantP0)
					}
				}
			}
			if !found {
				t.Fatalf("%s GET admission-blocks omitted OPEN", tc.login)
			}
		}

		start := hub.mark()
		eventAt := clock.Now().Add(-30 * time.Minute).Truncate(time.Microsecond)
		seedLegionObservation(t, database, "OPEN", hiddenP0, legion.FieldPhase, `"testing"`, eventAt)
		legionExec(t, database, `insert into legion_reads (project, read_at, ok, bytes, kind, projects) values ('OPEN', $1, true, 512, 'events', array['VAULT'])`, eventAt)
		if _, err := legion.PruneReads(t.Context(), database.Pool); err != nil {
			t.Fatalf("prune reads after events row: %v", err)
		}
		notifyChannel(t, database, legion.StateChannel, "OPEN")
		hub.waitFor(t, start, "state event notification", notified(legion.StateChannel, "OPEN"))
		hub.settlePastQuiet(t)
		for _, reader := range []struct {
			login string
			want  time.Time
		}{{"bob", readAt}, {"carol@example.com", readAt}, {"alice", eventAt}} {
			if reader.login != "alice" {
				sendMarker(t, pages[reader.login].client)
			}
			fresh := rig.dialBuild(t, "dev", asUser(reader.login))
			fresh.send(t, deliverySubscribe("issue", legionIssueSubscription(visibleP1)))
			var issue legionIssueResponse
			if err := json.Unmarshal(fresh.snapshot(t, "issue").Body, &issue); err != nil {
				t.Fatal(err)
			}
			if issue.Read == nil || !issue.Read.At.Equal(reader.want) {
				t.Fatalf("after a hidden-only event %s reads read.at as %+v, want %v", reader.login, issue.Read, reader.want)
			}
		}
		var ownerUpdate DeliveryLiveDelta
		for ownerUpdate.Sub != "board" {
			frame := pages["alice"].client.next(t, "the authorized reader's update of the board")
			delta, ok := frame.(DeliveryLiveDelta)
			if !ok {
				t.Fatalf("the authorized reader's frame = %+v, want a delta", frame)
			}
			ownerUpdate = delta
		}
		if !strings.Contains(string(ownerUpdate.Set["columns"]), `"testing"`) {
			t.Fatalf("authorized reader received no hidden issue update: %+v", ownerUpdate)
		}

		startRemove := hub.mark()
		seedLegionObservation(t, database, "OPEN", hiddenP0, legion.FieldPhase, `null`, eventAt.Add(time.Second))
		seedLegionObservation(t, database, "OPEN", hiddenP0, legion.FieldSlot, `null`, eventAt.Add(time.Second))
		seedLegionObservation(t, database, "OPEN", legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"cap":2,"p0Holders":1,"active":[%q,%q],"trees":[%q,%q]}`, visibleP1, visibleP0, visibleP1, visibleP0), eventAt.Add(time.Second))
		notifyChannel(t, database, legion.StateChannel, "OPEN")
		hub.waitFor(t, startRemove, "hidden issue removal notification", notified(legion.StateChannel, "OPEN"))
		hub.settlePastQuiet(t)
		for _, login := range []string{"bob", "carol@example.com"} {
			client := rig.dialBuild(t, "dev", asUser(login))
			client.send(t, deliverySubscribe("board", legionView("OPEN")))
			var without legionBoardResponse
			if err := json.Unmarshal(client.snapshot(t, "board").Body, &without); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(pages[login].board.Header, without.Header) {
				t.Fatalf("%s header reveals hidden report membership: with=%+v without=%+v", login, pages[login].board.Header, without.Header)
			}
		}
	})

	t.Run("equal_to_database_without_hidden_rows", func(t *testing.T) {
		t.Parallel()
		t0 := noonToday()
		readAt := t0.Add(-time.Hour).Truncate(time.Microsecond)

		readHeader := func(t *testing.T, withHidden bool) legionBoardHeader {
			t.Helper()
			database := storetest.Open(t)
			seedPeople(t, database, "alice", "bob")
			clock := clocktest.New(t0)
			rig := newLiveSocketRig(t, testServerOptions{
				store: database, clock: clock,
				liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			}, nil)
			rig.hubOnClock(clock)
			visibleP1 := createPlainIssue(t, rig.handler, "OPEN")
			visibleP0 := createProjectIssue(t, rig.handler, "OPEN", "Visible P0", "Plan")
			setIssuePriority(t, rig.handler, visibleP1, 1)
			setIssuePriority(t, rig.handler, visibleP0, 0)
			active := []string{visibleP1, visibleP0}
			trees := []string{visibleP1, visibleP0}
			daemonP0 := 1
			if withHidden {
				hiddenP0 := createPlainIssue(t, rig.handler, "VAULT")
				setIssuePriority(t, rig.handler, hiddenP0, 0)
				hideSocketProject(t, rig)
				seedLegionObservation(t, database, "OPEN", hiddenP0, legion.FieldPhase, `"implementing"`, readAt)
				seedLegionObservation(t, database, "OPEN", hiddenP0, legion.FieldSlot, `2`, readAt)
				active = append(active, hiddenP0)
				trees = append(trees, hiddenP0)
				daemonP0 = 2
			}
			nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.example:13370")
			seedLegionRead(t, database, "OPEN", readAt, "")
			for i, key := range []string{visibleP1, visibleP0} {
				seedLegionObservation(t, database, "OPEN", key, legion.FieldPhase, `"implementing"`, readAt)
				seedLegionObservation(t, database, "OPEN", key, legion.FieldSlot, fmt.Sprintf("%d", i), readAt)
			}
			admissionRaw, err := json.Marshal(map[string]any{
				"cap": 2, "p0Holders": daemonP0, "active": active, "trees": trees,
			})
			if err != nil {
				t.Fatal(err)
			}
			seedLegionObservation(t, database, "OPEN", legion.AdmissionKey, legion.FieldAdmission, string(admissionRaw), readAt)

			client := rig.dialBuild(t, "dev", asUser("bob"))
			client.send(t, deliverySubscribe("board", legionView("OPEN")))
			var board legionBoardResponse
			if err := json.Unmarshal(client.snapshot(t, "board").Body, &board); err != nil {
				t.Fatal(err)
			}
			return board.Header
		}

		got := readHeader(t, true)
		want := readHeader(t, false)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("outsider board header with hidden rows = %+v, clean all-public DB = %+v", got, want)
		}
		if got.P0Holders == nil || *got.P0Holders != 1 {
			t.Fatalf("outsider p0_holders = %v, want 1", got.P0Holders)
		}
	})

	t.Run("all_public_keeps_main_header", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		clock := clocktest.New(noonToday())
		rig := newLiveSocketRig(t, testServerOptions{
			store: database, clock: clock,
			liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		}, nil)
		rig.hubOnClock(clock)
		visible := createPlainIssue(t, rig.handler, "OPEN")
		nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.example:13370")
		readAt := clock.Now().Add(-(legion.ReadRetention + time.Hour)).Truncate(time.Microsecond)
		eventAt := clock.Now().Add(-30 * time.Minute).Truncate(time.Microsecond)
		seedLegionRead(t, database, "OPEN", readAt, "")
		legionExec(t, database, `insert into legion_reads (project, read_at, ok, bytes, kind) values ('OPEN', $1, true, 512, 'events')`, eventAt)
		if _, err := legion.PruneReads(t.Context(), database.Pool); err != nil {
			t.Fatalf("prune reads: %v", err)
		}
		seedLegionObservation(t, database, "OPEN", visible, legion.FieldPhase, `"implementing"`, readAt)
		seedLegionObservation(t, database, "OPEN", legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"cap":2,"p0Holders":1,"active":[%q],"trees":[%q]}`, visible, visible), readAt)

		client := rig.dialBuild(t, "dev", asUser("bob"))
		client.send(t, deliverySubscribe("board", legionView("OPEN")))
		var board legionBoardResponse
		if err := json.Unmarshal(client.snapshot(t, "board").Body, &board); err != nil {
			t.Fatal(err)
		}
		if board.Header.P0Holders == nil || *board.Header.P0Holders != 1 {
			t.Fatalf("all-public p0_holders = %v, want 1", board.Header.P0Holders)
		}
		if board.Header.ReadAt == nil || !board.Header.ReadAt.Equal(eventAt) {
			t.Fatalf("all-public read_at = %v, want newest events time %v", board.Header.ReadAt, eventAt)
		}
	})
}

func TestLegionLiveFailuresHaveReaderIndependentDiagnostics(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{true, false} {
		name := "scoped"
		if !private {
			name = "all_public"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedPeople(t, database, "alice", "bob", "carol@example.com")
			var diagnostic string
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = fmt.Fprint(w, diagnostic)
			}))
			testcleanup.Add(t, backend.Close)
			clock := clocktest.New(noonToday())
			rig := newLiveSocketRig(t, testServerOptions{
				store: database, clock: clock,
				telemetry:           telemetry.NewReader(telemetry.Config{URL: backend.URL, Read: telemetry.Login{User: "reader"}}),
				liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			}, nil)
			rig.hubOnClock(clock)
			visible := createPlainIssue(t, rig.handler, "OPEN")
			createPlainIssue(t, rig.handler, "VAULT")
			if private {
				hideSocketProject(t, rig)
				seedMember(t, database, rig.served.deps, "carol@example.com", "restricted", "OPEN")
			}
			daemon := newFakeLegionDaemon(t, rig.handler, "OPEN")
			daemon.read(t, database, legionStateOf("OPEN", fmt.Sprintf(`%q:{"key":%q,"phase":"implementing"}`, visible, visible)))
			// When there is no read error, read_error and read.error stay nil.
			{
				okClient := rig.dialBuild(t, "dev", asUser("bob"))
				okClient.send(t, deliverySubscribe("board", legionView("OPEN")))
				var board legionBoardResponse
				if err := json.Unmarshal(okClient.snapshot(t, "board").Body, &board); err != nil {
					t.Fatal(err)
				}
				if !board.Header.ReadOK || board.Header.ReadError != nil {
					t.Fatalf("healthy read carried error: ok=%t err=%v", board.Header.ReadOK, board.Header.ReadError)
				}
				okClient.send(t, deliverySubscribe("issue", legionIssueSubscription(visible)))
				var issue legionIssueResponse
				if err := json.Unmarshal(okClient.snapshot(t, "issue").Body, &issue); err != nil {
					t.Fatal(err)
				}
				if issue.Read == nil || !issue.Read.OK || issue.Read.Error != nil {
					t.Fatalf("healthy issue read carried error: %+v", issue.Read)
				}
				if err := okClient.conn.Close(); err != nil {
					t.Fatal(err)
				}
			}

			daemon.read(t, database, legionStateOf("VAULT", ""))
			diagnostic = "VAULT-17 private_backend_one"
			type observed struct{ read, note string }
			previous := map[string]observed{}
			for round := range 2 {
				if round > 0 {
					diagnostic = "VAULT-81 private_backend_two"
					daemon.read(t, database, legionStateOf("OTHER", ""))
				}
				for _, login := range []string{"bob", "carol@example.com", "alice"} {
					client := rig.dialBuild(t, "dev", asUser(login))
					client.send(t, deliverySubscribe("board", legionView("OPEN")))
					var board legionBoardResponse
					if err := json.Unmarshal(client.snapshot(t, "board").Body, &board); err != nil {
						t.Fatal(err)
					}
					client.send(t, deliverySubscribe("issue", legionIssueSubscription(visible)))
					var issue legionIssueResponse
					if err := json.Unmarshal(client.snapshot(t, "issue").Body, &issue); err != nil {
						t.Fatal(err)
					}
					if board.Header.ReadOK || board.Header.ReadError == nil || board.Telemetry.State != telemetryFailed || board.Telemetry.Note == nil ||
						issue.Read == nil || issue.Read.OK || issue.Read.Error == nil {
						t.Fatalf("%s missing failure states: header=%+v telemetry=%+v read=%+v", login, board.Header, board.Telemetry, issue.Read)
					}
					got := observed{read: *board.Header.ReadError, note: *board.Telemetry.Note}
					if *issue.Read.Error != got.read {
						t.Fatalf("board/issue failure categories differ: %q != %q", got.read, *issue.Read.Error)
					}
					if private && login != "alice" {
						if strings.Contains(got.read, "VAULT") || strings.Contains(got.read, "OTHER") || strings.Contains(got.note, "private_backend") {
							t.Fatalf("%s received backend diagnostics: %+v", login, got)
						}
						if round > 0 && got != previous[login] {
							t.Fatalf("%s failure text depends on diagnostic: first=%+v next=%+v", login, previous[login], got)
						}
					} else if !strings.Contains(got.note, diagnostic) || !strings.Contains(got.read, map[bool]string{false: "VAULT", true: "OTHER"}[round > 0]) {
						t.Fatalf("%s sees every project and lost detailed main answer: %+v", login, got)
					}
					previous[login] = got
					if err := client.conn.Close(); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestLegionWaitsCheckDocumentAndAskForEveryReadSurface(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob", "carol@example.com")
	clock := clocktest.New(noonToday())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	rig.hubOnClock(clock)
	waitsOnHidden := createPlainIssue(t, rig.handler, "OPEN")
	waitsOnVisible := createProjectIssue(t, rig.handler, "OPEN", "Waits on a visible document", "Plan")
	createPlainIssue(t, rig.handler, "VAULT")
	visibleDocument := createProjectDocument(t, rig.handler, "OPEN", "visible.md", "Visible")
	hiddenDocument := createProjectDocument(t, rig.handler, "VAULT", "hidden.md", "Hidden")
	hideSocketProject(t, rig)
	seedMember(t, database, rig.served.deps, "carol@example.com", "restricted", "OPEN")
	nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.example:13370")
	seedLegionRead(t, database, "OPEN", clock.Now().Add(-time.Minute), "")
	cases := []struct {
		name, issue, document string
		outsiderSees          bool
	}{
		{name: "hidden_document", issue: waitsOnHidden, document: hiddenDocument.ID},
		{name: "visible_document", issue: waitsOnVisible, document: visibleDocument.ID, outsiderSees: true},
	}
	for _, tc := range cases {
		seedLegionObservation(t, database, "OPEN", tc.issue, legion.FieldPhase, `"awaiting_person"`, clock.Now().Add(-time.Hour))
		seedLegionObservation(t, database, "OPEN", tc.issue, legion.FieldWaitingOn,
			fmt.Sprintf(`{"kind":"gate","artifactId":%q,"gateVersion":2}`, tc.document), clock.Now().Add(-time.Hour))
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			visible := tc.issue
			for _, login := range []string{"bob", "carol@example.com", "alice"} {
				want := tc.outsiderSees || login == "alice"
				client := rig.dialBuild(t, "dev", asUser(login))
				client.send(t, deliverySubscribe("board", legionView("OPEN")))
				var board legionBoardResponse
				if err := json.Unmarshal(client.snapshot(t, "board").Body, &board); err != nil {
					t.Fatal(err)
				}
				if got := legionCard(t, board, visible).WaitingOn != nil; got != want {
					t.Fatalf("%s live board retained document wait=%t, want %t", login, got, want)
				}
				client.send(t, deliverySubscribe("issue", legionIssueSubscription(visible)))
				var issue legionIssueResponse
				if err := json.Unmarshal(client.snapshot(t, "issue").Body, &issue); err != nil {
					t.Fatal(err)
				}
				if issue.State == nil || (issue.State.WaitingOn != nil) != want {
					t.Fatalf("%s live issue retained document wait: %+v, want %t", login, issue.State, want)
				}
				for _, prefix := range []string{"/api/v1", "/api/v2"} {
					response := dispatchRequest(t, rig.handler, http.MethodGet, prefix+"/projects/OPEN/legion/board", nil, login)
					if response.Code != http.StatusOK {
						t.Fatalf("%s board HTTP %d: %s", prefix, response.Code, response.Body.String())
					}
					got := decodeBody[legionBoardResponse](t, response)
					if (legionCard(t, got, visible).WaitingOn != nil) != want {
						t.Fatalf("%s %s board retained hidden document wait", login, prefix)
					}
				}
				response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+visible+"/legion", nil, login)
				if response.Code != http.StatusOK {
					t.Fatalf("v1 issue HTTP %d: %s", response.Code, response.Body.String())
				}
				if got := decodeBody[legionIssueResponse](t, response); got.State == nil || (got.State.WaitingOn != nil) != want {
					t.Fatalf("%s v1 issue document wait: %+v, want kept %t", login, got.State, want)
				}
				response = dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+visible+"?include=legion", nil, login)
				if response.Code != http.StatusOK {
					t.Fatalf("v2 issue HTTP %d: %s", response.Code, response.Body.String())
				}
				if got := decodeBody[issueReadV2](t, response).Legion; got == nil || got.State == nil || (got.State.WaitingOn != nil) != want {
					t.Fatalf("%s v2 issue document wait: %+v, want kept %t", login, got, want)
				}
				if err := client.conn.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}

	if _, err := legionWaitSeen(context.Background(), database.Pool, &legionIssueWaitingOn{ArtifactID: hiddenDocument.ID}); err == nil {
		t.Fatal("document wait filter accepted a context with no viewer")
	}
	if _, err := askSeen(context.Background(), database.Pool, "00000000-0000-4000-8000-000000000001"); err == nil {
		t.Fatal("ask wait filter accepted a context with no viewer")
	}
	viewer := model.Viewer{Open: true}
	ctx := withHeldViewer(t.Context(), viewer)
	if sees, err := legionWaitSeen(ctx, database.Pool, &legionIssueWaitingOn{ArtifactID: hiddenDocument.ID}); err != nil || !sees {
		t.Fatalf("all-public fast path lost main's wait: sees=%t err=%v", sees, err)
	}
}

func TestOtherProjectArchitectureSyncDoesNotRecomputeLegionViews(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob", "carol@example.com")
	clock := clocktest.New(noonToday())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	visible := createPlainIssue(t, rig.handler, "OPEN")
	createPlainIssue(t, rig.handler, "VAULT")
	hideSocketProject(t, rig)
	seedMember(t, database, rig.served.deps, "carol@example.com", "restricted", "OPEN")
	seedHubSettings(t, database)
	nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.example:13370")
	seedLegionObservation(t, database, "OPEN", visible, legion.FieldPhase, `"implementing"`, clock.Now().Add(-time.Hour))
	seedLegionRead(t, database, "OPEN", clock.Now().Add(-time.Minute), "")

	carol := rig.dialBuild(t, "dev", asUser("carol@example.com"))
	carol.send(t, deliverySubscribe("board", legionView("OPEN")))
	carol.snapshot(t, "board")
	carol.send(t, deliverySubscribe("issue", legionIssueSubscription(visible)))
	carol.snapshot(t, "issue")
	hub.settleConnected(t)

	bob := rig.dialBuild(t, "dev", asUser("bob"))
	bob.send(t, deliverySubscribe("timeline", timelineRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")))
	bob.snapshot(t, "timeline")
	hub.settlePastQuiet(t)
	settled := rig.dialBuild(t, "dev", asUser("carol@example.com"))
	settled.send(t, deliverySubscribe("board", legionView("OPEN")))
	var initialBoard legionBoardResponse
	if err := json.Unmarshal(settled.snapshot(t, "board").Body, &initialBoard); err != nil {
		t.Fatal(err)
	}

	clock.Advance(time.Minute)
	start := hub.mark()
	synced := appendHubEvent(t, hub, projectOwner("VAULT").event("architecture.synced", model.Actor{Kind: "system", ID: "architecture-importer"}, map[string]any{"commit": "c2"}))
	hub.waitForEventCursor(t, synced.ID, "VAULT architecture.synced event")
	hub.passQuiet(t)

	hub.waitFor(t, start, "timeline recompute after architecture.synced", func(note deliveryHubNote) bool {
		return note.what == "recompute begin" && strings.HasPrefix(note.view, deliveryLiveTimeline+"|")
	})
	hub.settlePastQuiet(t)
	for _, prefix := range []string{legionBoardView + "|", legionIssueView + "|"} {
		if n := hub.count(start, func(note deliveryHubNote) bool {
			return note.what == "recompute begin" && strings.HasPrefix(note.view, prefix)
		}); n != 0 {
			t.Errorf("VAULT architecture.synced recomputed %s %d times, want 0", prefix, n)
		}
	}

	carolSecond := rig.dialBuild(t, "dev", asUser("carol@example.com"))
	carolSecond.send(t, deliverySubscribe("board", legionView("OPEN")))
	var cachedBoard legionBoardResponse
	if err := json.Unmarshal(carolSecond.snapshot(t, "board").Body, &cachedBoard); err != nil {
		t.Fatal(err)
	}
	if !cachedBoard.ComputedAt.Equal(initialBoard.ComputedAt) {
		t.Fatalf("VAULT architecture.synced moved OPEN board computed_at from %v to %v", initialBoard.ComputedAt, cachedBoard.ComputedAt)
	}
}
