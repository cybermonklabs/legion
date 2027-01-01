import { beforeAll, expect, test } from "bun:test";
import { referenceReading } from "@legion/contracts";

import { freshSeededDraft, replyPrefill, seededDraft } from "../conversation/composer-draft";

import { draftParties, partyMentionSpan } from "./draft-party-markdown";
import { loadedEngine, warmMarkdownRenderer } from "./markdown-engine";
import { draftReading, parsedLinkWords } from "./parsed-references";
import { partyMention, partyOfAddress } from "./party-mention";
import { inLinkWords, inlineLinks, isPartyRoute, linkOf } from "./party-references";
import { readTextReferences } from "./text-references";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const SESSION = "01a1058e-f14f-7684-87eb-3dc885955551";
const AGENT = `dispatch://agent/${SESSION}`;

test("a party written as a worded link's address is delivered to", () => {
  expect(draftParties(`Over to [Planner](${AGENT}) now.`)).toEqual({
    named: true,
    targets: [`session:${SESSION}`],
  });
});

test("quoted agent and role addresses remain references without becoming recipients", () => {
  const body = [
    `> [Earlier reader](${AGENT})`,
    "continued without a marker to dispatch://role/earlier",
    "",
    "- > Nested citation to dispatch://role/witness",
    "",
    "Please reply, [current reviewer](dispatch://role/reviewer).",
  ].join("\n");
  expect(draftParties(body)).toEqual({ named: true, targets: ["role:reviewer"] });
  expect(readTextReferences(body).references.flatMap((found) => found.reference ?? [])).toEqual([
    AGENT,
    "dispatch://role/earlier",
    "dispatch://role/witness",
    "dispatch://role/reviewer",
  ]);
  expect(draftParties(`> ${AGENT}`)).toEqual({ named: false, targets: [] });
});

test("an agent quoted in a delimited preamble remains a citation", () => {
  const body = `---\n> Earlier witness: ${AGENT}\n---\n\nPlease reply, dispatch://role/reviewer.`;
  expect(draftParties(body)).toEqual({ named: true, targets: ["role:reviewer"] });
  expect(readTextReferences(body).references.some((found) => found.reference === AGENT)).toBe(true);
});

test("recipient addresses must lie inside an authored Markdown block or table cell", () => {
  const body = [
    `> | Earlier reader |`,
    "> | --- |",
    `> | Witness | ${AGENT} |`,
    "",
    "| Current reader |",
    "| --- |",
    "| dispatch://role/reviewer | dispatch://role/discarded |",
    "",
    "- Also ask dispatch://role/owner",
  ].join("\n");
  expect(draftParties(body)).toEqual({ named: true, targets: ["role:reviewer", "role:owner"] });
  expect(readTextReferences(body).references.some((found) => found.reference === AGENT)).toBe(true);
});

test("a footnote definition does not nominate a recipient", () => {
  const body = "Please ask dispatch://role/reviewer.[^x]\n\n[^x]: dispatch://role/footnote";
  expect(draftParties(body)).toEqual({ named: true, targets: ["role:reviewer"] });
});

test("a party in a fenced code block is no target and names nobody", () => {
  expect(draftParties(`Run this:\n\n\`\`\`sh\ndispatch send ${AGENT}\n\`\`\`\n`)).toEqual({
    named: false,
    targets: [],
  });
});

test("a party in an indented code block is no target and names nobody", () => {
  expect(draftParties(`Pasted from the handbook:\n\n    ${AGENT}\n`)).toEqual({
    named: false,
    targets: [],
  });
});

test("a party in a code span is no target and names nobody", () => {
  expect(draftParties("Run `dispatch message --to dispatch://role/reviewer` first.")).toEqual({
    named: false,
    targets: [],
  });
});

test("a person in a code span leaves a draft naming nobody", () => {
  expect(draftParties("Mail `dispatch://person/alice@example.com` about it.")).toEqual({
    named: false,
    targets: [],
  });
});

test("a person named outside code names the draft without delivering to one", () => {
  expect(draftParties("Mail dispatch://person/alice@example.com about it.")).toEqual({
    named: true,
    targets: [],
  });
});

