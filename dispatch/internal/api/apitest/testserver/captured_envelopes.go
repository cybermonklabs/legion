//go:build testhooks

package testserver

import (
	"context"

	"github.com/cybermonklabs/legion/internal/contracts"
)

// CapturedEnvelopes is a publisher that keeps what it is given and answers each item as sent.
type CapturedEnvelopes struct {
	Published []contracts.Envelope
}

func (p *CapturedEnvelopes) PublishEachWithin(_ context.Context, item contracts.Envelope, done func(string, bool, bool)) error {
	p.Published = append(p.Published, item)
	if done != nil {
		done(item.Topic, false, false)
	}
	return nil
}

func (*CapturedEnvelopes) MaxPayload(context.Context) (int64, bool) { return 1 << 20, true }
