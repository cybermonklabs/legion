package oauth

import (
	"context"
	"errors"
	"time"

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

	authorizedAt time.Time
}

// IntrospectBatch answers each token in order, including duplicates, for reader, the listed caller
// (BROKER_API_ACCOUNTS) that asks, whom each token's binding holds as IntrospectAs's does. Invalid
// HMACs cost no storage read. One primary statement reads every remaining access-token row,
// ordinary and narrowed, without trying refresh storage, and a second one reads who holds the
// session names of those that name a person. A failed statement fails the whole call. The issuer
// ring is pinned once, first, for every token of the call (pinIssuer), and an unreadable ring
// fails the whole call with *oauthstore.IssuerUnavailableError rather than answering any token.
// Every live position's validity is counted from one reading of the provider's clock, taken once
// every position's token checks and hold decision are done, as IntrospectAs counts its one
// answer's (withValidity). The hold gate turns a panicking source into an uncheckable
// verdict even on the batch's goroutines.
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
	people := make([]string, len(tokens))
	slot := make([]int, len(tokens))
	personIndex := make(map[string]int)
	var distinct []string
	var elsewhere *boundElsewhere
	boundCount := 0
	principals := make(map[int]string)
	var sessions []string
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
		request := oauth2.NewAccessRequest(row.Request.GetSession())
		request.Merge(row.Request)
		answer, person, refused, err := introspectionAnswer(request, reader, p.exchange.SessionMoveLegacyAccount)
		if refused != nil {
			if elsewhere == nil {
				elsewhere = refused
			}
			boundCount++
		}
		results[at] = IntrospectionResult{Answer: answer, Err: err, authorizedAt: request.GetRequestedAt()}
		if err != nil || !answer.Active {
			continue
		}
		if namesPersonAndSession(answer) {
			principals[at] = request.GetSession().GetUsername()
			sessions = append(sessions, answer.Session)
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
	if len(sessions) > 0 {
		holdings, err := p.store.LiveSessionHolders(ctx, sessions)
		if err != nil {
			return nil, err
		}
		for at, principal := range principals {
			answer := &results[at].Answer
			answer.SessionHeldByAnother = p.heldByAnother(holdings[answer.Session], *answer, principal)
		}
	}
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
			verdict.Person = people[i]
			results[i].Answer, results[i].Err = HoldAnswer(results[i].Answer, verdict)
		}
	}
	p.mailProjects(ctx, results)
	now := p.validityNow()
	for i := range results {
		results[i].Answer = withValidity(results[i].Answer, now)
	}
	return results, nil
}
