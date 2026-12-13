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
// The Go broker's refusal-corpus test writes that file from the broker's library, so each row here
// is what the broker sends, and a sentence the broker sends that this client's patterns do not
// take fails here (#4140, B1).
const sent = { person: "ada@example.com", session: "ses_corpus" };

describe("the broker's refusals as it writes them", () => {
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
  // (`oauth/exchange.go`), whose token is minted whole with the scopes its person approved, and
  // its device login's (`machine.Service`, `api/edge.go`): where the broker serves no sign-in,
  // where it asks for a scope its person may not approve, where it names a device scope other
  // than one of machine or dispatch, and a machine login's detail that carries actions. A device
  // login's trade names no person, so no slot is held to one. A refusal the corpus drops fails
  // here, and each prints whole.
  // Identify the non-consentable scope refusal by its structured code, not its scope-list prose.
  test.each([
    "A Dispatch sign-in is minted whole with its approved scopes and cannot trade for 'read'.",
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

// The broker's refusals of a token that lists a closing or private project (`oauth/exchange.go`):
// only the project's own identities get one (`projectClosed`); the broker fenced the project's
// closing state after the answer the trade rests on was read (`projectFenced`); and Dispatch could
// not be asked the project's state, with no answer, or before the broker's first read of the
// project since it started (`stateUnread`). Each names a project key and nothing else, so each
// prints whole; a project slot holding anything but a key, a token among them, is withheld.
const closingRefusals = [
  [
    "invalid_target",
    "and only the project's own identities get a token that lists it: its daemon, the accounts of its private placement and, for its results alone, its results workflow.",
  ],
  [
    "invalid_target",
    "and only the project's own identities get a token that lists it from then on: trade again once Dispatch answers the project public.",
  ],
  [
    "temporarily_unavailable",
    "Dispatch could not be asked whether the project DSP is closing or private; try again.",
  ],
  [
    "temporarily_unavailable",
    "and this broker has read no answer of it since it started; try again.",
  ],
] as const;

describe("a closing or private project's refusals", () => {
  test.each(closingRefusals)(
    "the corpus holds a %s refusal ending %p, and it prints whole",
    (code, hint) => {
      const description = sentAs(hint);
      expect(isKnownBrokerRefusal(description, sent)).toBe(true);
      expect(new BrokerRefusedError(400, code, description, "probe", sent).said).toBe(description);
    }
  );

  const token = randomBytes(30).toString("base64url");
  test.each(
    closingRefusals.flatMap(([code, hint]) =>
      [
        ["a token", token],
        ["a lower-case key", "dsp"],
        ["a key past sixteen characters", "D".repeat(17)],
        ["a key and more words", `DSP, and ${token}`],
        ["no key", ""],
      ].map(([what, slot]) => [code, hint, what, slot] as const)
    )
  )("a %s refusal ending %p with %s in its project slot is withheld", (code, hint, _, slot) => {
    const description = sentAs(hint).replace("project DSP", `project ${slot}`);
    expect(isKnownBrokerRefusal(description, sent)).toBe(false);
    const refused = new BrokerRefusedError(400, code, description, "probe", sent);
    expect(refused.said).toBe("(its text is withheld)");
    expect(Bun.inspect(refused)).not.toContain(token);
  });
});

// Refusals that an older broker sends and no later broker does, so the corpus no longer holds
// them: they are written out as that broker sent them. The client keeps their patterns so that it
// still prints an older broker's reason, and a pattern dropped by mistake fails here.
describe("an older broker's refusals", () => {
  test.each([
    [
      "invalid_request",
      "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. The subject token was refused: exchange: a restricted member's Dispatch sign-in is given no token: ada@example.com is a restricted member, whose machine's token is held to one project, and a Dispatch sign-in acts in every project its person may reach; sign in to Dispatch in a browser instead.",
    ],
    [
      "temporarily_unavailable",
      "The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server. Dispatch could not be asked what kind of member the machine login's approver is, so this broker cannot tell whether the token is held to one project; try again.",
    ],
    [
      "invalid_request",
      "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. The subject token was refused: exchange: a restricted member's machine login names exactly one project: ada@example.com is a restricted member, who sees only the projects that name them, and the trade asked for 2; set AGENT_SECRETS_PROJECTS to the one project this session works on.",
    ],
    // A broker before the release where only a closing or private project's own identities get a
    // token that lists it refused a developer box's trade of such a project in these words.
    [
      "invalid_target",
      "The requested resource is invalid, missing, unknown, or malformed. The token names the project DSP, which is private or turning private, and a developer box gets no token of such a project: work on it in a session of the project's own namespace.",
    ],
  ] as const)("a %s refusal of an older broker prints whole", (code, description) => {
    expect(corpus).not.toContain(description);
    expect(isKnownBrokerRefusal(description)).toBe(true);
    expect(new BrokerRefusedError(400, code, description, "probe", sent).said).toBe(description);
  });
});
