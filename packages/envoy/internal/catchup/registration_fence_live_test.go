//go:build natslive

package catchup_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// requestForms runs run once in each form a registration takes: whole, and in parts under a
// manifest.
func requestForms(t *testing.T, run func(t *testing.T, manifest bool)) {
	for _, manifest := range []bool{false, true} {
		name := "whole"
		if manifest {
			name = "manifest"
		}
		t.Run(name, func(t *testing.T) { run(t, manifest) })
	}
}

// registrationBody is request's body in the form manifest names: the whole request, or the manifest
// of a registration in parts that carries request's expects_change and acknowledges, whose topic
// texts and authority parts it stages under request's change first.
func registrationBody(t *testing.T, c *contextClient, request listenerwire.CatchupRegisterRequest, manifest bool) []byte {
	t.Helper()
	if !manifest {
		return encode(t, request)
	}
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	if len(request.Topics) > 0 {
		texts := make([]native.ContextPartItem, 0, len(request.Topics))
		for _, topic := range request.Topics {
			text, err := listenerwire.EncodeCatchupTopicText(topic)
			if err != nil {
				t.Fatal(err)
			}
			texts = append(texts, native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text})
		}
		sendContextPart(c, listenerwire.CatchupVerbRegister, request.Change, texts...)
	}
	for n, part := range parts {
		sendContextPart(c, listenerwire.CatchupVerbRegister, request.Change, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part})
	}
	m := native.ContextManifest{
		Change: request.Change, Kind: native.ContextChangeRegistration, Parts: uint64(len(parts)), Topics: []native.ContextManifestTopic{},
		ExpectsChange: request.ExpectsChange, Acknowledges: request.Acknowledges,
	}
	for _, digest := range topicDigests(t, request.Topics) {
		m.Topics = append(m.Topics, native.ContextManifestTopic{Digest: digest, Follows: true})
	}
	body, err := native.EncodeContextManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// registrationMoved fails t unless answer is the native context refusal registration_moved of
// change, with a retry interval of 0.
func registrationMoved(t *testing.T, what, change string, answer registrationReply) {
	t.Helper()
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalRegistrationMoved || answer.Refusal.Change != change || answer.Refusal.RetryAfterMs != 0 {
		raw, _ := json.Marshal(answer)
		t.Errorf("%s answered %s, want registration_moved of %s with a retry interval of 0", what, raw, change)
	}
}

func TestARegistrationCannotReplaceAnActivationAfterItsTailCheck(t *testing.T) {
	requestForms(t, func(t *testing.T, manifest bool) {
		r := newRig(t, rigConfig{})
		a, histories, logs := startGate(r)
		g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
		first := r.contextOf(1, rigSession, 0)
		first.registered(betaTopic)
		observed := registeredTail(t, "the first client's flagged tail check", requestTail(t, first, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}))
		first.followed(gammaTopic)
		transferID := id.New()
		histories.Set(rigSession, moved(t, transferID))
		key := g.put(g.key(native.TransferOpen, transferID, ""))
		second := r.contextOf(2, rigSession, 0)
		activated := g.activation(second, second.registerWith(second.registerRequest(betaTopic)), key)
		request := first.registerRequest(betaTopic)
		request.ExpectsChange = new(observed.Registration.Change)
		body := registrationBody(t, first, request, manifest)
		before := r.writer.Head(first.sid, first.ctx).Revision
		bucket := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		registrationMoved(t, "the stale registration", request.Change, askContext[listenerwire.CatchupRegisterResult](first, listenerwire.CatchupVerbRegister, body))
		committedNothing(t, r, first, "the stale registration", before, bucket)
		next := registeredTail(t, "the next flagged tail check", requestTail(t, first, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}))
		if next.Registration.Change != activated.Commit.Change || next.Registration.Transfer == nil || next.Registration.Transfer.ID != transferID || !at(next.Registration.Place, key.Commit.Transition.Place) || !slices.Equal(next.Registration.Accepted, activated.Accepted) {
			t.Errorf("the next tail check answered %s, want the activation %s", jsonText(t, next.Registration), jsonText(t, activated))
		}
	})
}

