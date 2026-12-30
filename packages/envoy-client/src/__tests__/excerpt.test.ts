import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { EXCERPT_SCAN_LIMIT, excerpt, SentTokens } from "../excerpt";

test("the token held now and the same token presented are one token to redact", () => {
  const live = fixtureSecret("live");
  const sent = new SentTokens();
  sent.note({ Authorization: `DPoP ${live}`, DPoP: "proof" });
  expect(sent.with(live)).toEqual([live]);
  expect(sent.with("")).toEqual([live]);
});

test("a client keeps every token it presented, newest first, each once", () => {
  const tokens = Array.from({ length: 6 }, (_, index) => fixtureSecret(`t${index}`));
  const sent = new SentTokens();
  for (const token of tokens) sent.note({ Authorization: `Bearer ${token}` });
  sent.note({ authorization: `Bearer ${tokens[4]}` });
  const current = fixtureSecret("current");
  expect(sent.with(current)).toEqual([
    current,
    tokens[4],
    tokens[5],
    tokens[3],
    tokens[2],
    tokens[1],
    tokens[0],
  ]);
});

test("an excerpt redacts every token a client presented and the one it holds now", () => {
  const old = fixtureSecret("old");
  const live = fixtureSecret("live");
  const sent = new SentTokens();
  sent.note({ Authorization: `DPoP ${old}` });
  const shown = excerpt(`echo ${old} and ${live}`, sent.with(live));
  expect(shown).toBe("echo [redacted] and [redacted]");
});

test.each([
  ["a header line", (proof: string) => `DPoP: ${proof}`, "DPoP: [redacted]"],
  ["a header line in lower case", (proof: string) => `dpop:${proof}`, "dpop:[redacted]"],
  ["a JSON member", (proof: string) => `{"Dpop":"${proof}"}`, '{"Dpop":"[redacted]"}'],
  [
    "a spaced JSON member",
    (proof: string) => `{ "DPOP" : "${proof}" }`,
    '{ "DPOP" : "[redacted]" }',
  ],
  ["a JSON member's list", (proof: string) => `{"Dpop":["${proof}"]}`, '{"Dpop":["[redacted]"]}'],
  [
    "a spaced JSON member's list",
    (proof: string) => `{ "Dpop" : [ "${proof}" ] }`,
    '{ "Dpop" : [ "[redacted]" ] }',
  ],
  [
    "an Authorization member's list",
    (proof: string) => `{"Authorization":["DPoP ${proof}"]}`,
    '{"Authorization":["DPoP [redacted]"]}',
  ],
  [
    "a JSON-escaped member's list",
    (proof: string) => `{\\"Dpop\\":[\\"${proof}\\"]}`,
    '{\\"Dpop\\":[\\"[redacted]\\"]}',
  ],
  [
    "an HTML-escaped member's list",
    (proof: string) => `&quot;Dpop&quot;:[&quot;${proof}&quot;]`,
    "&quot;Dpop&quot;:[&quot;[redacted]&quot;]",
  ],
  [
    "the second value of a list",
    (proof: string) => `{"Dpop":["${proof}","${proof}"]}`,
    '{"Dpop":["[redacted]","[redacted]"]}',
  ],
] as const)("an excerpt redacts an echoed DPoP proof as %s", (_as, echo, shown) => {
  const proof = `eyJ0eXAiOiJkcG9wK2p3dCJ9.${fixtureSecret("claims")}.${fixtureSecret("sig")}`;
  const quoted = excerpt(`echo ${echo(proof)} Authorization: DPoP ${fixtureSecret("token")}`, []);
  expect(quoted).toBe(`echo ${shown} Authorization: DPoP [redacted]`);
  expect(quoted).not.toContain(proof.slice(0, 12));
});

test.each([
  [
    "an absolute URL whose query value ends in punctuation",
    "https://login.example.invalid/welcome",
    ",;).",
  ],
  ["a document-relative path", "accounts/sign-in", ""],
  ["a dot-relative path", "../accounts/sign-in", ""],
  ["a root-relative path with legal punctuation", "/accounts;mode=member/team's/sign-in", ""],
] as const)("an excerpt hides the query value of %s and keeps the path", (_as, path, tail) => {
  const value = `${fixtureSecret("query")}${tail}`;
  const shown = excerpt(`Sign in at ${path}?code=${value} then contact support.`, []);
  expect(shown).toBe(`Sign in at ${path}?code=[redacted] then contact support.`);
});

test.each([
  ["a port", "https://sso.example.invalid:8443", "https://sso.example.invalid:8443", "."],
  ["a path", "https://docs.example.invalid/guide", "https://docs.example.invalid/guide", ")."],
  [
    "a path with user information",
    `https://user:${fixtureSecret("password")}@docs.example.invalid/guide`,
    "https://docs.example.invalid/guide",
    ").",
  ],
] as const)(
  "an excerpt keeps sentence punctuation after %s outside the address",
  (_as, address, shown, tail) => {
    expect(excerpt(`A redirect to ${address}${tail} The client did not follow it.`, [])).toBe(
      `A redirect to ${shown}${tail} The client did not follow it.`
    );
  }
);

// If this test fails because it is brittle, delete it.
test("the JWS pattern does bounded work on twenty pages that start a JWS at every fourth character", () => {
  for (let page = 0; page < 20; page += 1) {
    const hostile = `${page}${"eyJ-".repeat(EXCERPT_SCAN_LIMIT / 4)}`;
    expect(excerpt(hostile, [])).toStartWith(`${page}`);
  }
}, 5_000);

test("an echoed DPoP proof cut by the excerpt's scan bound leaves none of it behind", () => {
  const proof = fixtureSecret("proof");
  const cut = `<style>${"s".repeat(EXCERPT_SCAN_LIMIT - 40)}</style>DPoP: ${proof} after the limit`;
  expect(excerpt(cut, [])).toBe("DPoP: [redacted]");
});
