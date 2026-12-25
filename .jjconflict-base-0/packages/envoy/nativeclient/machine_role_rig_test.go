package nativeclient_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The role rig drives a context of session s1 that holds role architect in project INFRA, at the
// epoch pair (1, 7), beside the session rig's own mailbox, activated at 3. It plays two stand-ins:
// the role service, which stores the role mailbox's items and answers each ordered role read from
// them with catch-up frames built by native.BuildServiceFrame, and the host, whose durable record
// keeps handled messages (by publication digest) and recorded gaps (by gap digest) apart, answers
// applied the first time and already_applied after, and records what it showed in order. Role
// receipts and lease reads are left to each test, which answers them through the contracts'
// canonical decoders.

const (
	roleName    = "architect"
	roleProject = "INFRA"
	roleOrigin  = "notifications.role.INFRA.architect"
)

// stored is one item the role service stores on the role mailbox: a copy, or a gap marker of
// gapKind covering covered (a lost marker covers its own sequence), or a retention descriptor
// (from, through]. pred is its stored predecessor.
type stored struct {
	seq, pred     uint64
	gapKind       string
	covered       uint64
	from, through uint64
	// publication is a copy's publication id: one message keeps it across replays and restores.
	publication string
	// body is a copy's body, nil for envelopeBody's.
	body []byte
}

func roleCopy(seq, pred uint64) stored {
	return stored{seq: seq, pred: pred, publication: fmt.Sprintf("role-publication-%d", seq)}
}

func roleGap(seq, pred uint64, kind string, covered uint64) stored {
	return stored{seq: seq, pred: pred, gapKind: kind, covered: covered}
}

func roleDescriptor(seq, pred, from, through uint64) stored {
	return stored{seq: seq, pred: pred, gapKind: native.GapKindRetention, from: from, through: through}
}

type roleRig struct {
	*rig
	subject    string
	generation uint64
	epoch      uint64
	// stream is the identity the role service reads its mailbox under and stamps on its frames.
	stream string
	// items is the role mailbox as the role service stores it, and readGaps the gaps its read
	// answers name. framed is the highest sequence of the role frames the rig sent, by identity.
	items    []stored
	readGaps []native.FrameGap
	framed   map[string]uint64
	// holdReads leaves each role read to the test, which serves it with serve. lost is the item
	// whose frame does not arrive when serve next answers a read, 0 for none.
	holdReads bool
	lost      uint64
	rec       *hostRecord
}

// hostRecord is the host stand-in's durable record.
type hostRecord struct {
	handled map[string]bool
	gaps    map[string]bool
	// shown is what the host showed, in order, and repeats what it answered already_applied for.
	shown   []string
	repeats []string
}

// newRoleRig is a role rig whose project INFRA's handled position and expiry floor are position.
func newRoleRig(t *testing.T, position uint64, opts ...func(*nativeclient.Config)) *roleRig {
	t.Helper()
	r := &roleRig{generation: 1, epoch: 7, stream: streamA, framed: map[string]uint64{}, rec: &hostRecord{handled: map[string]bool{}, gaps: map[string]bool{}}}
	r.rig = newRig(t, func(cc *nativeclient.ContextConfig) {
		activatedAt(3)(cc)
		cc.Roles = []nativeclient.HeldRole{heldRole(r.generation, r.epoch, map[string]listenerwire.RoleClaimProject{
			roleProject: {HandledPosition: position, ExpiryFloor: position},
		})}
	}, opts...)
	subject, err := native.RoleMailboxSubject(roleProject, roleName)
	if err != nil {
		t.Fatal(err)
	}
	r.subject = subject
	return r
}

