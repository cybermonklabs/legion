# Testing

Rules for this repository's tests that the code under test does not show.

Add a testing rule in a new file under [`docs/testing/`](testing/), rather than in this index.

## Sections

- [The fixtures a test takes rather than copies](testing/the-fixtures-a-test-takes-rather-than-copies.md#the-fixtures-a-test-takes-rather-than-copies)

- [A test database's teardown waits for its binary](testing/a-test-databases-teardown-waits-for-its-binary.md#a-test-databases-teardown-waits-for-its-binary)

- [Bun tests](testing/bun-tests.md#bun-tests)

- [Which bun tests a CI job ran](testing/which-bun-tests-a-ci-job-ran.md#which-bun-tests-a-ci-job-ran)

- [A Bun test waits for its fact, and its command sets its one guard](testing/a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md#a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard)

- [A test that looks for a process it started](testing/a-test-that-looks-for-a-process-it-started.md#a-test-that-looks-for-a-process-it-started)

- [A Go test that starts a copy of its own test binary](testing/a-go-test-that-starts-a-copy-of-its-own-test-binary.md#a-go-test-that-starts-a-copy-of-its-own-test-binary)

- [The act rule of a Dispatch unit test](testing/the-act-rule-of-a-dispatch-unit-test.md#the-act-rule-of-a-dispatch-unit-test)

- [A Dispatch unit test runs in random order](testing/a-dispatch-unit-test-runs-in-random-order.md#a-dispatch-unit-test-runs-in-random-order)

- [A Dispatch browser row](testing/a-dispatch-browser-row.md#a-dispatch-browser-row)

- [Unix sockets in Go tests](testing/unix-sockets-in-go-tests.md#unix-sockets-in-go-tests)

- [A test in a package whose tests run beside each other](testing/a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other)

- [A test in `internal/dispatch/api`, `internal/dispatch/docs` or the daemon's `internal/intake` runs beside the others](testing/a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others.md#a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others)

- [A test in a daemon package that states the rule runs beside the others](testing/a-test-in-a-daemon-package-that-states-the-rule-runs-beside-the-others.md#a-test-in-a-daemon-package-that-states-the-rule-runs-beside-the-others)

- [A test in the broker's `requests`, `api` or `cmd/cipherd` package runs beside the others](testing/a-test-in-the-brokers-requests-api-or-cmdcipherd-package-runs-beside-the-others.md#a-test-in-the-brokers-requests-api-or-cmdcipherd-package-runs-beside-the-others)

- [A test in `packages/daemon/internal/workspace` keeps its runner's state local](testing/a-test-in-packagesdaemoninternalworkspace-keeps-its-runners-state-local.md#a-test-in-packagesdaemoninternalworkspace-keeps-its-runners-state-local)

- [A daemon test writes a file it then executes with `internal/execfile`](testing/a-daemon-test-writes-a-file-it-then-executes-with-internalexecfile.md#a-daemon-test-writes-a-file-it-then-executes-with-internalexecfile)

- [A test in `packages/daemon/internal/runtime/sandbox` runs beside the others](testing/a-test-in-packagesdaemoninternalruntimesandbox-runs-beside-the-others.md#a-test-in-packagesdaemoninternalruntimesandbox-runs-beside-the-others)

- [A test in Dispatch's smaller packages runs beside the others](testing/a-test-in-dispatchs-smaller-packages-runs-beside-the-others.md#a-test-in-dispatchs-smaller-packages-runs-beside-the-others)

- [Go's package deadline](testing/gos-package-deadline.md#gos-package-deadline)

- [A cleanup's closure or argument holds nothing that reaches its object](testing/a-cleanups-closure-or-argument-holds-nothing-that-reaches-its-object.md#a-cleanups-closure-or-argument-holds-nothing-that-reaches-its-object)

- [The server `LEGION_TEST_PG_DSN` names](testing/the-server-legion_test_pg_dsn-names.md#the-server-legion_test_pg_dsn-names)

- [A database a Go test creates](testing/a-database-a-go-test-creates.md#a-database-a-go-test-creates)

- [A test reads a lock wait from pg_locks](testing/a-test-reads-a-lock-wait-from-pg_locks.md#a-test-reads-a-lock-wait-from-pg_locks)

- [A file a test runs](testing/a-file-a-test-runs.md#a-file-a-test-runs)

- [A Go test that opens a NATS client](testing/a-go-test-that-opens-a-nats-client.md#a-go-test-that-opens-a-nats-client)

- [A test that deletes a KV watcher's consumer](testing/a-test-that-deletes-a-kv-watchers-consumer.md#a-test-that-deletes-a-kv-watchers-consumer)

- [A test that reads `GET /api/v1/references?since=` waits for the horizon](testing/a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon.md#a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon)

- [A test that waits for the event feed's first frame](testing/a-test-that-waits-for-the-event-feeds-first-frame.md#a-test-that-waits-for-the-event-feeds-first-frame)

- [A document test that waits for a room's appends](testing/a-document-test-that-waits-for-a-rooms-appends.md#a-document-test-that-waits-for-a-rooms-appends)

- [A test that reads a model request's messages](testing/a-test-that-reads-a-model-requests-messages.md#a-test-that-reads-a-model-requests-messages)

- [A `legion gh` test that spends a session's REST budget](testing/a-legion-gh-test-that-spends-a-sessions-rest-budget.md#a-legion-gh-test-that-spends-a-sessions-rest-budget)

- [A writer a test holds](testing/a-writer-a-test-holds.md#a-writer-a-test-holds)

- [A fake HTTP server whose client gives up on requests](testing/a-fake-http-server-whose-client-gives-up-on-requests.md#a-fake-http-server-whose-client-gives-up-on-requests)

- [A request on `http.DefaultTransport` beside other tests' servers](testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md#a-request-on-httpdefaulttransport-beside-other-tests-servers)

- [A test that starts jj or git names a working directory](testing/a-test-that-starts-jj-or-git-names-a-working-directory.md#a-test-that-starts-jj-or-git-names-a-working-directory)

- [A test that starts jj or git inherits no pod's environment](testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md#a-test-that-starts-jj-or-git-inherits-no-pods-environment)

- [Containers a test starts](testing/containers-a-test-starts.md#containers-a-test-starts)

- [A CI job that failed with no log at all](testing/a-ci-job-that-failed-with-no-log-at-all.md#a-ci-job-that-failed-with-no-log-at-all)

- [When each shell harness ran its cases](testing/when-each-shell-harness-ran-its-cases.md#when-each-shell-harness-ran-its-cases)

- [Which tests a CI job ran](testing/which-tests-a-ci-job-ran.md#which-tests-a-ci-job-ran)

- [The CPU time of each test binary](testing/the-cpu-time-of-each-test-binary.md#the-cpu-time-of-each-test-binary)

- [What a spec costs the browser lane](testing/what-a-spec-costs-the-browser-lane.md#what-a-spec-costs-the-browser-lane)

- [A test asserts no count of work a broker may repeat](testing/a-test-asserts-no-count-of-work-a-broker-may-repeat.md#a-test-asserts-no-count-of-work-a-broker-may-repeat)
