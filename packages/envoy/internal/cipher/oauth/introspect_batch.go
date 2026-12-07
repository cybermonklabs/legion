package oauth

import (
	"context"
	"errors"

	"authelia.com/provider/oauth2"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// IntrospectionResult is one position of IntrospectBatch: the answer Introspect constructs, or
// its error. An error has no answer, including when the hold gate cannot decide.
type IntrospectionResult struct {
	Answer oauthwire.Introspection
	Err    error
}

// IntrospectBatch answers each token in order, including duplicates. Invalid HMACs cost no
// storage read. One primary statement reads every remaining access-token row, ordinary and
// narrowed, without trying refresh storage. A failed statement fails the whole call. The issuer
// ring is pinned once, first, for every token of the call (pinIssuer), and an unreadable ring
// fails the whole call with *oauthstore.IssuerUnavailableError rather than answering any token.
func (p *Provider) IntrospectBatch(ctx context.Context, tokens []string) ([]IntrospectionResult, error) {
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
		answer, person, err := introspectionAnswer(request)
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
	// Token rows are closed before asking the gate. Four Decide calls at a time bound concurrent
	// Dispatch calls and standing reads without serializing thousands of independent people.
	// Every Decide inherits the request deadline, so the gate keeps its existing read reserve.
	verdicts := make([]hold.Verdict, len(distinct))
	var deciding errgroup.Group
	deciding.SetLimit(4)
	for i, person := range distinct {
		deciding.Go(func() error {
			verdicts[i] = p.exchange.Hold.Decide(ctx, person)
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
		results[i].Answer = p.withValidity(results[i].Answer)
	}
	return results, nil
}
