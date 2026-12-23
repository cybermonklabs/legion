import { describe, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { refusalCorpus as corpus, sentAs } from "../../test/refusal-corpus";
import {
  BROKER_OAUTH_ERROR_CODES,
  isKnownBrokerRefusal,
  KNOWN_OAUTH_ERROR_CODES,
  LIBRARY_OAUTH_ERROR_CODES,
} from "../refusal-text";
import { BrokerRefusedError } from "../token-errors";

const sent = { person: "ada@example.com", session: "ses_corpus" };

describe("the broker's refusals as it writes them", () => {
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
});
