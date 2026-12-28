// packages/envoy/internal/cipher/proxy/send.go
// The last check of a request before it leaves this process. A request is decided under the policy
// its connection read answered (requests.AirlockConnection.Policy), and reading its values, minting
// and dialling can outlast that policy. So each send asks once more, on the connection it leaves on
// and before a byte is written there (lastcheck.Arm), whether the committed head still admits it. A
// request the head moved past is decided again, from its connection read on. That check is asked only
// where the transport is about to write the request, so a decision made again sends nothing the
// transport would not have sent: a request whose first connection may have carried it is there a second
// time only where the transport was sending it again itself. It is then sent again only with the
// credential the first copy carried (policyTries.repeats).
package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/lastcheck"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// triesPerPolicy bounds how often one request is decided under one policy (policyTries).
const triesPerPolicy = 3

// triesKey is the policy that one decision of a request was made under: what the committed head admits
// it by, and its revision, since a change of the policy rows moves the revision alone.
type triesKey struct {
	policyKey
	revision int64
}

func triesKeyOf(decided requests.AirlockPolicy) triesKey {
	return triesKey{policyKey: policyKeyOf(decided), revision: decided.Head.Revision}
}

// policyTries counts the decisions of one request by the rule of policy.Tries, which counts by the
// policy.Set an operation captured; a request is decided under a requests.AirlockPolicy, which holds
// none. A decision an activation or a policy change overtook counts for nothing: the count starts
// again under each policy and each revision of it, so no number of them refuses a request, and only a
// head that will not hold one policy still does.
type policyTries struct {
	last triesKey
	made int
	// copied is the value that a copy of the request carried which may have reached its service, and nil
	// while there is none.
	copied *string
}

// under reports whether the request may be decided under decided, the policy just read, and counts
// that decision.
func (t *policyTries) under(decided requests.AirlockPolicy) bool {
	if key := triesKeyOf(decided); key != t.last {
		t.last, t.made = key, 0
	}
	t.made++
	return t.made <= triesPerPolicy
}

// repeats is whether a request that carries value is a repeat of the copy that may have arrived. A
// service can hold a request, and its idempotency key, to the credential it came with, so a copy with
// another one can have the request done twice.
func (t *policyTries) repeats(value string) bool { return t.copied == nil || *t.copied == value }

// errAnswerLost is the failure of a request's first copy, which its transport reports as its own error
// where it does not send the request again.
var errAnswerLost = fmt.Errorf("the service closed the connection before it answered: %w", io.EOF)

// answerLost answers r as its first copy failed, and reports whether it did: where that copy may have
// reached its service, and the request is not to be sent there again as it was. Any other answer would
// be a refusal the activation alone made of a request that may have been done.
func (s *Server) answerLost(w http.ResponseWriter, r *http.Request, c call) bool {
	rec := answerOf(w)
	if rec == nil || rec.lost == nil {
		return false
	}
	answers := rec.lost
	rec.lost = nil
	s.log.Info(callMessage, s.callFields(rec.ID(), c, r, http.StatusBadGateway, errAnswerLost.Error())...)
	answers(w)
	return true
}

// errPolicyMoved is a send refused because the committed head no longer admits the policy the
// request was decided under. Nothing was sent on the connection it was refused on.
var errPolicyMoved = fmt.Errorf("%w: the committed head moved to another policy after the request was decided", policy.ErrPolicyStale)

// errUnsent wraps the error of a last check that refused one of the proxy's own requests, a token
// exchange or an owner lookup, where it was about to be written (unsent): the command's request it was
// made for is then decided again, or refused as that error says (unsentAnswer).
var errUnsent = errors.New("the last check before the send refused it")

// unsent is the errUnsent of a send that failed, and nil where the last check refused nothing.
func unsent(check *lastcheck.Check) error {
	if refusal, _ := check.Refusal(); refusal != nil {
		return fmt.Errorf("%w: %w", errUnsent, refusal)
	}
	return nil
}

