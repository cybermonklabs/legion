import { expect, test } from "bun:test";
import { isKnownBrokerRefusal } from "../refusal-text";
import { BrokerRefusedError } from "../token-errors";

// The broker's refusals of a deploy entry's trade, as its token endpoint writes them on the wire:
// a job of the entry's workflow in a GitHub environment the entry does not list (the github
// provider's deployRun, behind "The subject token was refused: "), and the entry's trade that asks
// for the scope read (writeProjectScope's hint). A job that records deploys prints the refusal it
// reads, so a withheld one leaves the job's log saying only "(its text is withheld)".
const INVALID_REQUEST =
  "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed.";
const sent = { session: "example-deploys" };

/** The broker's refusal of a job in `environment` of an entry that lists `listed`. */
function unlisted(environment: string, listed: string[]): string {
  return `${INVALID_REQUEST} The subject token was refused: exchange: no entry lists this identity: a job of example-org/example-repo/.github/workflows/deploy.yaml@refs/heads/main in the GitHub environment ${environment} is none of its deploy entry's, which takes a job of the environments ${listed.join(", ")} alone.`;
}

test("a refusal naming an entry of any number of environments prints whole", () => {
  for (const count of [1, 32, 33, 100]) {
    const listed = Array.from({ length: count }, (_, i) => `environment-${i}`);
    const description = unlisted("unlisted-environment", listed);
    expect(isKnownBrokerRefusal(description, sent)).toBe(true);
    expect(new BrokerRefusedError(400, "invalid_request", description, "probe", sent).said).toBe(
      description
    );
  }
});

test("control: an environment list joined other than the broker joins it is withheld", () => {
  const description = unlisted("unlisted-environment", ["production", "staging"]).replace(
    "production, staging",
    "production; staging"
  );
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
