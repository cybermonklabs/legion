package bus

import "context"

// WithStoreGate has the client ask gate before it sends each stored write: a key write, a
// conditional write (subject_messages.go), a store with no expectation (StoreUnconditional), a store
// under a publication id (StoreMessage) and each message of an atomic batch. A write gate answers an
// error for is not sent: the call returns that error, and a batch stores nothing, since its commit
// is not sent either. gate may wait under the call's ctx. permission must not wait or read a
// connection: the sending goroutine asks it again after readiness and immediately before handing
// each message to nats.go. Either function may be nil.
func WithStoreGate(gate func(ctx context.Context) error, permission func() error) ConnectOption {
	return clientOption(func(o *connectOpts) { o.storeGate = storeGate{wait: gate, permission: permission} })
}

type storeGate struct {
	wait       func(context.Context) error
	permission func() error
}

func (g storeGate) open(ctx context.Context) error {
	if g.wait == nil {
		return nil
	}
	return g.wait(ctx)
}

func (g storeGate) allows() error {
	if g.permission == nil {
		return nil
	}
	return g.permission()
}