func TestAFoundRegistrationAnswersBeforeApplyingItsExpectedChange(t *testing.T) {
	requestForms(t, func(t *testing.T, manifest bool) {
		r := newRig(t, rigConfig{})
		r.start("a", 0, replicaConfig{})
		c := r.contextOf(1, rigSession, 0)
		original := c.registered(alphaTopic)
		request := c.registerRequest(betaTopic)
		request.ExpectsChange = new(original.Commit.Change)
		body := registrationBody(t, c, request, manifest)
		reply, err := native.SessionReplyPrefix(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.conn.PublishRequest(c.subject(listenerwire.CatchupVerbRegister), reply+"."+id.New(), body); err != nil {
			t.Fatal(err)
		}
		if err := c.conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		reg := testwait.Until(t, "the registration whose reply has no subscriber to commit", func() (listenerwire.CatchupHeadRegistration, bool) {
			h := r.writer.Head(c.sid, c.ctx)
			if h.Value == nil {
				return listenerwire.CatchupHeadRegistration{}, false
			}
			reg := h.Value.Registration
			return reg, reg.ID == request.Change && reg.ContextRetirementPair != nil
		})
		first := listenerwire.CatchupRegisterResult{
			Commit: native.ContextCommitAnswer{
				Change: request.Change, Seq: reg.Seq, RegistrationSeq: reg.Seq,
				RegistrationStream: reg.Stream, Watermark: reg.Watermark.ContextWatermark,
			},
			MailboxStreamID: reg.Watermark.MailboxStreamID,
		}
		for _, replaced := range []bool{false, true} {
			if replaced {
				c.registered(alphaTopic)
			}
			before := r.writer.Head(c.sid, c.ctx).Revision
			bucket := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			found := admitted(t, "the same change sent again with its original expected change", askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, body))
			if !sameCommit(found.Commit, first.Commit) || found.MailboxStreamID != first.MailboxStreamID {
				t.Errorf("the found registration answered %+v, want the first %+v", found, first)
			}
			committedNothing(t, r, c, "the found fenced registration", before, bucket)
		}
		wrong := c.registerRequest(betaTopic)
		wrong.ExpectsChange = new("")
		body = registrationBody(t, c, wrong, manifest)
		before := r.writer.Head(c.sid, c.ctx).Revision
		bucket := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		registrationMoved(t, "the request expecting no registration", wrong.Change, askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, body))
		committedNothing(t, r, c, "the refused empty expectation", before, bucket)
	})
}

func TestAnExpectedChangeOverAnUnknownOrRetiredContextAnswersItsChallenge(t *testing.T) {
	for _, row := range []struct {
		name   string
		reason string
		end    func(t *testing.T, r *rig, c *contextClient)
	}{
		{"retired", native.ContextChallengeRetired, func(t *testing.T, r *rig, c *contextClient) { c.retired() }},
		// A loss mark keeps the head's newest change, so a follow first moves it off the registration
		// the client read, as the retirement does: a check of expects_change would refuse both rows.
		{"unknown", native.ContextChallengeUnknown, func(t *testing.T, r *rig, c *contextClient) {
			c.followed(betaTopic)
			markedLost(t, r, c, listenerwire.CatchupLostKept)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			requestForms(t, func(t *testing.T, manifest bool) {
				r := newRig(t, rigConfig{})
				r.start("a", 0, replicaConfig{})
				c := r.contextOf(1, rigSession, 0)
				c.registered(alphaTopic)
				observed := registeredTail(t, "the flagged tail check of the registration in force", requestTail(t, c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}))
				row.end(t, r, c)
				request := c.registerRequest(alphaTopic)
				request.ExpectsChange = new(observed.Registration.NewestChange)
				body := registrationBody(t, c, request, manifest)
				revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
				fences := publishesOn(t, r, fenceSubject(t, c.sid))
				challenge := challenged(t, "the registration expecting the change it read", askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, body))
				if challenge.Change != request.Change || challenge.Challenge.Reason != row.reason {
					t.Errorf("the registration expecting %s over a context that classifies %s answered %+v, want its %s challenge", observed.Registration.NewestChange, row.name, challenge, row.reason)
				}
				want := 0
				if row.reason == native.ContextChallengeUnknown {
					want = 1
				}
				fencedNothing(t, r, c, "the challenged registration", revision, before, fences, want)
			})
		})
	}
}

func TestATailCheckReportsTheSessionLatchAfterTheActivatingDescriptorWasReplaced(t *testing.T) {
	r := newRig(t, rigConfig{})
	a, histories, logs := startGate(r)
	g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
	ordinary := r.contextOf(1, rigSession, 0)
	ordinary.registered(betaTopic)
	request := listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}
	before := registeredTail(t, "before any activation", requestTail(t, ordinary, request))
	if before.Registration.SessionTransfer != "" || before.Registration.SessionPlace != nil || before.Registration.Transfer != nil || before.Registration.Place != nil || before.Registration.Accepted != nil || before.Registration.Follows != nil {
		t.Fatalf("the pre-activation check answered %s, want no transfer, no place and no follows", jsonText(t, before.Registration))
	}
	transferID := id.New()
	histories.Set(rigSession, moved(t, transferID))
	key := g.put(g.key(native.TransferOpen, transferID, ""))
	activated, answer := g.register(1, nil)
	g.activation(activated, answer, key)
	for _, c := range []*contextClient{ordinary, activated} {
		if c == activated {
			c.registered(betaTopic)
			c.registered(gammaTopic)
		}
		for _, flag := range []*bool{nil, new(false), new(true)} {
			request := listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: flag}
			got := registeredTail(t, "the session activation latch", requestTail(t, c, request))
			want, place := "", got.Registration.SessionPlace == nil
			if flag != nil && *flag {
				want, place = transferID, at(got.Registration.SessionPlace, key.Commit.Transition.Place)
			}
			if got.Registration.SessionTransfer != want || !place || got.Registration.Transfer != nil || got.Registration.Place != nil || got.Registration.Accepted != nil {
				t.Errorf("the tail of %s answered %s, want session_transfer %q with its place alone, without a context activation", c.ctx, jsonText(t, got.Registration), want)
			}
		}
	}
}
