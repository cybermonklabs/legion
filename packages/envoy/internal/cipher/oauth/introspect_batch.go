package oauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"

	"authelia.com/provider/oauth2"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// IntrospectionResult is one position of IntrospectBatch: the answer IntrospectAs constructs, or
// its error. An error has no answer, including when the hold gate cannot decide.
type IntrospectionResult struct {
	Answer oauthwire.Introspection
	Err    error
}

// IntrospectBatch answers each token in order, including duplicates, for reader, the listed
// caller (BROKER_API_ACCOUNTS) that asks, whom each token's binding holds as IntrospectAs's does.
// Invalid HMACs cost no storage read. One primary statement reads every remaining access-token
// row, ordinary and narrowed, without trying refresh storage. A failed statement fails the whole
// call. The issuer ring is pinned once, first, for every token of the call (pinIssuer), and an
// unreadable ring fails the whole call with *oauthstore.IssuerUnavailableError rather than
// answering any token. Every live position's validity is counted from one reading of the
// provider's clock, taken once every position's token checks and hold decision are done, as
// IntrospectAs counts its one answer's (withValidity). The hold gate is asked on goroutines of the
// call's own, where no HTTP server recovers a panic, so a check that panics leaves its person
// uncheckable (decideHold) rather than ending the broker.
func (p *Provider) IntrospectBatch(ctx context.Context, tokens []string, reader identity.Account) ([]IntrospectionResult, error) {
	ctx, err := p.pinIssuer(ctx)
	if err != nil {
		return nil, err
	}
	results := make([]IntrospectionResult, len(tokens))
	signatures := make([]string, 0, len(tokens))
	positions := make([]int, 0, len(tokens))
	for i, token := range tokens {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if p.strategy.Enigma.Validate(ctx, token) != nil {
			continue
		}
		if signature := p.strategy.AccessTokenSignature(ctx, token); signature != "" {
			signatures = append(signatures, signature)
			positions = append(positions, i)
		}
	}
	if len(signatures) == 0 {
		return results, nil
	}
	rows, err := p.store.GetAccessTokenSessions(ctx, signatures, func() oauth2.Session {
		return oauthstore.NewExchangeSession()
	})
	if err != nil {
		return nil, err
	}
	// people is each live token's person as its answer spells it, and slot that person's place in
	// distinct, which holds each canonical person once.
	people := make([]string, len(tokens))
	slot := make([]int, len(tokens))
	personIndex := make(map[string]int)
	var distinct []string
	// elsewhere is the batch's first position answered not live as bound to other listed callers
	// (or as a binding claim that does not read), and boundCount the count of such positions,
	// logged once after the loop (boundElsewhere.log).
	var elsewhere *boundElsewhere
	boundCount := 0
	for i, row := range rows {
		at := positions[i]
		switch {
		case errors.Is(row.Err, oauth2.ErrNotFound), errors.Is(row.Err, oauth2.ErrInactiveToken):
			continue
		case row.Err != nil:
			results[at].Err = row.Err
			continue
		}
		if err := p.strategy.ValidateAccessToken(ctx, row.Request, tokens[at]); err != nil {
			if !notLive(err) {
				results[at].Err = brokerFailure(err)
			}
			continue
		}
		// The library's scalar introspector merges the stored request into a fresh access
		// request. Keep its scope deduplication and session mapping here too.
		request := oauth2.NewAccessRequest(row.Request.GetSession())
		request.Merge(row.Request)
		answer, person, refused, err := introspectionAnswer(request, reader)
		if refused != nil {
			if elsewhere == nil {
				elsewhere = refused
			}
			boundCount++
		}
		results[at] = IntrospectionResult{Answer: answer, Err: err}
		if err != nil || !answer.Active {
			continue
		}
		people[at] = person
		if person != "" {
			canonical := record.CanonicalLogin(person)
			index, found := personIndex[canonical]
			if !found {
				index = len(distinct)
				personIndex[canonical] = index
				distinct = append(distinct, person)
			}
			slot[at] = index
		}
	}
	if elsewhere != nil {
		elsewhere.log(boundCount)
	}
	// Token rows are closed before asking the gate. Four Decide calls at a time bound concurrent
	// Dispatch calls and standing reads without serializing thousands of independent people.
	// Every Decide inherits the request deadline, so the gate keeps its existing read reserve.
	verdicts := make([]hold.Verdict, len(distinct))
	var deciding errgroup.Group
	deciding.SetLimit(4)
	for i, person := range distinct {
		deciding.Go(func() error {
			verdicts[i] = p.decideHold(ctx, person)
			return nil
		})
	}
	_ = deciding.Wait()
	for i := range results {
		if people[i] != "" {
			verdict := verdicts[slot[i]]
			// Decide canonicalizes the lookup but retains its caller's spelling in Words.
			// Reuse the decision while keeping each scalar refusal's original spelling.
			verdict.Person = people[i]
			results[i].Answer, results[i].Err = HoldAnswer(results[i].Answer, verdict)
		}
	}
	now := p.validityNow()
	for i := range results {
		results[i].Answer = withValidity(results[i].Answer, now)
	}
	return results, nil
}

// decideHold is the hold gate's verdict on person (hold.Gate.Decide) for IntrospectBatch, which
// asks it on a goroutine of its own, where no HTTP server recovers a panic. A check that panics is
// the person's verdict, Uncheckable, so each of their positions is a *HoldUncheckableError (503
// HOLD_UNCHECKABLE) and none is answered inactive. Its Err names the panic's value, and the panic
// is logged once at ERROR with its stack.
func (p *Provider) decideHold(ctx context.Context, person string) (verdict hold.Verdict) {
	defer func() {
		if r := recover(); r != nil {
			err := fmt.Errorf("hold: checking whether Dispatch holds %s panicked: %v", person, r)
			slog.Error("broker: a batch introspection's hold check panicked", "error", err, "stack", string(debug.Stack()))
			verdict = hold.Verdict{Kind: hold.Uncheckable, Person: person, Err: err}
		}
	}()
	return p.exchange.Hold.Decide(ctx, person)
}
