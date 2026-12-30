# Dispatch's required-members test

`//packages/envoy/internal/dispatch/app:app_required_members_test` runs `TestTheServerEnforcesTheDocumentsRequiredMembers` against the Dispatch binary that is built with `testhooks`.
It reads the v2 document that this binary serves.
Each request runs in a fresh copy of one prepared database, with a fresh idempotency key, and with a proof where the credential requires one.
The requests of an operation that lack a required member or parameter are the exception: they follow one another on one server and one copy while each is refused, since a server's start costs most of a request's time.
A valid request goes to that server last and must get the status that it got on a fresh one, so a refusal that stored something fails the test.

The test reports the operation and media pairs, the forms, the mutations of each kind, the restored servers, the requests and every fixture that nothing covers.
Each operation is sent as the first of its callers whom its handler does not answer 403 or 404.
Where the handler denies every caller or a form's record, the denied form is judged only if the server refused another request of the operation for a member it lacks: only the handler reads a body, so that shows the gate let the caller through.
Otherwise the run fails, since nothing shows that the handler saw the request.
A question-map tag needs the associated data that its producer captured, and an authenticated opening.

To capture the base, build the base with the same `testhooks` instrumentation and run the test with `-update -server-bin=<absolute path of the binary>`.
The test writes the mismatches that it observed to `TEST_UNDECLARED_OUTPUTS_DIR` alone.
Copy that output into `packages/envoy/internal/dispatch/app/testdata/required-members-mismatches.txt`, and never write it by hand.
A later change may remove rows and may not add them.
