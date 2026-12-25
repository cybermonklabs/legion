package bus

import "context"

// WithStoreGate has the client ask gate before it sends each stored write: a key write, a
// conditional write (subject_messages.go), a store with no expectation (StoreUnconditional), a store
// under a publication id (StoreMessage) and each message of an atomic batch. A write gate answers an
// error for is not sent: the call returns that error, and a batch stores nothing, since its commit
// is not sent either. gate runs under the call's ctx and may wait, and answer nil, until ctx ends,
// so each send reads what else may stop it, ctx and the connection among them, once gate has
// answered.
func WithStoreGate(gate func(ctx context.Context) error) ConnectOption {
	return clientOption(func(o *connectOpts) { o.storeGate = gate })
}

type storeGate func(ctx context.Context) error

func (g storeGate) open(ctx context.Context) error {
	if g == nil {
		return nil
	}
	return g(ctx)
}
