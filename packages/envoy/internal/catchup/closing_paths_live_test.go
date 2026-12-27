//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type closingPath struct {
	name  string
	start func(*closingSendCase, *client) closingResult
}

var closingPaths = []closingPath{
	{"own_mailbox", func(c *closingSendCase, n *client) closingResult { return c.mail(n, false) }},
	{"merged_view", func(c *closingSendCase, n *client) closingResult { return c.mail(n, true) }},
	{"inherited_read", func(c *closingSendCase, n *client) closingResult {
		a, f := n.inherit("", nil)
		return closingResult{inherited: &a, frames: f}
	}},
	{"stored_read", func(c *closingSendCase, n *client) closingResult {
		a := n.storedRead(readAfter(c.subject, c.r.writer.NotificationsIdentity(), 0, 100))
		return closingResult{stored: &a}
	}},
}

type closingResult struct {
	answer    *listenerwire.CatchupCatchupAnswer
	inherited *listenerwire.CatchupInheritedAnswer
	stored    *listenerwire.CatchupStoredReadAnswer
	frames    []delivery
}

func (r closingResult) String() string {
	switch {
	case r.answer != nil:
		return encoded(*r.answer)
	case r.inherited != nil:
		return encoded(*r.inherited)
	case r.stored != nil:
		return encoded(*r.stored)
	default:
		return "no read answer"
	}
}

type closingSendCase struct {
	t       *testing.T
	r       *rig
	a       *replica
	n, m    *client
	subject string
	copies  []uint64
	path    closingPath
}

func newClosingSendCase(t *testing.T, path closingPath, hook func(context.Context, bus.SubjectWrite)) *closingSendCase {
	t.Helper()
	return newClosingSendCaseWith(t, path, catchup.Hooks{SendHeld: hook})
}

func newClosingSendCaseWith(t *testing.T, path closingPath, hooks catchup.Hooks, env ...string) *closingSendCase {
	t.Helper()
	return newClosingSendCaseWithTail(t, path, hooks, false, env...)
}

func newClosingSendCaseWithTail(t *testing.T, path closingPath, hooks catchup.Hooks, captureOwnTail bool, env ...string) *closingSendCase {
	t.Helper()
	paged := hooks.SendHeld != nil
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Name() == bus.Stream {
			store.Stream.MaxMsgSize = readSourceLimit
		}
	}})
	chains := catchuptest.NewChains()
	const pred = "ses_closing_sender"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	var firstOwnFrame atomic.Bool
	firstOwnFrame.Store(path.name == "own_mailbox" && paged && !captureOwnTail)
	framed := hooks.Framed
	hooks.Framed = func(ctx context.Context, request listenerwire.CatchupQueuedRequest, seq uint64) {
		if framed != nil {
			framed(ctx, request, seq)
		}
		if firstOwnFrame.CompareAndSwap(true, false) {
			<-ctx.Done()
		}
	}
	config := replicaConfig{chain: chains, hooks: hooks}
	if path.name == "own_mailbox" && paged && !captureOwnTail {
		config.env = []string{catchup.ReadBoundSetting + "=1s"}
	}
	config.env = append(config.env, env...)
	if hooks.SendingLife != 0 {
		r.cluster.Callout().SetSendingLife(hooks.SendingLife)
	}
	a := r.start("a", 0, config)
	r.cover(a)
	c := &closingSendCase{t: t, r: r, a: a, path: path, subject: contracts.GithubSubject("acme", "closing", "push.branch.main")}
	c.n = r.client(1, r.publicContext(rigSession, closingListed))
	c.m = r.client(1, r.publicContext(rigSession, closingListed, closingP))
	r.writer.AuthorityRecord("acme", "closing", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "closing", Projects: []string{closingP}}}})
	c.pass(native.ProjectVisibilityPublic, 10)
	budget := must(native.StoredReadPageBudgetBytes(readSourceLimit))
	body := []byte(strings.Repeat("p", int(budget*2/5)))
	if !paged {
		body = []byte("P's copy")
	}
	clients := [2]*client{c.n, c.m}
	if captureOwnTail {
		clients[0], clients[1] = clients[1], clients[0]
	}
	for _, n := range clients {
		sid, cid := rigSession, n.ctx
		if path.name == "merged_view" {
			cid = newContext()
		}
		if path.name == "inherited_read" {
			sid, cid = pred, newContext()
		}
		agent := catchuptest.SessionCopy{SessionID: sid, ContextID: cid, OriginSubject: contracts.AgentSubject(closingP, sid), Data: body}
		mail := []catchuptest.SessionCopy{agent, agent, agent}
		if captureOwnTail && n == c.n {
			mail = mail[:1]
		}
		if path.name == "merged_view" {
			github := catchuptest.SessionCopy{
				SessionID: sid, ContextID: cid, SessionContexts: []string{cid, c.n.ctx, c.m.ctx}, OriginSubject: c.subject,
				Data: githubEvent(t, c.subject, fmt.Sprintf(`{"kind":"push","repo":"acme/closing","head_subject":%q}`, body)),
			}
			mail = []catchuptest.SessionCopy{agent, agent, github, github}
		}
		for _, stored := range mail {
			seq := r.writer.SessionCopy(stored)
			if n == c.n {
				c.copies = append(c.copies, seq)
			}
		}
	}
	for range 3 {
		r.writer.Notification(c.subject, repositoryEvent(t, c.subject, "acme/closing"))
	}
	return c
}
func (c *closingSendCase) pass(visibility native.ProjectVisibility, revision uint64) {
	c.t.Helper()
	c.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, visibility, revision)}})
	requireApplied(c.t, c.a, c.r.writer.ControlIdentity(), c.r.writer.LastCopy())
}
func (c *closingSendCase) mail(n *client, mergedRead bool) closingResult {
	c.t.Helper()
	id := c.sendMail(n, mergedRead)
	a, at := n.answerOf(id)
	return closingResult{answer: &a, frames: n.framesOf(id, at)}
}

