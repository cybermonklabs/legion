package mergebot_test

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/mergebot"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/mergewindowtest"
)

func TestAPullRequestThatWaitsForItsNextStagingHoldsNoOther(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModeStage)
	w.bot.Stagings = w.store
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache)}
	head := w.h.Commit(w.h.Origin.SHA("main"), "another edit of p", map[string]string{"p.txt": "another line\n"})
	w.h.Issue("ACME-2", "ACME", 3, "N")
	w.h.Exec(`insert into design_gate_publications (issue, published_at, open, open_present) values ('ACME-2', now(), true, true)`)
	w.h.OpenLinked(2, "ACME-2", head, "b2", "main")
	w.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Mergeable = "MERGEABLE" })
	w.h.Approve(2, head)
	w.h.Settle(2, head)
	w.h.Reconcile()
	said := map[int]mergewindow.VerdictKind{}
	hook := w.h.Evaluator.OnEvaluation
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		for _, h := range e.Heads {
			for _, v := range h.PullRequests {
				said[v.Number] = v.Kind
			}
		}
		hook(ctx, repo, s, e)
	}
	group := func() []int {
		w.bot.Step(t.Context())
		g, _, err := w.store.LastGroup(t.Context(), mergewindowtest.Repo)
		if err != nil {
			t.Fatal(err)
		}
		return botMembers(g)
	}
	stalled := func(number int, head, ago string) {
		w.h.Exec(`insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict, ended_at)
			values ($1, gen_random_uuid(), gen_random_uuid(), 'b', jsonb_build_array(jsonb_build_object('number', $2::int, 'head', $3::text)), '[]', 'stalled', now() - $4::text::interval)`,
			mergewindowtest.Repo, number, head, ago)
	}
	check := func(step string, second mergewindow.VerdictKind, members ...int) {
		t.Helper()
		w.h.Pass()
		if got := group(); said[2] != second || !slices.Equal(got, members) {
			t.Fatalf("%s: the window's verdict on #2 is %v and the group holds %v; want %v and %v", step, said[2], got, second, members)
		}
	}

	check("both are ready", mergewindow.Held, 1)

	stalled(1, w.head, "29 minutes")
	check("#1 waits", mergewindow.Free, 2)

	w.h.Exec(`update merge_bot_stagings set ended_at = ended_at - interval '2 minutes'`)
	if got := group(); !slices.Equal(got, []int{2}) {
		t.Fatalf("the wait of #1 ended and the window has not judged again: the group holds %v; want #2 alone, since #1 conflicts with it", got)
	}
	stalled(2, head, "1 minute")
	if got := group(); len(got) != 0 {
		t.Fatalf("#2 waits too and the window has not judged again: the group holds %v; want none, since the window judged without #1", got)
	}

	w.h.Exec(`update merge_bot_stagings set ended_at = now() - interval '31 minutes'`)
	check("both waits ended", mergewindow.Held, 1)
}
