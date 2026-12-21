package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestAMergeBotAnswerListsNoHiddenPullRequest(t *testing.T) {
	t.Parallel()
	const visible, hidden, unprojected = 31, 72, 96
	const hiddenHead = "h72"
	visibleMember := mergebot.Member{Number: visible, Head: "h31"}
	// A missing or previously redacted rank does not say that the head has no target project.
	hiddenMember := mergebot.Member{Number: hidden, Head: hiddenHead, Rank: mergewindow.DeliveryRank{Known: false}}
	unprojectedMember := mergebot.Member{Number: unprojected, Head: "h96"}
	members := []mergebot.Member{visibleMember, hiddenMember, unprojectedMember}
	records := &shadowRecords{}
	handler, db := shadowServer(t, records, nil, nil)
	seedPeople(t, db, "alice", "bob", "lena")
	createTestProject(t, handler, "PUB", "HIDDEN")
	seedExec(t, db, "project access", `
		update projects set owner='alice', visibility='private' where key='HIDDEN';
		update people set member_kind='restricted' where email='lena';
		insert into project_access (project_key,principal_kind,principal,added_by)
		values ('PUB','person','lena','{"kind":"user","id":"alice"}')`)
	seedExec(t, db, "public repository ownership", `insert into repo_projects (repo,project,created_by)
		values ($1,'PUB','{"kind":"user","id":"alice"}')`, shadowRepo)
	seedLegionIssue(t, db, "HIDDEN", 1, "Private issue", "a0", nil, "")
	seedExec(t, db, "public repository heads with distinct targets", `
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, title) values
			($1,$2,'h31','open',null,'Public head'), ($1,$3,'h72','open','HIDDEN-1','Hidden head')`, shadowRepo, visible, hidden)
	records.groups = []mergebot.Group{{
		Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(1, 0), BaseSHA: "base",
		Mode: mergebot.ModePrint, Size: len(members), Members: members,
		LeftOut: []mergebot.LeftOut{{Number: hidden, Head: hiddenHead, Reason: mergebot.LeftOutCheckNotPassed, Check: "hidden-check"}},
	}}
	records.reads = []mergebot.QueueRead{shadowQueueRead(shadowAt(2, 0), "queue-sha", visible, hidden, unprojected)}
	records.seed(t, db)
	staging := stagingDayRow(t, db, shadowRepo, shadowAt(3, 0), members)
	seedExec(t, db, "departure of a hidden pull request", `
		insert into merge_bot_staging_left (repo,staging,number,head,issue_key,reason,run,test)
		values ($1,$2,$3,'h72','HIDDEN-1','own_failure',41,'hidden-test')`, shadowRepo, staging, hidden)

	type member struct{ Number int }
	for _, login := range []string{"alice", "bob", "lena"} {
		t.Run(login, func(t *testing.T) {
			for _, route := range []string{"groups", "staging", "shadow"} {
				t.Run(route, func(t *testing.T) {
					target := "/api/v2/merge-bot/" + route + "?repo=" + shadowRepo + "&day=" + shadowDay.Format(time.DateOnly)
					response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
					if response.Code != http.StatusOK {
						t.Fatalf("GET %s = %d %s; want 200", target, response.Code, response.Body)
					}
					var answer struct {
						Groups []struct {
							Size    int
							Members []member
							LeftOut []member `json:"left_out"`
						}
						Stagings []struct {
							MemberCount int `json:"member_count"`
							Members     []member
							Left        []member
						}
						QueueReads []struct {
							EntryCount int `json:"entry_count"`
							Groups     []struct{ Entries []member }
						} `json:"queue_reads"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
						t.Fatal(err)
					}
					check := func(label string, rows []member, want ...int) {
						t.Helper()
						var numbers []int
						for _, row := range rows {
							numbers = append(numbers, row.Number)
						}
						if !slices.Equal(numbers, want) {
							t.Errorf("%s lists pull requests %v, want %v", label, numbers, want)
						}
					}
					want, departures := []int{visible}, []int{}
					if login == "alice" {
						want, departures = append(want, hidden), []int{hidden}
					} else {
						for _, forbidden := range []string{fmt.Sprintf(`"number":%d`, hidden), hiddenHead, "hidden-check", "hidden-test", "HIDDEN-1"} {
							if strings.Contains(response.Body.String(), forbidden) {
								t.Errorf("answer discloses %q of pull request #%d", forbidden, hidden)
							}
						}
					}
					if route == "staging" {
						if len(answer.Stagings) != 1 {
							t.Fatalf("want one recorded staging, got %s", response.Body)
						}
						row := answer.Stagings[0]
						check("staging members", row.Members, want...)
						check("staging departures", row.Left, departures...)
						if row.MemberCount != len(members) {
							t.Errorf("staging count = %d; want %d", row.MemberCount, len(members))
						}
						return
					}
					if len(answer.Groups) != 1 {
						t.Fatalf("want one recorded group, got %s", response.Body)
					}
					group := answer.Groups[0]
					check("group members", group.Members, want...)
					check("group departures", group.LeftOut, departures...)
					if group.Size != len(members) {
						t.Errorf("group size = %d; want %d", group.Size, len(members))
					}
					if route == "shadow" {
						if len(answer.QueueReads) != 1 || len(answer.QueueReads[0].Groups) != 1 {
							t.Fatalf("want one recorded queue read of one group, got %s", response.Body)
						}
						read := answer.QueueReads[0]
						check("queue entries", read.Groups[0].Entries, want...)
						if read.EntryCount != len(members) {
							t.Errorf("queue entry count = %d; want %d", read.EntryCount, len(members))
						}
					}
				})
			}
		})
	}
}