// storedHeader is the header the role service stores on item, under its current identity.
func (r *roleRig) storedHeader(item stored) map[string][]string {
	r.t.Helper()
	if item.gapKind == "" {
		h, err := native.BuildRoleCopyHeader(native.RoleCopy{
			OriginSubject:   roleOrigin,
			Sender:          "s9",
			PublicationID:   native.MsgIDPublicationID(item.publication),
			OriginProject:   roleProject,
			MailboxSubject:  r.subject,
			MailboxStreamID: r.stream,
			Predecessor:     item.pred,
		})
		if err != nil {
			r.t.Fatal(err)
		}
		return h.Map()
	}
	h := map[string][]string{
		native.HeaderNatsTTL:         {native.RoleCopyTTL},
		native.HeaderMailboxStreamID: {r.stream},
		native.HeaderRolePredecessor: {native.FormatSequence(item.pred)},
		native.HeaderMarker:          {native.MarkerGap},
		native.HeaderGapKind:         {item.gapKind},
	}
	switch {
	case item.through != 0:
		h[native.HeaderGapFrom] = []string{native.FormatSequence(item.from)}
		h[native.HeaderGapThrough] = []string{native.FormatSequence(item.through)}
	case item.gapKind != native.GapKindLost:
		h[native.HeaderGapSeq] = []string{native.FormatSequence(item.covered)}
	}
	return h
}

func (r *roleRig) frame(in native.ServiceFrame, item stored) message {
	r.t.Helper()
	r.framed[r.stream] = max(r.framed[r.stream], item.seq)
	in.Stored = native.StoredCopy{Subject: r.subject, Sequence: item.seq, StoredAt: storedAt(item.seq), Headers: r.storedHeader(item)}
	in.ReadStreamID = r.stream
	h, err := native.BuildServiceFrame(in)
	if err != nil {
		r.t.Fatal(err)
	}
	var body []byte
	if item.gapKind == "" {
		body = envelopeBody(r.t, item.seq)
	}
	return message{header: h.Map(), data: body}
}

// liveRole is the live role frame of item at the rig's epoch pair.
func (r *roleRig) liveRole(item stored) message {
	return r.liveRoleAt(item, session, r.generation, r.epoch)
}

func (r *roleRig) liveRoleAt(item stored, holder string, generation, epoch uint64) message {
	r.t.Helper()
	return r.frame(native.ServiceFrame{Kind: native.FrameKindRole, Holder: holder, HolderGeneration: generation, HolderEpoch: epoch}, item)
}

// push sends the live role frame of each item and carries out what follows.
func (r *roleRig) push(items ...stored) []nativeclient.Effect {
	r.t.Helper()
	var out []nativeclient.Effect
	for _, item := range items {
		out = append(out, r.run(r.live(r.liveRole(item)))...)
	}
	return out
}

// serve answers role read read as the role service does: a catch-up frame of each stored item
// after its requested position, each chained to the one before, up to the request's frame bound,
// then its answer with readGaps, which counts the frame of item lost, though it does not arrive.
func (r *roleRig) serve(read nativeclient.SendRoleCatchup) []nativeclient.Effect {
	r.t.Helper()
	if read.Request.Project != roleProject || read.Request.Role != roleName {
		r.t.Fatalf("role read %+v, want a read of %s %s", read.Request, roleProject, roleName)
	}
	last := read.Request.Position
	var out []nativeclient.Effect
	sent := 0
	for _, item := range r.items {
		if item.seq <= read.Request.Position {
			continue
		}
		if sent == read.Request.MaxFrames {
			break
		}
		f := r.frame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: read.Request.Request, LastSequence: last}, item)
		if item.seq != r.lost {
			out = append(out, r.live(f)...)
		}
		last = item.seq
		sent++
	}
	r.lost = 0
	return append(out, r.answerRead(read, sent, last, r.readGaps)...)
}

// answerRead answers role read read with frames, last_seq last and gaps, as the contracts' canonical
// codec writes and reads them.
func (r *roleRig) answerRead(read nativeclient.SendRoleCatchup, frames int, last uint64, gaps []native.FrameGap) []nativeclient.Effect {
	r.t.Helper()
	text, err := native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Request: read.Request.Request, MailboxStreamID: r.stream, Frames: frames, LastSeq: last, Gaps: gaps}, read.Request)
	if err != nil {
		r.t.Fatal(err)
	}
	answer, err := native.DecodeRoleCatchupAnswer(text, read.Request)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.step(nativeclient.RoleCatchupAnswer{Now: r.now, Context: r.ctx, Answer: answer})
}

