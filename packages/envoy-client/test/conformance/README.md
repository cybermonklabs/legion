# The listener model against the real listener

`test/listener-model.ts` stands in for the Go listener in the tests of the Pi and Claude hosts.
These files play the same calls through both and compare every answer.

`packages/envoy/cmd/listener/testdata/model-conformance-calls.json` holds 240 sequences with 3,507 calls: follows, unfollows, role claims and reads of two sessions.
`calls-mixed.ts` (seed 1, 120 sequences) and `calls-roles.ts` (seed 7, 120 sequences) made them.

1. The real listener, from `packages/envoy`:
   `GOWORK=off go test -count=1 -v -tags testhooks -run '^TestReplayTheListenerModelsCalls$' ./cmd/listener > real.log`

2. The model, from `packages/envoy-client`:
   `bun test/conformance/play-model.ts ../envoy/cmd/listener/testdata/model-conformance-calls.json model.jsonl`

3. The comparison:
   `python3 -I test/conformance/compare.py real.log model.jsonl ../envoy/cmd/listener/testdata/model-conformance-calls.json`

The comparison ends with exit code 1 where an answer, its topic order or a row differs, and where a file holds no calls or the two hold a different number of them.

It passes over what the model leaves out on purpose:

- the warnings on a follow;

- a follow of another session's inbox, which the listener refuses and the model takes;

- the claim warning that the listener's known-session bucket is not open, which only the test's listener gives;

- the values of times, epochs, revision numbers and host names.

It does not cover sign-in tokens, calls that are held or cut off, or two calls at the same moment.
