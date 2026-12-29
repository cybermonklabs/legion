# The census command's envelopes

Each `*.json` file is one line `envoy-infra census read` printed in `//packages/envoy/infra/census/integration:integration_test`, run against the broker's real hold route on PostgreSQL, under the hub rule `censusfixturetest.Fixture.Env` gives the command, with run id `9007199254740993`, attempt `2` and commit `aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa`.
The file is named after its row of that test.

The test pins the fixture's clock to one instant at its start, so every time the command reports derives from it.
Before it compares an envelope with its file, it decodes it with `census.DecodeEnvelope`, moves every RFC 3339 time in the reading and in a reason's message by the one offset from that instant to `2026-12-01T12:00:00Z`, sets `guardLookbackNanos`, the one value the command measures itself, to `2000000000`, and encodes it again with `census.EncodeEnvelope`; `-update` rewrites the files.
The gate in that test reads the command's original bytes.

`TestEachCLIEnvelopeVectorJudgesAsTheGateJudgedIt` gives each file to the gate's given-mode judgement with dropKinds `dispatch` and dropUsers `members`, and requires the verdict the gate gave the original output.