// scalarGap is a role read answer's gap of kind covering covered.
func scalarGap(kind string, covered uint64) native.FrameGap {
	return native.FrameGap{Kind: kind, Form: native.GapFormScalar, CoveredSeq: &covered}
}

// rangeGap is a role read answer's retention descriptor (from, through].
func rangeGap(from, through uint64) native.FrameGap {
	return native.FrameGap{Kind: native.GapKindRetention, Form: native.GapFormRange, From: &from, Through: &through}
}

// heldRole is the rig's role as a granted claim names it, held by the rig's session at
// (generation, epoch) with projects.
func heldRole(generation, epoch uint64, projects map[string]listenerwire.RoleClaimProject) nativeclient.HeldRole {
	return nativeclient.HeldRole{Role: roleName, Claim: listenerwire.RoleClaimAnswer{
		Protocol:         1,
		Holder:           listenerwire.RoleClaimHolder{Session: session},
		HolderGeneration: generation,
		HolderEpoch:      epoch,
		Projects:         projects,
	}}
}

// run carries out effects as the stand-ins do, and the effects that follow, and returns them all
// in order: the host answers each Deliver and ReportGap from its record, the role service each
// role read (unless holdReads), and each position write is confirmed.
func (r *roleRig) run(effects []nativeclient.Effect) []nativeclient.Effect {
	r.t.Helper()
	var seen []nativeclient.Effect
	for len(effects) > 0 {
		e := effects[0]
		effects = effects[1:]
		seen = append(seen, e)
		switch e := e.(type) {
		case nativeclient.Deliver:
			effects = append(effects, r.host(e.Ticket, r.handle(e.Copy))...)
		case nativeclient.ReportGap:
			effects = append(effects, r.host(e.Ticket, r.record(e.Gap))...)
		case nativeclient.SendRoleCatchup:
			if !r.holdReads {
				effects = append(effects, r.serve(e)...)
			}
		case nativeclient.WritePosition:
			effects = append(effects, r.written(e.Write)...)
		}
	}
	return seen
}

func (r *roleRig) handle(cp nativeclient.Copy) nativeclient.HostOutcome {
	what := fmt.Sprintf("copy %d", cp.MailboxSeq)
	if cp.MailboxSubject != r.subject {
		what = fmt.Sprintf("session copy %d", cp.MailboxSeq)
	}
	if r.rec.handled[cp.PublicationDigest] {
		r.rec.repeats = append(r.rec.repeats, what)
		return nativeclient.HostAlreadyApplied
	}
	r.rec.handled[cp.PublicationDigest] = true
	r.rec.shown = append(r.rec.shown, what)
	return nativeclient.HostApplied
}

// record records gap g under its gap digest; a gap of no digest (a session gap, a stream_replaced
// gap) under its kind, identity and mailbox.
func (r *roleRig) record(g nativeclient.Gap) nativeclient.HostOutcome {
	key := g.Kind + " " + g.MailboxStreamID + " " + g.MailboxSubject
	what := "gap " + g.Kind
	switch rg := g.RoleGap; {
	case g.MailboxSubject != r.subject:
		what = "session gap " + g.Kind
	case rg == nil:
	case rg.Form == native.GapFormRange:
		key, what = rg.Digest, fmt.Sprintf("gap %s (%d,%d]", g.Kind, *rg.From, *rg.Through)
	default:
		key, what = rg.Digest, fmt.Sprintf("gap %s %d", g.Kind, *rg.CoveredSeq)
	}
	if r.rec.gaps[key] {
		r.rec.repeats = append(r.rec.repeats, what)
		return nativeclient.HostAlreadyApplied
	}
	r.rec.gaps[key] = true
	r.rec.shown = append(r.rec.shown, what)
	return nativeclient.HostApplied
}

