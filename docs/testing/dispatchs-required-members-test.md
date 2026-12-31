# Dispatch's required-members test

`TestTheServerEnforcesTheDocumentsRequiredMembers` in `packages/envoy/internal/dispatch/app` runs against the Dispatch binary that is built with `testhooks`.
It reads the v2 document that this binary serves.
The whole test starts thousands of servers and takes tens of minutes on 16 CPUs, so it runs in a build job: `go test -count=1 -v -timeout 60m -run '^TestTheServerEnforcesTheDocumentsRequiredMembers$' ./internal/dispatch/app/`.
CI's target, `//packages/envoy/internal/dispatch/app:app_required_members_test`, runs it with `-test.short`: the test prepares the caller, the state and the smallest requests of every operation, sends none of them, and exercises the scratch module's operations alone.
Each request runs in a fresh copy of one prepared database, with a fresh idempotency key, and with a proof where the credential requires one.
The requests of an operation that the server is to refuse are the exception: they follow one another on one server and one copy while each is answered 400 or 422, since a server's start costs most of a request's time.
These are the requests that lack a required member or parameter, and the variants of a valid request that the server refused.
A valid request goes to that server last and must get the status that it got on a fresh one, so a refusal that stored something fails the test.

The test reports the operation and media pairs, the forms, the mutations of each kind, the restored servers, the requests and every fixture that nothing covers.
Each operation is sent as the first of its callers who gets a 2xx for its admitted request.
An operation whose valid requests get no 2xx fails and lists what each was answered, because its answers to the other requests then show nothing about their members.
The table `neverSucceeds` names the few operations that can get none, each with its reason, and a listed operation that gets one fails too.
Where one form gets a 2xx, a 403, 404 or 409 on another form may stand, and the log prints it.
A question-map tag needs the associated data that its producer captured, and an authenticated opening.

To capture the base, build the base with the same `testhooks` instrumentation and run the test with `-update -server-bin=<absolute path of the binary>`.
The test writes the mismatches that it observed to `TEST_UNDECLARED_OUTPUTS_DIR` alone.
Copy that output into `packages/envoy/internal/dispatch/app/testdata/required-members-mismatches.txt`, and never write it by hand.
A later change may remove rows and may not add them.