test("a party a draft also writes outside code is delivered to", () => {
  expect(
    draftParties("Run `dispatch://role/reviewer` and ask [the reviewer](dispatch://role/reviewer).")
  ).toEqual({ named: true, targets: ["role:reviewer"] });
});

test("a draft naming parties lists each once, in the order it names them", () => {
  expect(
    draftParties(`[Reviewer](dispatch://role/reviewer), [Planner](${AGENT}) and ${AGENT} again.`)
  ).toEqual({ named: true, targets: ["role:reviewer", `session:${SESSION}`] });
});

test("a party's mention is found with the words that name it", () => {
  const body = `Over to [Planner](${AGENT}) now.`;

  expect(partyMentionSpan(body, `session:${SESSION}`)).toEqual({
    end: body.indexOf(") now.") + 1,
    start: body.indexOf("[Planner]"),
  });
});

test("removing the current session's address leaves the same address in a quote intact", () => {
  const quoted = `> [Planner](${AGENT}) asked earlier.`;
  const body = `${quoted}\n\n[@Planner](${AGENT}) here is the answer.`;

  expect(
    seededDraft(
      [],
      body,
      { kind: "session", sessionId: SESSION },
      {
        draftParties,
        partyMentionSpan,
      }
    )
  ).toBe(`${quoted}\n\nhere is the answer.`);
});

test("adding a missing seed preserves a quote at the beginning of a draft", () => {
  const quoted = `> [Planner](${AGENT}) asked earlier.\n\nHere is the answer.`;
  const seeded = seededDraft(
    [{ target: "role:reviewer", title: "reviewer" }],
    quoted,
    { kind: "issue", issueKey: "CORE-1" },
    { draftParties, partyMentionSpan }
  );
  expect(seeded).toBe(`[@reviewer](dispatch://role/reviewer)\n\n${quoted}`);
  expect(draftParties(seeded ?? "").targets).toEqual(["role:reviewer"]);
});

test("a party written only in code is mentioned nowhere", () => {
  expect(partyMentionSpan(`Run \`dispatch send ${AGENT}\` first.`, `session:${SESSION}`)).toBe(
    undefined
  );
});

test("a non-routable agent reference names a party in the draft but gives no delivery target", () => {
  expect(draftParties("[x](dispatch://agent/a.b) please look.")).toEqual({
    named: true,
    targets: [],
  });
  expect(partyMentionSpan("[x](dispatch://agent/a.b) please look.", "session:a.b")).toBe(undefined);
});

test("a delivery address is read as a party only where a route is written that way", () => {
  expect(partyOfAddress(`session:${SESSION}`)).toEqual({ kind: "agent-session", session: SESSION });
  expect(partyOfAddress("role:reviewer")).toEqual({ kind: "role", role: "reviewer" });
  for (const target of [
    "session:a.b",
    "session:",
    "session:x) [y](https://evil.example",
    "role:Reviewer",
    "role:",
    "agent:s1",
    SESSION,
  ]) {
    expect(partyOfAddress(target)).toBe(undefined);
    expect(partyMention(target, "Planner")).toBe(undefined);
  }
});

test("a party's mention is written as the mention sign and its name", () => {
  expect(partyMention(`session:${SESSION}`, "Planner")).toBe(`[@Planner](${AGENT})`);
  expect(partyMention("role:reviewer", " reviewer ")).toBe("[@reviewer](dispatch://role/reviewer)");
  expect(partyMention(`session:${SESSION}`, "two\nlines")).toBe(`[@session:${SESSION}](${AGENT})`);
});

