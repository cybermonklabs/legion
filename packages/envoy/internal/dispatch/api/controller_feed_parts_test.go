package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
)

func init() {
	readRowDrives["GET /api/v2/controller-feeds/{id}/parts/{offset}"] = rowDrive{
		target:     "/api/v2/controller-feeds/1/parts/0",
		fromMemory: "the test reader has no authenticated controller session",
		status:     http.StatusNotFound,
	}
}

func TestAReplacementControllerReadsEveryPartOfTheSamePrivateFeed(t *testing.T) {
	t.Parallel()
	const partSize, inherited = 16384, 280
	const first, replacement, outside = "ses_feed_before", "ses_feed_after", "ses_other_controller"
	ctx := t.Context()
	_, url := testnats.Start(t)
	client, err := envoybustest.ConnectOwningStream([]string{url}, envoybustest.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	conn := testnats.Connect(t, url)
	envoybustest.Fixture(conn)
	registry := roleresolutiontest.OpenRoleRegistry(t, conn)
	sessions := roleresolutiontest.OpenSessionRegistry(t, conn)
	buckets := roleresolution.NewBuckets(client, roleresolution.Windows{})
	claim := func(project, session string) {
		t.Helper()
		if err := sessions.Put(session, roleresolution.SessionEntry{MachineID: "fixture", SelfSubscribed: true}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := registry.SetRole(session, "fixture", contracts.ControllerRoleToken(strings.ToLower(project)), false); err != nil {
			t.Fatal(err)
		}
	}
	var claimErr error
	var claimReads int
	rig := newControllerAPIRig(t, testServerOptions{controllerFeedWrites: true, issuesTestOptions: issuesTestOptions{
		controllerFeedHolder: func(ctx context.Context, project string) (string, error) {
			claimReads++
			if claimErr != nil {
				return "", claimErr
			}
			resolution, err := buckets.ResolveHolderFromLeader(ctx, contracts.ControllerRoleToken(strings.ToLower(project)))
			if err != nil || resolution.State != roleresolution.Live {
				return "", err
			}
			return resolution.Holder, nil
		},
	}})
	claim(brokerTestProject, first)
	claim(otherControllerProject, outside)
	rig.saySession("first", brokerTestProject, first)
	rig.saySession("successor", brokerTestProject, replacement)
	rig.saySession("other-project", otherControllerProject, outside)
	rig.saySession("wrong-project", otherControllerProject, first)
	unbound := liveNamedToken(rig.caller.jkt)
	unbound.Session, unbound.Projects = outside, nil
	rig.broker.Says("unbound", unbound)
	ancestor := rig.issue(t, brokerTestProject, "Ancestor with a priority", map[string]any{"priority": 2})
	parent := rig.issue(t, brokerTestProject, "Parent of the priority cascade", map[string]any{"parent": ancestor.Key})
	title := strings.Repeat("設計 ", 36)
	if _, err := rig.database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, brokerTestProject); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank, parent_key)
		select $1 || '-' || n, $1, n, $3 || n, '{"kind":"user","id":"alice"}', 'U' || n, $2
		from generate_series(1000, $4::int) n
	`, brokerTestProject, parent.Key, title, 1000+inherited-2); err != nil {
		t.Fatalf("seed inheriting issues: %v", err)
	}
	before := lastEventID(t, rig.database)
	feedIssuePatch(t, rig, parent.Key, map[string]any{"parent": nil})
	var id int64
	var retained []byte
	if err := rig.database.Pool.QueryRow(ctx, `select id, convert_to(payload::text, 'UTF8')
		from events where id > $1 and type = 'controller.feed' and project_key = $2`, before, brokerTestProject).Scan(&id, &retained); err != nil {
		t.Fatal(err)
	}
	if len(retained) <= 65536 || countRows(t, rig.database, `select count(*) from events where id > $1 and type = 'controller.feed'`, before) != 1 {
		t.Fatalf("expected one retained cascade above 64 KiB, got a %d-byte row", len(retained))
	}
	absentID := lastEventID(t, rig.database) + 1
	partPath := func(eventID int64, offset, project string) string {
		return fmt.Sprintf("/api/v2/controller-feeds/%d/parts/%s?project=%s", eventID, offset, project)
	}
	readPart := func(token string, offset int) *httptest.ResponseRecorder {
		return rig.send(t, token, http.MethodGet, partPath(id, strconv.Itoa(offset), brokerTestProject), nil)
	}
	t.Run("claim outage gives no information about the row", func(t *testing.T) {
		claimErr = errors.New("injected role read failure")
		defer func() { claimErr = nil }()
		reads := claimReads
		present := readPart("first", 0)
		presentReads := claimReads - reads
		reads = claimReads
		absent := rig.send(t, "first", http.MethodGet, partPath(absentID, "0", brokerTestProject), nil)
		absentReads := claimReads - reads
		requireRefused(t, present, http.StatusNotFound, apicode.NotFound.Name())
		requireRefused(t, absent, http.StatusNotFound, apicode.NotFound.Name())
		if present.Body.String() != absent.Body.String() || presentReads != 1 || absentReads != 1 {
			t.Fatalf("leader outage returned different answers or lookup counts for present and absent feeds: %s and %s, %d and %d claim reads", present.Body, absent.Body, presentReads, absentReads)
		}
		t.Logf("leader outage returned identical HTTP 404s with %d present and %d absent claim reads", presentReads, absentReads)
	})
	path := partPath(id, "0", brokerTestProject)
	unproven := rig.caller.presenting(t, http.MethodGet, path, "first", nil)
	unproven.Header.Del("DPoP")
	requireRefused(t, rig.serve(unproven), http.StatusUnauthorized, apicode.BrokerTokenProofInvalid.V1Name())
	requireRefused(t, readPart("other-project", 0), http.StatusNotFound, apicode.NotFound.V1Name())
	requireRefused(t, readPart("wrong-project", 0), http.StatusNotFound, apicode.NotFound.V1Name())
	requireRefused(t, rig.send(t, "other-project", http.MethodGet, partPath(id, "0", otherControllerProject), nil), http.StatusNotFound, apicode.NotFound.Name())
	requireRefused(t, rig.send(t, "first", http.MethodGet, partPath(id, "0", ""), nil), http.StatusNotFound, apicode.NotFound.Name())
	t.Run("unbound caller cannot distinguish a present feed", func(t *testing.T) {
		reads := claimReads
		present := readPart("unbound", 0)
		presentReads := claimReads - reads
		reads = claimReads
		absent := rig.send(t, "unbound", http.MethodGet, partPath(absentID, "0", brokerTestProject), nil)
		absentReads := claimReads - reads
		requireRefused(t, present, http.StatusNotFound, apicode.NotFound.Name())
		requireRefused(t, absent, http.StatusNotFound, apicode.NotFound.Name())
		if present.Body.String() != absent.Body.String() || presentReads != 1 || absentReads != 1 {
			t.Fatalf("role reads for present and absent feeds = %d and %d, want the same authorization before either row lookup", presentReads, absentReads)
		}
		t.Logf("unbound session received identical HTTP 404s with %d present and %d absent claim reads", presentReads, absentReads)
	})
	firstPart := readPart("first", 0)
	requireTaken(t, "first controller reads part zero", firstPart, http.StatusOK)
	if part := decodeBody[controllerFeedPart](t, firstPart); part.Offset != 0 || part.TotalBytes != len(retained) {
		t.Fatalf("first part has offset %d and total %d, want 0 and %d", part.Offset, part.TotalBytes, len(retained))
	}
	claim(brokerTestProject, replacement)
	requireRefused(t, readPart("first", partSize), http.StatusNotFound, apicode.NotFound.V1Name())
	var restored []byte
	for offset := 0; offset < len(retained); offset += partSize {
		reply := readPart("successor", offset)
		requireTaken(t, "replacement reads retained part", reply, http.StatusOK)
		got := decodeBody[controllerFeedPart](t, reply)
		part, err := base64.StdEncoding.DecodeString(got.Data)
		if err != nil || got.Offset != offset || got.TotalBytes != len(retained) || len(part) != min(partSize, len(retained)-offset) {
			t.Fatalf("part at %d has offset=%d total=%d with %d decoded bytes and error %v", offset, got.Offset, got.TotalBytes, len(part), err)
		}
		restored = append(restored, part...)
	}
	if string(restored) != string(retained) {
		t.Fatal("replacement did not receive the identical stored JSON")
	}
	var feed model.ControllerFeedEventPayload
	if err := json.Unmarshal(restored, &feed); err != nil || len(feed.Changes) != inherited {
		t.Fatalf("replacement received %d changes, want %d, decode error %v", len(feed.Changes), inherited, err)
	}
	t.Logf("the successor reconstructed %d identical stored bytes, %d parts, %d changes, and %d text bytes", len(restored), (len(restored)+partSize-1)/partSize, len(feed.Changes), len(feed.Text))
	want := map[string]string{parent.Key: parent.Title}
	for n := 1000; n < 1000+inherited-1; n++ {
		want[fmt.Sprintf("%s-%d", brokerTestProject, n)] = fmt.Sprintf("%s%d", title, n)
	}
	lines := strings.Split(feed.Text, "\n")
	if len(lines) != inherited {
		t.Fatalf("replacement received %d text lines, want %d", len(lines), inherited)
	}
	for i, change := range feed.Changes {
		name, ok := want[change.Issue]
		if !ok || name != change.Title || change.Field != "resolved_priority" ||
			change.Before == nil || *change.Before != "2" || change.After != nil {
			t.Fatalf("unexpected or duplicate priority change %+v", change)
		}
		if line := fmt.Sprintf("Resolved priority of %s %q changed from P2 to none.", change.Issue, name); lines[i] != line {
			t.Fatalf("line %d = %q, want %q", i, lines[i], line)
		}
		delete(want, change.Issue)
	}
	if len(want) != 0 {
		t.Fatalf("the replacement lost %d changes", len(want))
	}
	requireRefused(t, readPart("successor", (len(retained)+partSize-1)/partSize*partSize), http.StatusNotFound, apicode.NotFound.V1Name())
	for _, offset := range []string{"1", "-16384", "2147483648"} {
		target := partPath(id, offset, brokerTestProject)
		requireRefused(t, rig.send(t, "successor", http.MethodGet, target, nil), http.StatusBadRequest, apicode.PositionInvalid.Name())
	}
}
