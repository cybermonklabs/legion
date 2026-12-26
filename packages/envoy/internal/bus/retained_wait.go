package bus

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
)

type retainedWait struct {
	life               context.Context
	clock              clock.Clock
	request            setWait
	bucket             setWait
	start              setWait
	jetstream          setWait
	explicitNativeWait bool
	clientLifetime     bool
	inherited          *retainedWait
}

func retainJetStream(js nats.JetStreamContext, owner *Client, life context.Context) (nats.JetStreamContext, error) {
	if owner.effectiveRequestWait().end.IsZero() {
		return js, nil
	}
	j := js.(namedRequests)
	covered, err := j.conn.JetStream(append(slices.Clone(j.options), nats.MaxWait(noEnd))...)
	if err != nil {
		return nil, err
	}
	j.covered = covered
	j.retained = &retainedWait{life: life, clock: owner.ownClock(), request: owner.effectiveRequestWait(), bucket: owner.effectiveBucketWait(), start: owner.effectiveStartWait(), jetstream: owner.effectiveJetStreamWait(), clientLifetime: true}
	return j, nil
}

func inheritWait(explicit, retained setWait, fallback clock.Deadline) setWait {
	if explicit != (setWait{}) {
		return explicit
	}
	if retained != (setWait{}) {
		return retained
	}
	return setWait{end: fallback}
}

func (p *retainedWait) onOwner(owner *Client) *retainedWait {
	if p == nil {
		return nil
	}
	if p.inherited != nil {
		p = p.inherited
	}
	if owner == nil {
		return p
	}
	bucket, start := owner.bucketReadTimeout, owner.startGuard
	if bucket.span <= 0 && bucket.end.IsZero() {
		bucket = setWait{}
	}
	if start.span <= 0 && start.end.IsZero() {
		start = setWait{}
	}
	native := owner.requestWait
	if owner.jetStreamDefaultTimeout > 0 {
		native = setWait{span: owner.jetStreamDefaultTimeout}
	}
	resolved := *p
	resolved.inherited = p
	resolved.clock = owner.ownClock()
	resolved.request = inheritWait(owner.requestWait, p.request, owner.fallbackWaitUntil)
	resolved.bucket = inheritWait(bucket, p.bucket, owner.fallbackWaitUntil)
	resolved.start = inheritWait(start, p.start, owner.fallbackWaitUntil)
	resolved.jetstream = inheritWait(native, p.jetstream, owner.fallbackWaitUntil)
	return &resolved
}

func retainLegacyPolicy(kv nats.KeyValue, retained *retainedWait) nats.KeyValue {
	switch wrapped := kv.(type) {
	case legacyKV:
		wrapped.retained = retained
		return wrapped
	case streamMessageReads:
		wrapped.KeyValue = retainLegacyPolicy(wrapped.KeyValue, retained)
		return wrapped
	default:
		return kv
	}
}

func (j namedRequests) requests() nats.JetStreamContext {
	if j.covered != nil {
		return j.covered
	}
	return j.JetStreamContext
}

func jetStreamPolicy(js nats.JetStreamContext) *retainedWait {
	for {
		switch wrapped := js.(type) {
		case namedRequests:
			return wrapped.retained
		case refusalReads:
			js = wrapped.JetStreamContext
		case contextRequests:
			js = wrapped.JetStreamContext
		default:
			return nil
		}
	}
}

func legacyPolicy(kv nats.KeyValue) *retainedWait {
	for {
		switch wrapped := kv.(type) {
		case legacyKV:
			return wrapped.retained
		case streamMessageReads:
			kv = wrapped.KeyValue
		default:
			return nil
		}
	}
}

func (p *retainedWait) parent(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return p.life, func() {}
	}
	if p.life.Done() == nil || p.life.Done() == ctx.Done() {
		return ctx, func() {}
	}
	joined, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(p.life, cancel)
	if p.life.Err() != nil {
		cancel()
	}
	return joined, func() { stop(); cancel() }
}

func (p *retainedWait) context(ctx context.Context, wait setWait) (context.Context, context.CancelFunc) {
	parent, release := p.parent(ctx)
	bounded, cancel := wait.withContext(p.clock, parent, RequestTimeout)
	return bounded, func() { cancel(); release() }
}

func suppliedOption[T any, O any](opts []O) (value T) {
	for _, opt := range opts {
		switch given := any(opt).(type) {
		case T:
			value = given
		case *T:
			if given != nil {
				value = *given
			}
		}
	}
	return value
}

