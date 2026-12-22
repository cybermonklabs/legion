import { describe, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { refusalCorpus as corpus, sentAs, sentWithCode } from "../../test/refusal-corpus";
import {
  BROKER_OAUTH_ERROR_CODES,
  isKnownBrokerRefusal,
  KNOWN_OAUTH_ERROR_CODES,
  LIBRARY_OAUTH_ERROR_CODES,
} from "../refusal-text";
import { BrokerRefusedError } from "../token-errors";

// The broker's refusals as its own OAuth library writes them on the wire (`test/refusal-corpus`).
// The Go broker's refusal-corpus test writes that file from the broker's library and checks each
// hint stands in its source, so this list and the broker's sentences cannot drift apart unnoticed
// (#4140, B1).
const sent = { person: "ada@example.com", session: "ses_corpus" };

describe("the broker's refusals as it writes them", () => {
  test("the corpus is not empty", () => {
    expect(corpus.length).toBeGreaterThan(10);
  });

  // The library's codes shown are the library's own (the Go code corpus writes them from its
  // error values), and the broker's own codes are every other code the wire corpus answers a
  // trade with. Both expected sets come from the fixtures, so a code the export leaves out fails
  // here whichever set it belongs to.
  test("the codes the client shows are the codes the broker's library writes, and the broker's own", () => {
    const codes: string[] = JSON.parse(
      readFileSync(
        join(import.meta.dir, "../../../envoy/internal/cipher/oauth/testdata/refusal-codes.json"),
        "utf8"
      )
    );
    expect(codes.length).toBeGreaterThan(5);
    expect([...LIBRARY_OAUTH_ERROR_CODES].sort()).toEqual(codes);
    const wire: { exchanges: { answer: { body?: unknown } }[] } = JSON.parse(
      readFileSync(
        join(import.meta.dir, "../../../envoy/internal/cipherclient/testdata/wire.json"),
        "utf8"
      )
    );
    const answered = new Set<string>();
    for (const { answer } of wire.exchanges) {
      const error = (answer.body as { error?: unknown } | undefined)?.error;
      if (typeof error === "string") answered.add(error);
    }
    const brokerOwn = [...answered].filter((code) => !codes.includes(code)).sort();
    expect(brokerOwn.length).toBeGreaterThan(0);
    expect([...BROKER_OAUTH_ERROR_CODES].sort()).toEqual(brokerOwn);
    expect([...KNOWN_OAUTH_ERROR_CODES].sort()).toEqual([...codes, ...brokerOwn].sort());
  });

  test.each(corpus)("%p prints whole", (description) => {
    expect(isKnownBrokerRefusal(description, sent)).toBe(true);
    expect(new BrokerRefusedError(400, "invalid_grant", description, "probe", sent).said).toBe(
      description
    );
  });

  // A slot holds only what the trade sent: another person, another session, or a token in a slot
  // the trade did not fill is withheld.
  test.each(corpus.filter((text) => text.includes(sent.person) || text.includes(sent.session)))(
    "%p with a token in its slot is withheld",
    (description) => {
      const token = randomBytes(20).toString("hex");
      const echoed = description
        .replaceAll(sent.person, `${token}@example.com`)
        .replaceAll(sent.session, token);
      expect(isKnownBrokerRefusal(echoed, sent)).toBe(false);
      expect(
        Bun.inspect(new BrokerRefusedError(400, "invalid_grant", echoed, "probe", sent))
      ).not.toContain(token);
    }
  );

  // A broker of an earlier release words a held name in one sentence that names no holder, which
  // its corpus no longer holds. A client talking to such a broker while brokers roll forward still
  // prints it whole, and still withholds a token in its session slot.
  test("an earlier broker's held-name refusal prints whole", () => {
    const current = sentAs(
      "belongs to another identity: the one the broker's configuration fixes it for. Ask under a name of your own."
    );
    const earlier = current.replace(
      "the one the broker's configuration fixes it for.",
      "one the broker's configuration fixes it for, or one that has written under it within the last 90 days."
    );
    expect(earlier).not.toBe(current);
    expect(isKnownBrokerRefusal(earlier, sent)).toBe(true);
    expect(new BrokerRefusedError(400, "invalid_grant", earlier, "probe", sent).said).toBe(earlier);
    const token = randomBytes(20).toString("hex");
    expect(isKnownBrokerRefusal(earlier.replaceAll(sent.session, token), sent)).toBe(false);
  });

  // The policy's refusals are pinned to their own sentences (P-j): a refusal of another wording,
  // which could carry a token cut into pieces too short for the scrub, hex-encoded or reversed,
  // is withheld.
  const LIBRARY =
    "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed.";
  const token = randomBytes(30).toString("base64url");
  test.each([
    ["cut every 9 characters", token.match(/.{1,9}/g)?.join(".") ?? ""],
    ["hex", Buffer.from(token).toString("hex")],
    ["reversed", [...token].reverse().join("")],
  ])("a policy refusal of another wording, with the token %s, is withheld", (_, encoded) => {
    const description = `${LIBRARY} The subject token was refused: ${encoded}.`;
    expect(isKnownBrokerRefusal(description, sent)).toBe(false);
    expect(new BrokerRefusedError(400, "invalid_request", description, "probe", sent).said).toBe(
      "(its text is withheld)"
    );
  });

  // A Dispatch sign-in's refusals, each as the broker's corpus holds it: its read trade
  // (`oauth/exchange.go`), whose token is minted whole with the scopes its person approved, the
  // trade of a restricted member's sign-in, and its device login's (`machine.Service`,
  // `api/edge.go`): where the broker serves no sign-in, where it asks for a scope its person may
  // not approve, where it names a device scope other than one of machine or dispatch, and a
  // machine login's detail that carries actions. A device login's trade names no person, so no
  // slot is held to one. A refusal the corpus drops fails here, and each prints whole.
  // Identify the non-consentable scope refusal by its structured code, not its scope-list prose.
  test.each([
    "A Dispatch sign-in is minted whole with its approved scopes and cannot trade for 'read'.",
    "a Dispatch sign-in acts in every project its person may reach; sign in to Dispatch in a browser instead.",
    "DISPATCH_SIGNIN_OFF: this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off",
    "SCOPE_NOT_CONSENTABLE:",
    "ACTIONS_ON_MACHINE_LOGIN: a machine login's launcher_credential detail carries no actions member, not even an empty list",
    "SCOPE_INVALID: a device login names exactly one scope, machine or dispatch",
  ])("the corpus holds %p, and it prints whole", (hint) => {
    const description =
      hint === "SCOPE_NOT_CONSENTABLE:" ? sentWithCode("SCOPE_NOT_CONSENTABLE") : sentAs(hint);
    expect(isKnownBrokerRefusal(description)).toBe(true);
    expect(new BrokerRefusedError(400, "invalid_scope", description, "probe").said).toBe(
      description
    );
  });
});