// wantShown requires the host to have shown exactly want, in order, of the role mailbox.
func (r *roleRig) wantShown(want ...string) {
	r.t.Helper()
	var got []string
	for _, s := range r.rec.shown {
		if !strings.HasPrefix(s, "session ") {
			got = append(got, s)
		}
	}
	if !slices.Equal(got, want) {
		r.t.Fatalf("the host showed %q, want %q (already applied: %q)", got, want, r.rec.repeats)
	}
}

// tail is the last sequence the stream holds under the rig's identity, which a tail answer and a
// read's answer name: of the role mailbox's items, of the role frames the rig sent, each of a
// stored copy, and of the context's own mailbox, at its position 3.
func (r *roleRig) tail() uint64 {
	tail := max(3, r.framed[r.stream])
	for _, item := range r.items {
		tail = max(tail, item.seq)
	}
	return tail
}

// connect subscribes, holds streamA from the tail answer, completes the session read with nothing,
// and lets the role read that follows be served.
func (r *roleRig) connect() []nativeclient.Effect {
	r.t.Helper()
	effects := r.tailOK(r.subscribe(), r.stream, r.tail())
	read := one[nativeclient.SendCatchup](r.t, effects)
	return r.run(append(effects, r.readDone(read.Request.RequestID, r.tail(), 3)...))
}

// reconnect drops the connection, subscribes again and returns what the subscription called for
// and the tail request it sent.
func (r *roleRig) reconnect() ([]nativeclient.Effect, string) {
	r.t.Helper()
	effects := r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	effects = append(effects, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})...)
	return effects, one[nativeclient.SendTail](r.t, effects).Request.RequestID
}

// tailed answers tail request id naming stream, completes the session read that may follow, and
// lets the role read be served.
func (r *roleRig) tailed(id, stream string) []nativeclient.Effect {
	r.t.Helper()
	effects := r.tailOK(id, stream, r.tail())
	if reads := all[nativeclient.SendCatchup](effects); len(reads) == 1 && stream == streamA {
		effects = append(effects, r.readDone(reads[0].Request.RequestID, r.tail(), 3)...)
	}
	return r.run(effects)
}

func (r *roleRig) roleView() nativeclient.RoleView {
	r.t.Helper()
	v, ok := r.m.RoleView(r.ctx, roleProject, roleName)
	if !ok {
		r.t.Fatalf("RoleView holds no role mailbox %s", r.subject)
	}
	return v
}

func (r *roleRig) fireRole(kind nativeclient.TimerKind, at time.Time) []nativeclient.Effect {
	r.t.Helper()
	r.now = at
	return r.run(r.step(nativeclient.TimerFired{Now: at, Timer: nativeclient.Timer{Kind: kind, Context: r.ctx, Mailbox: r.subject}}))
}

// request is the receipt request of seq at the epoch pair (generation, epoch).
func request(seq, generation, epoch uint64) native.RoleReceiptRequest {
	return native.RoleReceiptRequest{Role: roleName, Project: roleProject, ReceiptSeq: seq, HolderGeneration: generation, HolderEpoch: epoch}
}

// wantReceipt requires effects to send exactly one receipt, of seq at the rig's epoch pair, and
// returns it.
func (r *roleRig) wantReceipt(effects []nativeclient.Effect, seq uint64) nativeclient.SendReceipt {
	r.t.Helper()
	s := one[nativeclient.SendReceipt](r.t, effects)
	if want := request(seq, r.generation, r.epoch); !s.Request.Equal(want) {
		r.t.Fatalf("receipt %+v (refusal %+v), want the handled receipt %+v", s.Request, s.Request.Refusal, want)
	}
	return s
}

// answer gives receipt s the role service's answer text, which it decodes with the contracts'
// canonical decoder, and carries out what follows.
func (r *roleRig) answer(s nativeclient.SendReceipt, text string) []nativeclient.Effect {
	r.t.Helper()
	a, err := native.DecodeRoleReceiptAnswer([]byte(text))
	if err != nil {
		r.t.Fatalf("DecodeRoleReceiptAnswer(%s): %v", text, err)
	}
	return r.run(r.step(nativeclient.ReceiptAnswer{Now: r.now, Context: r.ctx, Attempt: s.Attempt, Request: s.Request, Answer: a}))
}

