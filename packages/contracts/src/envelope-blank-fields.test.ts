import { expect, test } from "bun:test";
import vectors from "../fixtures/envelope-blank-fields.json";
import { EnvelopeSchema } from "./envelope";

// TestEnvelopeValidateTakesTheSharedBlankFieldVectors in packages/envoy/listenerwire reads the
// same cases with Go's Envelope.Validate, so a text field the two readers judge apart fails one of
// the two tests: a copy one of them refuses and the other takes reaches a host with no text.
test("EnvelopeSchema takes exactly the shared blank-field vectors Go's Envelope.Validate takes", () => {
  expect(vectors.cases.length).toBeGreaterThanOrEqual(18);
  const verdicts = vectors.cases.map((vector) => ({
    name: vector.name,
    valid: EnvelopeSchema.safeParse({ ...vectors.base, ...vector.set }).success,
  }));
  expect(verdicts).toEqual(vectors.cases.map(({ name, valid }) => ({ name, valid })));
});