test("a seed and a reply's prefill end in one space, so a word typed at once names no other party", () => {
  const owner = { issueKey: "CORE-1", kind: "issue" } as const;
  const reviewer = { target: "role:reviewer", title: "reviewer" };
  const planner = { target: `session:${SESSION}`, title: "Planner" };
  const prefill = (mentions: readonly { target: string; title: string }[]) =>
    replyPrefill({
      actor: { id: "alice", kind: "user" },
      excerpt: "Can this ship?",
      id: "comment-1",
      mentions,
      parentKind: "comment",
    }).body;
  const both = `[@reviewer](dispatch://role/reviewer) [@Planner](${AGENT}) `;

  expect(prefill([planner])).toBe(`[@Planner](${AGENT}) `);
  expect(prefill([reviewer, planner])).toBe(both);
  expect(freshSeededDraft([reviewer, planner])).toBe(both);
  expect(prefill([])).toBe("");
  expect(freshSeededDraft([])).toBe("");
  expect(seededDraft([planner], "hello", owner, undefined)).toBe(`[@Planner](${AGENT}) hello`);
  for (const [seed, carried] of [
    [prefill([planner]), [planner]],
    [prefill([reviewer, planner]), [reviewer, planner]],
    [freshSeededDraft([reviewer, planner]), [reviewer, planner]],
  ] as const) {
    expect(draftParties(`${seed}hello`).targets).toEqual(carried.map((party) => party.target));
  }
});

test("a mention is a party's link whose words start with the mention sign", () => {
  const reads = (words: string, address: string) => {
    const route = readTextReferences(address).references[0]?.route;
    return referenceReading({
      address,
      party: route !== undefined && isPartyRoute(route),
      words,
    });
  };
  expect(reads("@Bob", AGENT)).toBe("mention");
  expect(reads("@reviewer", "dispatch://role/reviewer")).toBe("mention");
  expect(reads("@alice", "dispatch://person/alice@example.com")).toBe("mention");
  expect(reads("Bob", AGENT)).toBe("words");
  expect(reads(" @Bob", AGENT)).toBe("words");
  expect(reads("@the fix", "dispatch://CORE-1")).toBe("words");
  expect(reads("@Bob", "dispatch://agent/")).toBe("words");
});

function linkAt(body: string) {
  const [found] = readTextReferences(body).references;
  if (found === undefined) throw new Error(`${body} holds no reference`);
  return linkOf(body, found);
}

function mentionTaken(body: string): string | undefined {
  const span = partyMentionSpan(body, `session:${SESSION}`);
  return span === undefined ? undefined : body.slice(span.start, span.end);
}

function engine() {
  const loaded = loadedEngine();
  if (loaded === undefined) throw new Error("the Markdown engine did not load");
  return loaded;
}

function wordsAt(body: string) {
  const link = linkAt(body);
  return link === undefined ? undefined : parsedLinkWords(engine(), link.markdown);
}

function pill(body: string) {
  const [found] = readTextReferences(body).references;
  if (found?.route === undefined) throw new Error(`${body} holds no reference`);
  return draftReading(engine(), body, { ...found, route: found.route });
}

function pillReads(body: string): string {
  return pill(body).reads;
}

test("a link is read around its address, a picture is told apart, and a reference on its own has none", () => {
  expect(linkAt(`Ask [@Planner](${AGENT}) now.`)).toEqual({
    markdown: `[@Planner](${AGENT})`,
    picture: false,
  });
  expect(pill(`Ask [@Planner](${AGENT}) now.`)).toEqual({
    picture: false,
    reads: "mention",
    words: "@Planner",
  });
  expect(pill(`Ask [@Planner \\[2\\]](${AGENT}) now.`)).toEqual({
    picture: false,
    reads: "mention",
    words: "@Planner [2]",
  });
  expect(linkAt(`Ask ${AGENT} now.`)).toBe(undefined);
  expect(pill(`Ask ${AGENT} now.`)).toEqual({ picture: false, reads: "name", words: AGENT });
  expect(pill("![shot.png](dispatch://CORE-1/artifact/shot-png@v1)")).toEqual({
    picture: true,
    reads: "words",
    words: "shot.png",
  });
});

test("a link whose words hold brackets that balance is read whole", () => {
  const body = `Ask [@Alice [x]](${AGENT}) now.`;
  expect(pill(body).words).toBe("@Alice [x]");
  expect(mentionTaken(body)).toBe(`[@Alice [x]](${AGENT})`);
});

