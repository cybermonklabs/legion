package api

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestARewriteAsksTheWriterWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		hide   string
		person string
		asked  bool
	}{
		{"a private project elsewhere", "ELSEWHERE", "bob", true},
		{"the ask's own private project, and a writer of its member", "RWD", "carol", true},
		{"the ask's own private project, and a writer of an outsider", "RWD", "bob", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRewriteRig(t, []string{"btw", "aside", "steer"}, refineRule(t))
			seedPeople(t, rig.database, "bob", "carol")
			seedExec(t, rig.database, "a project beside the ask's", `insert into projects (key, name, default_assignee)
				values ('ELSEWHERE', 'Elsewhere', 'alice')`)
			id := rig.ask(rewriteQuestion)
			rig.listener.register(listenerwire.SessionCredential{Person: row.person, Projects: []string{"RWD"}, Broker: true})
			seedExec(t, rig.database, "one private project", `update projects set visibility = 'private', owner = 'alice' where key = $1`, row.hide)
			seedExec(t, rig.database, "carol's membership", `insert into project_access (project_key, principal_kind, principal, added_by)
				values ('RWD', 'person', 'carol', '{"kind":"user","id":"alice"}')`)

			rig.rewrite(id)
			rig.waitRewrite(id, model.RewriteRewritten)
			if !row.asked {
				rig.served.detached.Wait()
				if frames := rig.listener.frames(); len(frames) != 0 {
					t.Fatalf("a writer who may not read the ask was sent %+v, want nothing", frames)
				}
				if stored := countRows(t, rig.database, `select count(*) from messages where target = 'session:' || $1`, askWriter); stored != 0 {
					t.Fatalf("%d messages quote the ask to its writer, want none", stored)
				}
				return
			}
			question := rig.sideQuestionOf(id)
			rig.answerSideQuestion(question, agentAnswer)
			pollUntil(t, 20*time.Second, "the refine's ask.edited", func() bool { return len(rig.edits(id)) == 2 })
			if requests := rig.rewriteRequests(); len(requests) != 2 || !strings.Contains(requests[1].Text, "<writer_answer>\n"+agentAnswer) {
				t.Fatalf("the stand-in got %d rewrite requests, want a second that read the writer's answer", len(requests))
			}
			if edit := rig.edits(id)[1]; edit.Rewrite == nil || edit.Rewrite.QuestionMessage != question {
				t.Fatalf("the refine's rewrite is %+v, want the side question %s", edit.Rewrite, question)
			}
		})
	}
}