func suppliedContext[O any](opts []O) context.Context {
	for i := len(opts) - 1; i >= 0; i-- {
		var given nats.ContextOpt
		switch opt := any(opts[i]).(type) {
		case nats.ContextOpt:
			given = opt
		case *nats.ContextOpt:
			if opt == nil {
				continue
			}
			given = *opt
		default:
			continue
		}
		if given.Context == nil {
			return context.Background()
		}
		return given.Context
	}
	return nil
}

func namedOptions(j namedRequests, opts []nats.JSOpt) (context.Context, []nats.JSOpt, context.CancelFunc) {
	if j.retained == nil {
		return requestContext(opts), opts, func() {}
	}
	ctx, cancel := j.retained.context(suppliedContext(opts), j.retained.request)
	cloned := copiedOptions(opts)
	maxWait := suppliedOption[nats.MaxWait](cloned)
	if maxWait == 0 && (!j.retained.explicitNativeWait || suppliedContext(opts) != nil) {
		cloned = append(cloned, nats.Context(ctx))
	}
	return ctx, cloned, cancel
}

func publishOptions(j namedRequests, opts []nats.PubOpt) (context.Context, []nats.PubOpt, context.CancelFunc) {
	if j.retained == nil {
		return requestContext(opts), opts, func() {}
	}
	supplied := suppliedContext(opts)
	selected := false
	if supplied != nil {
		selected, _ = supplied.Value(selectedPublishAcknowledgementKey{}).(bool)
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if selected {
		ctx, cancel = j.retained.parent(supplied)
	} else {
		ctx, cancel = j.retained.context(supplied, j.retained.request)
	}
	opts = copiedOptions(opts)
	wait := suppliedOption[nats.AckWait](opts)
	if wait == 0 && (!j.retained.explicitNativeWait || suppliedContext(opts) != nil) {
		opts = append(opts, nats.Context(ctx))
	}
	return ctx, opts, cancel
}

func boundedResource[T any](ctx context.Context, conn *nats.Conn, call func() (T, error), dispose func(T)) (value T, answered bool, err error) {
	if err := ctx.Err(); err != nil {
		return value, false, err
	}
	if ctx.Done() == nil {
		value, err = call()
		return value, true, err
	}
	return startBounded(call).await(ctx, conn, dispose)
}

func (run *boundedRun[T]) await(ctx context.Context, conn *nats.Conn, dispose func(T)) (value T, answered bool, err error) {
	log := func() *slog.Logger { return loggerOwning(conn) }
	select {
	case got := <-run.answers:
		got.raise(log)
		return got.value, true, got.err
	case <-ctx.Done():
	}
	if got, ok := run.ready(); ok {
		got.raise(log)
		return got.value, true, got.err
	}
	if dispose == nil {
		return value, false, run.leave(log, ctx.Err())
	}
	run.mu.Lock()
	run.left = true
	run.mu.Unlock()
	retire := func(got boundedAnswer[T]) {
		if got.err == nil {
			dispose(got.value)
		}
	}
	if got, ok := run.ready(); ok {
		got.raise(log)
		go retire(got)
	} else {
		go func() {
			got := <-run.answers
			got.raise(log)
			retire(got)
		}()
	}
	return value, false, ctx.Err()
}

func (kv KeyValue) bucketContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if kv.retained != nil {
		return kv.retained.context(ctx, kv.retained.bucket)
	}
	return kv.owner.effectiveBucketWait().withContext(kv.owner.ownClock(), ctx, RequestTimeout)
}

func (kv KeyValue) requestContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if kv.retained != nil {
		return kv.retained.context(ctx, kv.retained.request)
	}
	return kv.owner.effectiveRequestWait().withContext(kv.owner.ownClock(), ctx, RequestTimeout)
}

func (kv KeyValue) lifetime() context.Context {
	if kv.retained != nil {
		return kv.retained.life
	}
	return context.Background()
}

func startGuardUntil(ctx context.Context, end clock.Deadline) (context.Context, context.CancelFunc) {
	bounded, release := end.WithWallDeadline(context.Background(), startHangGuard)
	defer release()
	deadline, limited := bounded.Deadline()
	if !limited {
		return context.WithCancel(ctx)
	}
	return context.WithDeadlineCause(ctx, deadline, fmt.Errorf("%w at %s: %w", errHangGuard, end, context.DeadlineExceeded))
}

