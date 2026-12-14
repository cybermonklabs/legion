# Testing

Rules for this repository's tests that the code under test does not show.

Add a testing rule in a new file under [`docs/testing/`](testing/), rather than in this index.

No test compares, counts, requires or forbids words of a prompt part, a skill or an agent definition: [`docs/testing/no-test-reads-the-words-of-a-prompt-a-skill-or-an-agent-definition.md`](testing/no-test-reads-the-words-of-a-prompt-a-skill-or-an-agent-definition.md) states the rule.

Shared Actions artifact and log proof readers run through `.github/workflows/ci-proof-reader.yaml` and `tools/bazelci/cmd/ci-test-results`: [`docs/testing/shared-actions-proof-reader.md`](testing/shared-actions-proof-reader.md) states the contract.

Envoy's Postgres-backed Go tests run against the server `DISPATCH_TEST_DATABASE_URL` names, and the secrets broker's against the one `BROKER_TEST_DATABASE_URL` names; `packages/envoy/scripts/test-postgres.sh` starts one as CI does and sets both: [`docs/testing/the-server-dispatch_test_database_url-names.md`](testing/the-server-dispatch_test_database_url-names.md) says why a server started another way is not the same test.

The leak guard's recording push tests require the pinned strace recorder: [`docs/testing/prepush-strace-recorder.md`](testing/prepush-strace-recorder.md) documents `LEGION_PREPUSH_STRACE` and installation.

Each heading below is a section this file held before its rules moved to files of their own.
The heading stays so that a link to its anchor still lands here, and the line under it opens the rule.

## Running tests with Bazel

