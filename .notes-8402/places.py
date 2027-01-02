import os
E='g/packages/envoy/internal/dispatch/editorengine/'
def edit(f,subs):
    s=open(E+f).read()
    for a,b in subs:
        assert s.count(a)==1,(f,s.count(a),a[:80]); s=s.replace(a,b)
    open(E+f,'w').write(s)
edit('engine.go',[('''	// RoomBytes is the heap''','''	// LargeRequest is the size, in bytes, from which a request counts as large. The large requests
	// together take at most half of the instances, so that no small one waits for them.
	LargeRequest = 128 << 10
	// RoomBytes is the heap''')])
edit('engine_v8.go',[
('''	idle       chan *instance
	empty      chan struct{}
''','''	idle       chan *instance
	empty      chan struct{}
	large      chan struct{}
'''),
('''		empty:  make(chan struct{}, config.Instances),
''','''		empty:  make(chan struct{}, config.Instances),
		large:  make(chan struct{}, max(1, config.Instances/2)),
'''),
('''	if err := e.prepare(inst, schema, version); err != nil {
		e.replace(inst)
''','''	if err := e.prepare(inst, schema, version); err != nil {
		e.replace(inst, func() {})
'''),
('''// src/engine-host.ts declares them, and an error inside the editor's code is an answer too.
func (e *Engine) Call(ctx context.Context, request []byte) (string, error) {
''','''// src/engine-host.ts declares them, and an error inside the editor's code is an answer too. It
// waits for an idle instance, and a request of LargeRequest or more first for its place among those
// that large requests may take. Hold no database connection and no lock over a large request.
func (e *Engine) Call(ctx context.Context, request []byte) (answer string, err error) {
'''),
('''	inst, err := e.acquire(ctx)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	schema, version := e.schema, e.version
	e.mu.Unlock()
	var answer string
	if err = e.prepare(inst, schema, version); err == nil {
		answer, err = inst.call(ctx, e.config.CPULimit, string(request))
	}
	if err != nil {
		e.replace(inst)
		return "", err
	}
	e.put(inst)
	return answer, nil
}
''','''	leave, err := e.enter(ctx, len(request))
	if err != nil {
		return "", err
	}
	var inst *instance
	answered := false
	defer func() {
		switch {
		case inst == nil:
			leave()
		case answered:
			e.put(inst)
			leave()
		default:
			e.replace(inst, leave)
		}
	}()
	if inst, err = e.acquire(ctx); err != nil {
		return "", err
	}
	e.mu.Lock()
	schema, version := e.schema, e.version
	e.mu.Unlock()
	if err := e.prepare(inst, schema, version); err != nil {
		return "", err
	}
	answer, err = inst.call(ctx, e.config.CPULimit, string(request))
	answered = err == nil
	return answer, err
}

func (e *Engine) enter(ctx context.Context, size int) (leave func(), err error) {
	if size < LargeRequest {
		return func() {}, nil
	}
	select {
	case <-e.done:
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	case e.large <- struct{}{}:
		return func() { <-e.large }, nil
	}
}
'''),
('''func (e *Engine) replace(inst *instance) {
	inst.dispose()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		heaps.give(e.config.HeapLimit)
		return
	}
	e.starting.Go(func() {
''','''func (e *Engine) replace(inst *instance, leave func()) {
	inst.dispose()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		heaps.give(e.config.HeapLimit)
		leave()
		return
	}
	e.starting.Go(func() {
		defer leave()
'''),
])
edit('instance.go',[
('''	watch := startWatch(ctx, inst.iso, limit)
''','''	watch := startWatch(ctx, inst.iso, limit)
	defer watch.stop()
'''),
('''	w.timer = time.AfterFunc(limit, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if left := limit - spent(); left > 0 && w.cause == nil && !w.over {
			w.timer.Reset(left)
			return
		}
		w.end(ErrCPULimit)
	})
	w.unwatch = context.AfterFunc(ctx, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.end(ctx.Err())
	})
''','''	w.unwatch = context.AfterFunc(ctx, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.end(ctx.Err())
	})
	w.timer = time.AfterFunc(limit, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if left := limit - spent(); left > 0 && w.cause == nil && !w.over {
			w.timer.Reset(left)
			return
		}
		w.end(ErrCPULimit)
	})
'''),
])
edit('limits_test.go',[
('''    return (acts[request] ?? (() => call(request)))();''','''    return (acts[request.trim()] ?? (() => call(request)))();'''),
('defer engine.replace(inst)\n','defer engine.replace(inst, func() {})\n'),
('func TestTheLargestAcceptedTextsFitInEveryInstanceAtOneTime(','func TestTheLargestAcceptedTextsFitInTheirInstancesAtOneTime('),
])
