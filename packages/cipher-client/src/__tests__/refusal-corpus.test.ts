import { describe, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { refusalCorpus as corpus, sentAs } from "../../test/refusal-corpus";
import { isKnownBrokerRefusal } from "../refusal-text";
import { BrokerRefusedError } from "../token-errors";

const sent = { person: "ada@example.com", session: "ses_corpus" };

describe("the broker's refusals as it writes them", () => {
  test("the broker's library refusal codes are shown in the public error", () => {
    const codes: string[] = JSON.parse(
      readFileSync(
        join(import.meta.dir, "../../../envoy/internal/cipher/oauth/testdata/refusal-codes.json"),
        "utf8"
      )
    );
    expect(codes.length).toBeGreaterThan(0);
    for (const code of codes) {
      const refusal = new BrokerRefusedError(400, code, "", "probe");
      expect(refusal.code, code).toBe(code);
      expect(refusal.message, code).toContain(`HTTP 400 ${code}`);
    }
  });

  test.each(corpus)("%p prints whole", (description) => {
    expect(isKnownBrokerRefusal(description, sent)).toBe(true);
    expect(new BrokerRefusedError(400, "invalid_grant", description, "probe", sent).said).toBe(
      description
    );
  });

  const olderBroker: string[] = JSON.parse(
    readFileSync(
      join(import.meta.dir, "../../../envoy/internal/redact/testdata/older-broker-refusals.json"),
      "utf8"
    )
  );
  test("an older broker's refusals are read", () => {
    expect(olderBroker.length).toBeGreaterThan(0);
  });
  test.each(olderBroker)("%p, from an older broker, prints whole", (description) => {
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

  const googleTimes = corpus.filter((text) =>
    text.includes("The subject token was refused: the Google token")
  );
  test("the corpus holds refusals of a Google token's times", () => {
    expect(googleTimes.length).toBeGreaterThan(0);
  });
  test.each(googleTimes)("%p prints whole for an actor token too", (description) => {
    const actor = description.replace("The subject token", "The actor token");
    expect(isKnownBrokerRefusal(actor, sent)).toBe(true);
  });

  test("a token in place of a Google token's lifetime is withheld", () => {
    const lived = sentAs("from its issue, and Google issues tokens for 1h0m0s at most.");
    const token = randomBytes(20).toString("hex");
    for (const echoed of [lived.replace("1h35m0s", token), lived.replace("1h0m0s", token)]) {
      expect(echoed).toContain(token);
      expect(isKnownBrokerRefusal(echoed, sent)).toBe(false);
    }
  });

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

  describe("fixed-session refusal slots", () => {
    const before = (hint: string) => sentAs(hint).slice(0, -hint.length);
    const account = before(
      "system:serviceaccount:legion:worker's tokens name the session legion-broker."
    );
    const workflow = before(
      "the session ci-results:cybermonklabs/legion/.github/workflows/ci.yaml."
    );
    const several = before("the session example-probe or example-probe=sender,1.");
    const pods = before(
      "the session legion-broker, which every pod of it may use, so its pods are registered for no name."
    );
    const single = (fixed: string) => [
      `${account}box@fleet.iam.gserviceaccount.com's tokens name the session ${fixed}.`,
      `${workflow}the session ${fixed}.`,
    ];
    const listed = (fixed: string) => [
      `${account}system:serviceaccount:legion:worker's tokens name the session ${fixed}.`,
      `${several}the session ${fixed}.`,
      `${pods}the session ${fixed}, which every pod of it may use, so its pods are registered for no name.`,
    ];
    const rows: {
      name: string;
      session: string;
      suffix?: string;
      repeat?: number;
      list?: boolean;
      prints: boolean;
    }[] = JSON.parse(
      readFileSync(
        join(
          import.meta.dir,
          "../../../envoy/internal/redact/testdata/fixed-session-refusals.json"
        ),
        "utf8"
      )
    );
    expect(rows.length).toBeGreaterThan(0);
    for (const row of rows) {
      test(row.name, () => {
        const fixed = row.session.repeat(row.repeat ?? 1) + (row.suffix ?? "");
        const texts = row.list ? listed(fixed) : [...listed(fixed), ...single(fixed)];
        for (const text of texts) {
          expect(isKnownBrokerRefusal(text, sent)).toBe(row.prints);
          const refusal = new BrokerRefusedError(400, "invalid_request", text, "probe", sent);
          expect(refusal.said === text).toBe(row.prints);
        }
      });
    }
  });

  test("a private project's refusal with a token in its slot is withheld", () => {
    const refusal = sentAs("set AGENT_SECRETS_PROJECTS to a public project this session works on.");
    const token = `A${randomBytes(20).toString("hex").toUpperCase()}`;
    const echoed = refusal.replace("the private project DSP,", `the private project ${token},`);
    expect(echoed).not.toBe(refusal);
    expect(isKnownBrokerRefusal(echoed, sent)).toBe(false);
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