Moved to [`docs/testing/running-tests-with-bazel.md`](testing/running-tests-with-bazel.md#running-tests-with-bazel).

## The fixtures a test takes rather than copies

Moved to [`docs/testing/the-fixtures-a-test-takes-rather-than-copies.md`](testing/the-fixtures-a-test-takes-rather-than-copies.md#the-fixtures-a-test-takes-rather-than-copies).

## A test database's teardown waits for its binary

Moved to [`docs/testing/a-test-databases-teardown-waits-for-its-binary.md`](testing/a-test-databases-teardown-waits-for-its-binary.md#a-test-databases-teardown-waits-for-its-binary).

## Bun tests

Moved to [`docs/testing/bun-tests.md`](testing/bun-tests.md#bun-tests).

## Which bun tests a CI job ran

Moved to [`docs/testing/which-bun-tests-a-ci-job-ran.md`](testing/which-bun-tests-a-ci-job-ran.md#which-bun-tests-a-ci-job-ran).

## A Bun test waits for its fact, and its command sets its one guard

Moved to [`docs/testing/a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md`](testing/a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md#a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard).

## A test that looks for a process it started

Moved to [`docs/testing/a-test-that-looks-for-a-process-it-started.md`](testing/a-test-that-looks-for-a-process-it-started.md#a-test-that-looks-for-a-process-it-started).

## A Go test that starts a copy of its own test binary

Moved to [`docs/testing/a-go-test-that-starts-a-copy-of-its-own-test-binary.md`](testing/a-go-test-that-starts-a-copy-of-its-own-test-binary.md#a-go-test-that-starts-a-copy-of-its-own-test-binary).

## The act rule of a Dispatch unit test

Moved to [`docs/testing/the-act-rule-of-a-dispatch-unit-test.md`](testing/the-act-rule-of-a-dispatch-unit-test.md#the-act-rule-of-a-dispatch-unit-test).

## A Dispatch unit test runs in random order

Moved to [`docs/testing/a-dispatch-unit-test-runs-in-random-order.md`](testing/a-dispatch-unit-test-runs-in-random-order.md#a-dispatch-unit-test-runs-in-random-order).

## A Dispatch browser row

Moved to [`docs/testing/a-dispatch-browser-row.md`](testing/a-dispatch-browser-row.md#a-dispatch-browser-row).

## Unix sockets in Go tests

Moved to [`docs/testing/unix-sockets-in-go-tests.md`](testing/unix-sockets-in-go-tests.md#unix-sockets-in-go-tests).

## A test in a package whose tests run beside each other

Moved to [`docs/testing/a-test-in-a-package-whose-tests-run-beside-each-other.md`](testing/a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other).

## A test in `internal/dispatch/api`, `internal/dispatch/docs` or the daemon's `internal/intake` runs beside the others

Moved to [`docs/testing/a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others.md`](testing/a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others.md#a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others).

## A test in a daemon package that states the rule runs beside the others

Moved to [`docs/testing/a-test-in-a-daemon-package-that-states-the-rule-runs-beside-the-others.md`](testing/a-test-in-a-daemon-package-that-states-the-rule-runs-beside-the-others.md#a-test-in-a-daemon-package-that-states-the-rule-runs-beside-the-others).

## A test in the broker's `requests`, `api` or `cmd/cipherd` package runs beside the others

Moved to [`docs/testing/a-test-in-the-brokers-requests-api-or-cmdcipherd-package-runs-beside-the-others.md`](testing/a-test-in-the-brokers-requests-api-or-cmdcipherd-package-runs-beside-the-others.md#a-test-in-the-brokers-requests-api-or-cmdcipherd-package-runs-beside-the-others).

## A test in `packages/daemon/internal/workspace` keeps its runner's state local

Moved to [`docs/testing/a-test-in-packagesdaemoninternalworkspace-keeps-its-runners-state-local.md`](testing/a-test-in-packagesdaemoninternalworkspace-keeps-its-runners-state-local.md#a-test-in-packagesdaemoninternalworkspace-keeps-its-runners-state-local).

## A daemon test writes a file it then executes with `internal/execfile`

Moved to [`docs/testing/a-daemon-test-writes-a-file-it-then-executes-with-internalexecfile.md`](testing/a-daemon-test-writes-a-file-it-then-executes-with-internalexecfile.md#a-daemon-test-writes-a-file-it-then-executes-with-internalexecfile).

## A test in `packages/daemon/internal/runtime/sandbox` runs beside the others

Moved to [`docs/testing/a-test-in-packagesdaemoninternalruntimesandbox-runs-beside-the-others.md`](testing/a-test-in-packagesdaemoninternalruntimesandbox-runs-beside-the-others.md#a-test-in-packagesdaemoninternalruntimesandbox-runs-beside-the-others).

## A test in Dispatch's smaller packages runs beside the others

Moved to [`docs/testing/a-test-in-dispatchs-smaller-packages-runs-beside-the-others.md`](testing/a-test-in-dispatchs-smaller-packages-runs-beside-the-others.md#a-test-in-dispatchs-smaller-packages-runs-beside-the-others).

## Go's package deadline

Moved to [`docs/testing/gos-package-deadline.md`](testing/gos-package-deadline.md#gos-package-deadline).

## A cleanup's closure or argument holds nothing that reaches its object

Moved to [`docs/testing/a-cleanups-closure-or-argument-holds-nothing-that-reaches-its-object.md`](testing/a-cleanups-closure-or-argument-holds-nothing-that-reaches-its-object.md#a-cleanups-closure-or-argument-holds-nothing-that-reaches-its-object).

## The server `LEGION_TEST_PG_DSN` names

Moved to [`docs/testing/the-server-legion_test_pg_dsn-names.md`](testing/the-server-legion_test_pg_dsn-names.md#the-server-legion_test_pg_dsn-names).

## A database a Go test creates

Moved to [`docs/testing/a-database-a-go-test-creates.md`](testing/a-database-a-go-test-creates.md#a-database-a-go-test-creates).

## A test reads a lock wait from pg_locks

Moved to [`docs/testing/a-test-reads-a-lock-wait-from-pg_locks.md`](testing/a-test-reads-a-lock-wait-from-pg_locks.md#a-test-reads-a-lock-wait-from-pg_locks).

## A file a test runs

Moved to [`docs/testing/a-file-a-test-runs.md`](testing/a-file-a-test-runs.md#a-file-a-test-runs).

## A Go test that opens a NATS client

Moved to [`docs/testing/a-go-test-that-opens-a-nats-client.md`](testing/a-go-test-that-opens-a-nats-client.md#a-go-test-that-opens-a-nats-client).

## A test that deletes a KV watcher's consumer

Moved to [`docs/testing/a-test-that-deletes-a-kv-watchers-consumer.md`](testing/a-test-that-deletes-a-kv-watchers-consumer.md#a-test-that-deletes-a-kv-watchers-consumer).

## A test that reads `GET /api/v1/references?since=` waits for the horizon

Moved to [`docs/testing/a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon.md`](testing/a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon.md#a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon).

## A test that waits for the event feed's first frame

Moved to [`docs/testing/a-test-that-waits-for-the-event-feeds-first-frame.md`](testing/a-test-that-waits-for-the-event-feeds-first-frame.md#a-test-that-waits-for-the-event-feeds-first-frame).

## A document test that waits for a room's appends

Moved to [`docs/testing/a-document-test-that-waits-for-a-rooms-appends.md`](testing/a-document-test-that-waits-for-a-rooms-appends.md#a-document-test-that-waits-for-a-rooms-appends).

## A test that reads a model request's messages

Moved to [`docs/testing/a-test-that-reads-a-model-requests-messages.md`](testing/a-test-that-reads-a-model-requests-messages.md#a-test-that-reads-a-model-requests-messages).

## A `legion gh` test that spends a session's REST budget

Moved to [`docs/testing/a-legion-gh-test-that-spends-a-sessions-rest-budget.md`](testing/a-legion-gh-test-that-spends-a-sessions-rest-budget.md#a-legion-gh-test-that-spends-a-sessions-rest-budget).

## A writer a test holds

Moved to [`docs/testing/a-writer-a-test-holds.md`](testing/a-writer-a-test-holds.md#a-writer-a-test-holds).

## A fake HTTP server whose client gives up on requests

Moved to [`docs/testing/a-fake-http-server-whose-client-gives-up-on-requests.md`](testing/a-fake-http-server-whose-client-gives-up-on-requests.md#a-fake-http-server-whose-client-gives-up-on-requests).

## A request on `http.DefaultTransport` beside other tests' servers

Moved to [`docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md`](testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md#a-request-on-httpdefaulttransport-beside-other-tests-servers).

## The sandbox rig's fake refuses a failed patch test as the API server does

Moved to [`docs/testing/the-sandbox-rigs-fake-refuses-a-failed-patch-test-as-the-api-server-does.md`](testing/the-sandbox-rigs-fake-refuses-a-failed-patch-test-as-the-api-server-does.md#the-sandbox-rigs-fake-refuses-a-failed-patch-test-as-the-api-server-does).

## A test that starts jj or git names a working directory

Moved to [`docs/testing/a-test-that-starts-jj-or-git-names-a-working-directory.md`](testing/a-test-that-starts-jj-or-git-names-a-working-directory.md#a-test-that-starts-jj-or-git-names-a-working-directory).

## A test that starts jj or git inherits no pod's environment

Moved to [`docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md`](testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md#a-test-that-starts-jj-or-git-inherits-no-pods-environment).

## Containers a test starts

Moved to [`docs/testing/containers-a-test-starts.md`](testing/containers-a-test-starts.md#containers-a-test-starts).

## A CI job that failed with no log at all

Moved to [`docs/testing/a-ci-job-that-failed-with-no-log-at-all.md`](testing/a-ci-job-that-failed-with-no-log-at-all.md#a-ci-job-that-failed-with-no-log-at-all).

## When each shell harness ran its cases

Moved to [`docs/testing/when-each-shell-harness-ran-its-cases.md`](testing/when-each-shell-harness-ran-its-cases.md#when-each-shell-harness-ran-its-cases).

## Which tests a CI job ran

Moved to [`docs/testing/which-tests-a-ci-job-ran.md`](testing/which-tests-a-ci-job-ran.md#which-tests-a-ci-job-ran).

## The CPU time of each test binary

Moved to [`docs/testing/the-cpu-time-of-each-test-binary.md`](testing/the-cpu-time-of-each-test-binary.md#the-cpu-time-of-each-test-binary).

## What a spec costs the browser lane

Moved to [`docs/testing/what-a-spec-costs-the-browser-lane.md`](testing/what-a-spec-costs-the-browser-lane.md#what-a-spec-costs-the-browser-lane).

## A test asserts no count of work a broker may repeat

Moved to [`docs/testing/a-test-asserts-no-count-of-work-a-broker-may-repeat.md`](testing/a-test-asserts-no-count-of-work-a-broker-may-repeat.md#a-test-asserts-no-count-of-work-a-broker-may-repeat).