// stillHolds is nil while the committed head admits decided, errPolicyMoved once it does not, and
// the read's own error where the head could not be read, which is no pass.
func (s *Server) stillHolds(ctx context.Context, decided requests.AirlockPolicy) error {
	reads, endReads := s.grantReads(ctx)
	defer endReads()
	holds, err := s.grants.HoldsPolicy(reads, decided)
	switch {
	case err != nil:
		return err
	case !holds:
		return errPolicyMoved
	}
	return nil
}

// beforeSend is r with the last check of decided on it, for one RoundTrip whose context ends once its
// answer has been read. w is the answer of the command's request r carries, which is marked as one
// that may have left as the check lets it go (answerWriter.left); nil is a request of the proxy's
// own.
//
// The check is the request's final authorization: it reads the committed head, never what this process
// was told of it. An activation that commits before that read has the request decided again, and one
// that commits after it finds the request already on its way. On HTTP/2 a request can still wait
// between the two (lastcheck.Arm). It has won over the activation by then, so it finishes. A command's
// request is an open call from before that check on, and ends as one where the new policy refuses it
// (follow.go). What one of the proxy's own answers is used only by a command's request, which has a last
// check of its own.
func (s *Server) beforeSend(w http.ResponseWriter, r *http.Request, decided requests.AirlockPolicy) (*http.Request, *lastcheck.Check) {
	rec := answerOf(w)
	armed, check := lastcheck.Arm(r, func(ctx context.Context) error {
		if err := s.stillHolds(ctx, decided); err != nil {
			return err
		}
		rec.leaves()
		return nil
	})
	if r.Body != nil && r.Body != http.NoBody {
		armed.Body = &unsentBody{ReadCloser: r.Body, check: check}
	}
	return armed, check
}

// unsentBody is a request's body as one send reads it. Once that send is refused it reads and closes
// nothing, so the body is whole for the next decision of the request: the transport still reads into
// its buffer for a connection the check closed, and net/http's HTTP/1.1 body reads on from the command
// as it is closed.
type unsentBody struct {
	io.ReadCloser
	check *lastcheck.Check
}

func (b *unsentBody) withheld() bool {
	refusal, _ := b.check.Refusal()
	return refusal != nil
}

func (b *unsentBody) Read(p []byte) (int, error) {
	if b.withheld() {
		return 0, errPolicyMoved
	}
	return b.ReadCloser.Read(p)
}

func (b *unsentBody) Close() error {
	if b.withheld() {
		return nil
	}
	return b.ReadCloser.Close()
}

// unsentAnswer is what becomes of a request whose last check answered err where it was about to be
// written: again where the policy moved, so it is decided again, and otherwise the refusal it is
// answered with, by the one rule for a failed read (grantRefusal).
func (s *Server) unsentAnswer(ctx context.Context, err error) (again bool, status int, code, why string) {
	if errors.Is(err, errPolicyMoved) {
		return true, 0, "", ""
	}
	status, code, why = s.grantRefusal(ctx, "policy", err)
	return false, status, code, why
}

// refusedSend is unsentAnswer for a RoundTrip that failed: a zero status, and not again, where the
// last check refused nothing and the failure is the transport's own.
//
// The check can refuse a request on its second connection, where the first may have carried it to its
// service. It is decided again there too, and reaches its service no more often than it would with no
// activation: the transport comes to a second connection only for a request it would send again itself.
// That is one its peer did not take up, one it wrote nothing of, or, on a kept HTTP/1.1 connection that
// ended before any answer, one that HTTP lets a client repeat, with no body it has read from. Any other
// request that breaks there fails with the transport's own error, and is not decided again. Nor is one
// sent again that may have arrived, where the next policy refuses it or gives it another credential: it
// fails with that same error (answerLost).
func (s *Server) refusedSend(ctx context.Context, check *lastcheck.Check) (again bool, status int, code, why string) {
	err, _ := check.Refusal()
	if err == nil {
		return false, 0, "", ""
	}
	return s.unsentAnswer(ctx, err)
}