func success(seq, position uint64) string {
	return fmt.Sprintf(`{"protocol":1,"outcome":"success","receipt_seq":%d,"position":%d}`, seq, position)
}

func retry(seq, ms uint64) string {
	return fmt.Sprintf(`{"protocol":1,"outcome":"retry","receipt_seq":%d,"retry_after_ms":%d}`, seq, ms)
}

func refused(seq uint64, reason string) string {
	return fmt.Sprintf(`{"protocol":1,"outcome":"refused","receipt_seq":%d,"reason":%q}`, seq, reason)
}

// lease answers lease read rd with a lease held by holder at (generation, epoch).
func (r *roleRig) lease(rd nativeclient.ReadLease, holder string, generation, epoch uint64) []nativeclient.Effect {
	r.t.Helper()
	return r.answerLease(rd, native.RoleLeaseRead{
		Result:           native.LeaseResultLease,
		Holder:           &native.RoleLeaseHolder{Session: holder, ClientInstanceID: "instance-1", HolderState: native.HolderLive},
		HolderGeneration: generation,
		HolderEpoch:      epoch,
		ServingSide:      native.ServingRoleService,
	})
}

// answerLease answers lease read rd, whose body must name the rig's role mailbox, with read, as
// the contracts' canonical codec writes and reads both, and carries out what follows.
func (r *roleRig) answerLease(rd nativeclient.ReadLease, read native.RoleLeaseRead) []nativeclient.Effect {
	r.t.Helper()
	body, err := native.EncodeRoleLeaseReadRequest(rd.Request)
	if err != nil {
		r.t.Fatal(err)
	}
	if want := `{"protocol":1,"role":"architect","project":"INFRA"}`; string(body) != want {
		r.t.Fatalf("lease read body %s, want %s", body, want)
	}
	text, err := native.EncodeRoleLeaseRead(read)
	if err != nil {
		r.t.Fatal(err)
	}
	decoded, err := native.DecodeRoleLeaseRead(text)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.run(r.step(nativeclient.LeaseAnswer{Now: r.now, Context: r.ctx, Attempt: rd.Attempt, Read: decoded}))
}

// claim gives the context a claim answer of the role at (generation, epoch) naming position as
// project INFRA's handled position and expiry floor, and carries out what follows.
func (r *roleRig) claim(generation, epoch, position uint64) []nativeclient.Effect {
	r.t.Helper()
	return r.claimProjects(generation, epoch, map[string]listenerwire.RoleClaimProject{
		roleProject: {HandledPosition: position, ExpiryFloor: position},
	})
}

// claimProjects gives the context a claim answer of the role at (generation, epoch) naming
// projects, and carries out what follows.
func (r *roleRig) claimProjects(generation, epoch uint64, projects map[string]listenerwire.RoleClaimProject) []nativeclient.Effect {
	r.t.Helper()
	r.generation, r.epoch = generation, epoch
	return r.run(r.step(nativeclient.RoleHeld{Now: r.now, Context: r.ctx, Role: heldRole(generation, epoch, projects)}))
}

// receiptsNaming is the receipts among effects whose sequence is one of seqs.
func receiptsNaming(effects []nativeclient.Effect, seqs ...uint64) []nativeclient.SendReceipt {
	var out []nativeclient.SendReceipt
	for _, s := range all[nativeclient.SendReceipt](effects) {
		if slices.Contains(seqs, s.Request.ReceiptSeq) {
			out = append(out, s)
		}
	}
	return out
}

// deliveredSeqs is the role copies among effects the host was given, in order.
func (r *roleRig) deliveredSeqs(effects []nativeclient.Effect) []uint64 {
	var out []uint64
	for _, d := range all[nativeclient.Deliver](effects) {
		if d.Copy.MailboxSubject == r.subject {
			out = append(out, d.Copy.MailboxSeq)
		}
	}
	return out
}