test("a link with a title after its address is read to its closing parenthesis", () => {
  const body = `Ask [@Alice](${AGENT} "the planner") now.`;
  expect(pill(body).words).toBe("@Alice");
  expect(mentionTaken(body)).toBe(`[@Alice](${AGENT} "the planner")`);
});

test("a link whose address ends in sentence punctuation is read around its address", () => {
  expect(linkAt("See [the plan](dispatch://CORE-1.) now.")).toEqual({
    markdown: "[the plan](dispatch://CORE-1.)",
    picture: false,
  });
  const body = `Ask [@Alice](${AGENT}.) now.`;
  expect(pill(body)).toEqual({ picture: false, reads: "mention", words: "@Alice" });
  expect(mentionTaken(body)).toBe(`[@Alice](${AGENT}.)`);
});

test("a link whose address stands in angle brackets is read whole", () => {
  const body = `Ask [@Alice](<${AGENT}>) now.`;
  expect(pill(body).words).toBe("@Alice");
  expect(mentionTaken(body)).toBe(`[@Alice](<${AGENT}>)`);
});

test("a link whose words open with an escaped mention sign reads as the mention it is drawn as", () => {
  const body = `Ask [\\@Alice \\(lead\\)](${AGENT}) now.`;
  expect(pill(body)).toEqual({ picture: false, reads: "mention", words: "@Alice (lead)" });
});

test("a draft's link words are the parser's, entities and delimiter runs alike", () => {
  expect(pill(`Ask [&#64;Alice](${AGENT}) now.`)).toEqual({
    picture: false,
    reads: "mention",
    words: "@Alice",
  });
  expect(wordsAt(`Ask [**@a*](${AGENT}) now.`)).toEqual({ formatting: "plain", words: "**@a*" });
  expect(pillReads(`Ask [**@a*](${AGENT}) now.`)).toBe("words");
  expect(wordsAt(`Ask [*@a**b*](${AGENT}) now.`)).toEqual({ formatting: "plain", words: "@a**b" });
  expect(pillReads(`Ask [*@a**b*](${AGENT}) now.`)).toBe("mention");
});

test("a draft's link with code anywhere in its words reads as its words", () => {
  expect(wordsAt(`Ask [\`@Alice\`](${AGENT}) now.`)).toEqual({
    formatting: "code",
    words: "@Alice",
  });
  expect(pillReads(`Ask [\`@Alice\`](${AGENT}) now.`)).toBe("words");
  expect(pillReads(`Ask [@Alice \`lead\`](${AGENT}) now.`)).toBe("words");
});

test("a draft's link whose words are all under one formatting reads as a mention", () => {
  expect(wordsAt(`Ask [**@Alice**](${AGENT}) now.`)).toEqual({
    formatting: "plain",
    words: "@Alice",
  });
  expect(pillReads(`Ask [**@Alice**](${AGENT}) now.`)).toBe("mention");
  expect(pillReads(`Ask *[@Alice](${AGENT})* now.`)).toBe("mention");
  expect(pillReads(`~~Ask [@Alice](${AGENT}) now.~~`)).toBe("mention");
});

test("a draft's link whose words are formatted in part reads as its words", () => {
  expect(wordsAt(`Ask [@Alice **lead**](${AGENT}) now.`)).toEqual({
    formatting: "mixed",
    words: "@Alice lead",
  });
  expect(pillReads(`Ask [@Alice **lead**](${AGENT}) now.`)).toBe("words");
  expect(pillReads(`Ask [*@Alice* lead](${AGENT}) now.`)).toBe("words");
  expect(pillReads(`Ask [@Alice ~~lead~~](${AGENT}) now.`)).toBe("words");
  expect(wordsAt(`Ask [@Alice\\\nlead](${AGENT}) now.`)).toEqual({
    formatting: "mixed",
    words: "@Alice lead",
  });
  expect(pillReads(`Ask [@Alice\\\nlead](${AGENT}) now.`)).toBe("words");
});