// sendMail sends the read that mail sends, and returns its request id with no wait for its answer.
func (c *closingSendCase) sendMail(n *client, mergedRead bool) string {
	c.t.Helper()
	c.r.idle(n.ctx)
	id := newRequestID()
	request := own(id, 0)
	if mergedRead {
		request = merged(id, c.r.writer.MailboxIdentity(), 0)
	}
	n.send(request)
	return id
}
func (c *closingSendCase) content(result closingResult) []uint64 {
	var got []uint64
	if result.stored != nil && result.stored.Result != nil {
		return seqsOf(*result.stored.Result)
	}
	for _, d := range result.frames {
		if d.frame.Item.Type == native.ItemTypeCopy {
			got = append(got, d.frame.Sequence)
		}
	}
	return got
}
func (c *closingSendCase) requireClosed(result closingResult) {
	c.t.Helper()
	if got := c.content(result); len(got) != 0 {
		c.t.Fatalf("%s sent closed project copies %v", c.path.name, got)
	}
	if result.stored != nil {
		refusedWith(c.t, "closed stored subject", *result.stored, listenerwire.CatchupRefusalSubjectNotVisible)
	}
}
func (c *closingSendCase) requireOpen(result closingResult) {
	c.t.Helper()
	got := c.content(result)
	if len(got) < 3 {
		c.t.Fatalf("%s sent %v, want P's copies", c.path.name, got)
	}
	if c.path.name == "merged_view" && slices.ContainsFunc(c.copies, func(seq uint64) bool { return !slices.Contains(got, seq) }) {
		c.t.Fatalf("%s sent %v, want each agent and GitHub copy of P in N's sibling mailbox, %v", c.path.name, got, c.copies)
	}
}
func (c *closingSendCase) requireWait(result closingResult) {
	c.t.Helper()
	if result.answer != nil {
		refusedUnavailable(c.t, c.path.name, result.answer.RequestID, *result.answer)
		return
	}
	if result.inherited != nil && result.inherited.Refusal != nil && result.inherited.Refusal.Code == listenerwire.CatchupRefusalUnavailable && result.inherited.Refusal.RetryAfterMs != nil {
		return
	}
	c.t.Fatalf("%s did not wait: %+v", c.path.name, result)
}
