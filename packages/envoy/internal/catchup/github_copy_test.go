package catchup

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestEachLaneNamesItsSessionAndTheMergeStateKeyFollowsIt(t *testing.T) {
	for _, sid := range []string{"ses_n", "ci", "stream", "pr"} {
		for _, subject := range []string{
			"notifications.envoy.notice.PROJA." + sid,
			"notifications.envoy.notice._." + sid,
			"notifications.envoy.brokerwake." + sid,
			"notifications.dispatch.agent.PROJA." + sid,
			"notifications.dispatch.agent._." + sid,
			"notifications.github._._.merge_state." + sid + ".acme.a_b_c.7",
		} {
			if !directTo(subject, sid) {
				t.Errorf("%s is not direct mail of %s", subject, sid)
			}
			if directTo(subject, "ses_other") {
				t.Errorf("%s is direct mail of another session", subject)
			}
		}
		if directTo("notifications.team.PROJA."+sid, sid) {
			t.Errorf("an off-lane subject ending in %s is direct mail", sid)
		}
		malformed := "notifications.dispatch.agent.PROJA." + sid + ".x"
		if session, lane := laneSession(malformed); !lane || session != "" || directTo(malformed, sid) {
			t.Errorf("%s is a lane: %t, of session %q, direct mail of %s: %t; want a lane of no session", malformed, lane, session, sid, directTo(malformed, sid))
		}
		key, err := githubKey("notifications.github._._.merge_state." + sid + ".acme.a_b_c.7")
		if err != nil || key != "notifications.envoy.authority.repository.acme.a_b_c" {
			t.Errorf("merge-state key %q (%v), want acme/a_b_c after session %s", key, err, sid)
		}
		if _, _, _, got, ok := native.ParseMergeStateSubject("notifications.github._._.merge_state." + sid + ".acme.a_b_c.7"); !ok || got != sid {
			t.Fatalf("the shared merge-state parser lost session %s", sid)
		}
	}
}

func TestAGitHubCopyIsDecidedByEachListedProject(t *testing.T) {
	for _, row := range []struct {
		name  string
		cause waitCause
		z     bool
		want  copyVerdict
	}{
		{"no_line", causeNoLine, false, copyWait},
		{"lower_revision", causeStale, false, copyWait},
		{"no_line_then_Z", causeNoLine, true, copySend},
		{"lower_revision_then_Z", causeStale, true, copySend},
		{"private", "", false, copyWithhold},
	} {
		t.Run(row.name, func(t *testing.T) {
			projects := []string{"W"}
			if row.z {
				projects = append(projects, "Z")
			}
			verdict, err := listedVerdict(projects, func(project string) (bool, error) {
				if project == "Z" {
					return true, nil
				}
				if row.cause != "" {
					return false, &copyWaitError{cause: row.cause, project: project, needs: []string{project}}
				}
				return false, nil
			})
			if verdict != row.want {
				t.Fatalf("verdict %v, want %v (%v)", verdict, row.want, err)
			}
			if row.want != copyWait {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var wait *copyWaitError
			if !errors.As(err, &wait) || !errors.Is(err, errVisibilityWait) || wait.cause != row.cause || wait.project != "W" || !slices.Equal(wait.needs, []string{"W"}) {
				t.Fatalf("wait %+v (%v), want %s for W alone", wait, err, row.cause)
			}
		})
	}
	for _, row := range []struct {
		name    string
		causes  []waitCause
		want    waitCause
		project string
	}{
		{"later stale", []waitCause{causeNoLine, causeStale}, causeStale, "Z"},
		{"earlier stale", []waitCause{causeStale, causeNoLine}, causeStale, "W"},
		{"equal causes", []waitCause{causeNoLine, causeNoLine}, causeNoLine, "W"},
	} {
		t.Run(row.name, func(t *testing.T) {
			projects := []string{"W", "Z"}
			verdict, err := listedVerdict(projects, func(project string) (bool, error) {
				cause := row.causes[slices.Index(projects, project)]
				return false, &copyWaitError{cause: cause, project: project, needs: []string{project}}
			})
			var wait *copyWaitError
			if verdict != copyWait || !errors.As(err, &wait) || wait.cause != row.want || wait.project != row.project || !slices.Equal(wait.needs, projects) {
				t.Fatalf("combined wait: %v, %+v; want %s for %s, needing %v", verdict, err, row.want, row.project, projects)
			}
		})
	}
	t.Run("restored authority", func(t *testing.T) {
		now := time.Now()
		view := passView{Identity: "control", Seq: 10, Record: listenerwire.CatchupPassRecord{ControlStreamID: "control", NotificationsStreamID: "notifications", CoveredAt: now, AuthorityIndexSeq: 2}, read: controlRead{identity: "control", tip: 10}}
		key := "notifications.envoy.authority.repository.acme.site_io"
		index, err := listenerwire.EncodeCatchup(listenerwire.CatchupAuthorityIndex{Keys: []listenerwire.CatchupAuthorityIndexKey{{Key: "acme.site_io", Seq: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		record, err := listenerwire.EncodeCatchup(listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "site_io", Projects: []string{"PROJW"}}}})
		if err != nil {
			t.Fatal(err)
		}
		conn := &bus.Client{}
		restore := conn.AnswerStreamReadsForTest(func(read bus.StreamRead, _ func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			switch read.Seq {
			case 2:
				return bus.SubjectMessage{Subject: authorityIndexSubject, Sequence: 2, Data: index}, nil
			case 1:
				return bus.SubjectMessage{Subject: key, Sequence: 1, Data: record}, nil
			default:
				t.Fatalf("unexpected authority read %+v", read)
				return bus.SubjectMessage{}, nil
			}
		})
		defer restore()
		s := &Service{}
		_, restored, err := s.authoritySet(context.Background(), conn, view, notificationsState{newest: now, stream: passStream{identity: "notifications", floor: 1}}, key)
		if err != nil || !restored {
			t.Fatalf("authority at restored_through: restored %t, err %v", restored, err)
		}
	})
}