test("a reference in a link's words is told from the link's address", () => {
  const inWords = (body: string) =>
    readTextReferences(body).references.map((found) => [found.text, inLinkWords(body, found)]);
  expect(inWords("[see CORE-1 here](https://x)")).toEqual([["CORE-1", true]]);
  expect(inWords("[CORE-1](dispatch://CORE-2)")).toEqual([
    ["CORE-1", true],
    ["dispatch://CORE-2", false],
  ]);
  expect(inWords("CORE-1 and [the fix](dispatch://CORE-2)")).toEqual([
    ["CORE-1", false],
    ["dispatch://CORE-2", false],
  ]);
  expect(inWords("[CORE-1 `]` too](dispatch://CORE-2)")).toEqual([
    ["CORE-1", true],
    ["dispatch://CORE-2", false],
  ]);
  const longAddress = `https://grafana.example/d/x?${"var=1&".repeat(200)}`;
  expect(inWords(`[CORE-12 p99](${longAddress}) is slow`)).toEqual([["CORE-12", true]]);
  expect(inlineLinks(`[CORE-12 p99](${longAddress}) is slow`).map((link) => link.close)).toEqual([
    `[CORE-12 p99](${longAddress})`.length,
  ]);
});

test("a link holds no link, a picture's caption may, and one text is read for its links once", () => {
  const body = [
    `[a [b](${AGENT}) c](dispatch://CORE-2)`,
    "[ [d](dispatch://CORE-4) [e](dispatch://CORE-5) ](dispatch://CORE-6)",
    "![x [y](dispatch://CORE-3)](dispatch://CORE-1/artifact/p-png@v1)",
  ].join(" ");
  expect(
    inlineLinks(body).map((link) => [body.slice(link.addressStart, link.addressEnd), link.picture])
  ).toEqual([
    [AGENT, false],
    ["dispatch://CORE-4", false],
    ["dispatch://CORE-5", false],
    ["dispatch://CORE-3", false],
    ["dispatch://CORE-1/artifact/p-png@v1", true],
  ]);
  expect(inlineLinks(body)).toBe(inlineLinks(body));
});

test("a backslash escapes punctuation only, so a space or a line break after one still ends what it ends", () => {
  const addresses = (body: string) =>
    inlineLinks(body).map((link) => body.slice(link.addressStart, link.addressEnd));
  expect(addresses("[x](a\\ b)")).toEqual([]);
  expect(addresses("[x](<a\\\nb>)")).toEqual([]);
  expect(addresses("[x\\\n\ny](dispatch://CORE-1)")).toEqual([]);
  expect(addresses('[x](a "T\\\n\nU")')).toEqual([]);
  expect(addresses("[x\\ y](dispatch://CORE-1)")).toEqual(["dispatch://CORE-1"]);
  expect(addresses("[x\\]y](dispatch://CORE-1)")).toEqual(["dispatch://CORE-1"]);
  expect(addresses("[x](a\\(b)")).toEqual(["a\\(b"]);
  expect(addresses("[x](a\\b)")).toEqual(["a\\b"]);
  expect(inlineLinks("\\![x](a)").map((link) => link.picture)).toEqual([false]);
  expect(inlineLinks("\\\\![x](a)").map((link) => link.picture)).toEqual([true]);
});

test("a draft of thousands of `](` that open no link is read in linear time, and its real link still found", () => {
  const tail = ` [@Alice](${AGENT}) now.`;
  for (const body of [
    `${"[a](((".repeat(8000)}${tail}`,
    `${"[a](x (".repeat(8000)}${tail}`,
    `${"[a](x (".repeat(8000)})${" ".repeat(8000)}.${tail}`,
  ]) {
    const started = performance.now();
    const links = inlineLinks(body);
    expect(performance.now() - started).toBeLessThan(3000);
    expect(links.map((link) => body.slice(link.addressStart, link.addressEnd))).toEqual([AGENT]);
  }
  expect(inlineLinks(`[@Alice](\n\n${AGENT})`)).toEqual([]);
  expect(inlineLinks(`[@Alice](${AGENT} "the\n\nplanner")`)).toEqual([]);
  expect(inlineLinks(`[@Alice](\n${AGENT} "the\nplanner")`)).toHaveLength(1);
});
