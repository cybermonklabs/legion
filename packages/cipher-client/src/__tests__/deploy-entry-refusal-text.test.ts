import { expect, test } from "bun:test";
import { isKnownBrokerRefusal } from "../refusal-text";
import { BrokerRefusedError } from "../token-errors";

// A job that records deploys prints the refusal from the broker's token endpoint.
const INVALID_REQUEST =
  "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed.";
const sent = { session: "example-deploys" };

const caller = "example-org/example-repo/.github/workflows/deploy.yaml@refs/heads/main";
const recorder = "example-org/example-repo/.github/workflows/dispatch-record.yaml@refs/heads/main";
const refusal = `${INVALID_REQUEST} The subject token was refused: exchange:`;

test("the deploy identity refusals print whole", () => {
  for (const description of [
    `${refusal} no entry lists this identity: the deploy entry of ${caller} requires job_workflow_ref ${recorder}.`,
    `${refusal} no entry lists this identity: the subject token's repository_id does not match the deploy entry.`,
    `${refusal} the subject token carries no such claim: the subject token's repository_id claim is not a canonical positive decimal string.`,
  ]) {
    expect(isKnownBrokerRefusal(description, sent)).toBe(true);
    expect(new BrokerRefusedError(400, "invalid_request", description, "probe", sent).said).toBe(
      description
    );
  }
});

test("control: the deploy recorder refusal cannot print arbitrary text", () => {
  const description = `${refusal} no entry lists this identity: the deploy entry of ${caller} requires job_workflow_ref ${recorder} token=secret.`;
  expect(isKnownBrokerRefusal(description, sent)).toBe(false);
});

test("the read refusal of a result entry's and a deploy entry's trade prints whole", () => {
  for (const hint of [
    "A result entry's run is granted the scope results alone, and its trade may not ask for the scope read.",
    "A deploy entry's run is granted the scope deploys alone, and its trade may not ask for the scope read.",
  ]) {
    expect(isKnownBrokerRefusal(hint, sent)).toBe(true);
  }
  expect(
    isKnownBrokerRefusal(
      "A deploy entry's run is granted the scope deploys alone, and its trade may ask for the scope read.",
      sent
    )
  ).toBe(false);
});