func keyValueStartGuard(ctx context.Context, guard time.Duration, conn *nats.Conn, js nats.JetStreamContext) (context.Context, context.CancelFunc) {
	owner := clientOwning(conn)
	wait := owner.effectiveStartWait()
	retained := jetStreamPolicy(js).onOwner(owner)
	if retained != nil {
		wait = retained.start
	}
	end := wait.end
	if wait.span > 0 {
		guard = wait.span
		if owner != nil {
			ctx = withWaitClock(ctx, owner.ownClock())
		}
	}
	if !end.IsZero() {
		return startGuardUntil(ctx, end)
	}
	return hangGuard(ctx, guard)
}

func (j namedRequests) opaqueContext() (context.Context, context.CancelFunc) {
	if j.retained == nil {
		return context.Background(), func() {}
	}
	return j.retained.context(nil, j.retained.request)
}

func (j namedRequests) retainKeyValue(kv nats.KeyValue) nats.KeyValue {
	if kv == nil || j.retained == nil {
		return kv
	}
	open := func() (nats.KeyValue, error) { return j.JetStreamContext.KeyValue(kv.Bucket()) }
	return legacyKV{KeyValue: kv, retained: j.retained, original: open}
}

func (j namedRequests) subscribeUntil(opts []nats.SubOpt, subscribe func([]nats.SubOpt) (*nats.Subscription, error)) (*nats.Subscription, error) {
	opts = copiedOptions(opts)
	supplied := suppliedContext(opts)
	life := supplied
	if life == nil {
		life = context.Background()
	}
	release := func() {}
	if !j.retained.clientLifetime {
		life, release = j.retained.parent(life)
	}
	nativeLife := supplied
	if !j.retained.clientLifetime {
		nativeLife = life
	}
	ctx, cancel := j.retained.request.withContext(j.retained.clock, life, RequestTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	if nativeLife != nil {
		shown, _ := clock.WithShownDeadline(nativeLife)
		opts = append(opts, nats.Context(shown))
	}
	sub, _, err := startBounded(func() (*nats.Subscription, error) {
		if err := ctx.Err(); err != nil {
			release()
			return nil, err
		}
		sub, err := subscribe(opts)
		if err != nil {
			release()
		}
		return sub, err
	}).await(ctx, j.conn, func(sub *nats.Subscription) { release(); retireSubscription(sub) })
	return sub, namedOn(ctx, j.conn, err)
}

type legacyKV struct {
	nats.KeyValue
	retained *retainedWait
	original func() (nats.KeyValue, error)
}

func (kv legacyKV) readsDirectly() bool { return readsDirect(kv.KeyValue) }

func legacyCall[T any](kv legacyKV, call func() (T, error)) (T, error) {
	ctx, cancel := kv.retained.context(nil, kv.retained.request)
	defer cancel()
	value, _, err := Bounded(ctx, nil, call)
	return value, err
}

func (kv legacyKV) Get(key string) (nats.KeyValueEntry, error) {
	return legacyCall(kv, func() (nats.KeyValueEntry, error) { return kv.KeyValue.Get(key) })
}

func (kv legacyKV) GetRevision(key string, revision uint64) (nats.KeyValueEntry, error) {
	return legacyCall(kv, func() (nats.KeyValueEntry, error) { return kv.KeyValue.GetRevision(key, revision) })
}

func (kv legacyKV) Put(key string, value []byte) (uint64, error) {
	value = slices.Clone(value)
	return legacyCall(kv, func() (uint64, error) { return kv.KeyValue.Put(key, value) })
}

func (kv legacyKV) PutString(key string, value string) (uint64, error) {
	return legacyCall(kv, func() (uint64, error) { return kv.KeyValue.PutString(key, value) })
}

func (kv legacyKV) Create(key string, value []byte) (uint64, error) {
	value = slices.Clone(value)
	return legacyCall(kv, func() (uint64, error) { return kv.KeyValue.Create(key, value) })
}

func (kv legacyKV) Update(key string, value []byte, revision uint64) (uint64, error) {
	value = slices.Clone(value)
	return legacyCall(kv, func() (uint64, error) { return kv.KeyValue.Update(key, value, revision) })
}

func (kv legacyKV) Delete(key string, opts ...nats.DeleteOpt) error {
	opts = slices.Clone(opts)
	_, err := legacyCall(kv, func() (struct{}, error) { return struct{}{}, kv.KeyValue.Delete(key, opts...) })
	return err
}

func (kv legacyKV) Purge(key string, opts ...nats.DeleteOpt) error {
	opts = slices.Clone(opts)
	_, err := legacyCall(kv, func() (struct{}, error) { return struct{}{}, kv.KeyValue.Purge(key, opts...) })
	return err
}

func (kv legacyKV) Status() (nats.KeyValueStatus, error) {
	return legacyCall(kv, kv.KeyValue.Status)
}

func (kv legacyKV) Watch(keys string, opts ...nats.WatchOpt) (nats.KeyWatcher, error) {
	original, err := kv.original()
	if err != nil {
		return nil, err
	}
	return original.Watch(keys, opts...)
}

func (kv legacyKV) WatchAll(opts ...nats.WatchOpt) (nats.KeyWatcher, error) {
	original, err := kv.original()
	if err != nil {
		return nil, err
	}
	return original.WatchAll(opts...)
}

func (kv legacyKV) WatchFiltered(keys []string, opts ...nats.WatchOpt) (nats.KeyWatcher, error) {
	original, err := kv.original()
	if err != nil {
		return nil, err
	}
	return original.WatchFiltered(keys, opts...)
}

func (kv legacyKV) Keys(opts ...nats.WatchOpt) ([]string, error) {
	original, err := kv.original()
	if err != nil {
		return nil, err
	}
	return original.Keys(opts...)
}

func (kv legacyKV) ListKeys(opts ...nats.WatchOpt) (nats.KeyLister, error) {
	original, err := kv.original()
	if err != nil {
		return nil, err
	}
	return original.ListKeys(opts...)
}

func (kv legacyKV) History(key string, opts ...nats.WatchOpt) ([]nats.KeyValueEntry, error) {
	original, err := kv.original()
	if err != nil {
		return nil, err
	}
	return original.History(key, opts...)
}

func (kv legacyKV) PurgeDeletes(opts ...nats.PurgeOpt) error {
	original, err := kv.original()
	if err != nil {
		return err
	}
	return original.PurgeDeletes(opts...)
}

func (kv KeyValue) watchUntil(ctx context.Context, wait setWait, create func(context.Context) (jetstream.KeyWatcher, error)) (jetstream.KeyWatcher, error) {
	life := ctx
	release := func() {}
	if kv.retained != nil {
		life, release = kv.retained.parent(ctx)
	}
	setup, cancel := wait.withContext(kv.owner.ownClock(), life, RequestTimeout)
	defer cancel()
	life, end := context.WithCancel(life)
	shown, _ := clock.WithShownDeadline(life)
	dispose := func(watcher jetstream.KeyWatcher) { release(); end(); kv.retireWatcher(watcher) }
	watcher, answered, err := boundedResource(setup, kv.Conn(), func() (jetstream.KeyWatcher, error) { return create(shown) }, dispose)
	if answered && err == nil {
		return watcher, nil
	}
	end()
	release()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !answered {
		return nil, fmt.Errorf("bus: the create of a watcher of KV bucket %s drew no answer before %s: %w", kv.Bucket(), wait.end, err)
	}
	return nil, err
}

func (kv KeyValue) operationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	wait := kv.owner.effectiveJetStreamWait()
	if kv.retained != nil {
		wait = kv.retained.jetstream
	}
	if kv.defaultWait > 0 {
		if kv.retained != nil {
			return kv.retained.parent(ctx)
		}
		return ctx, func() {}
	}
	if kv.retained != nil {
		return kv.retained.context(ctx, wait)
	}
	if wait.end.IsZero() {
		return ctx, func() {}
	}
	return wait.withContext(kv.owner.ownClock(), ctx, RequestTimeout)
}

func (kv KeyValue) boundedModern() bool {
	return kv.retained != nil || !kv.owner.effectiveJetStreamWait().end.IsZero() || !kv.owner.effectiveBucketWait().end.IsZero()
}

func kvModernCall[T any](kv KeyValue, ctx context.Context, call func() (T, error)) (T, error) {
	if kv.boundedModern() {
		value, _, err := Bounded(ctx, nil, func() (T, error) { return watchedOn(ctx, kv.owner, kv.Conn(), call) })
		return value, err
	}
	return watchedOn(ctx, kv.owner, kv.Conn(), call)
}

func (c *Client) clickHouseContext(ctx context.Context) (context.Context, context.CancelFunc) {
	wait := c.effectiveRequestWait()
	if wait.end.IsZero() {
		return context.WithTimeout(ctx, RequestTimeout)
	}
	return wait.withContext(c.ownClock(), ctx, RequestTimeout)
}
