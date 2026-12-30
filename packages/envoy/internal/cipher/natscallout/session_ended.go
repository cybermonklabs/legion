package natscallout

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// sessionEnded refuses a session's token whose pod or account the operator has ended, also while the broker
// still calls the token live: the broker stores an end in a database of its own.
func sessionEnded(ctx context.Context, deps Deps, records oauthwire.TokenRecords) *Refusal {
	if records.Pod == "" && records.Account == "" {
		return nil
	}
	ended, unread := serviceEnded(ctx, deps, identity.Caller{
		Pod: records.Pod, Account: identity.Account{Address: records.Account}, IssuedAt: time.Unix(records.Issued, 0),
	})
	switch {
	case unread != nil:
		return refuse(labelLoginDatabase, "whether the operator has ended the pod or the account of this token cannot be read now, try again").because(unread)
	case ended:
		return refuse(labelServiceEnded, "service ended: the operator has ended the pod that this token comes from, or the tokens of its account up to the one that was traded for it")
	}
	return nil
}
