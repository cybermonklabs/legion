# Request options on the test's goroutine

Envoy's bus and listener request-option helpers fail the test when its give-up has already passed, before a nonpositive wait reaches nats.go.
Build those options on the test's own goroutine before starting background work.
A helper that can fail must receive the current subtest's handle when a subtest calls it.
Prepare every worker's options before launching any worker, so a later option failure leaves no earlier worker waiting for a gate the test will never open.
