import { beforeAll, expect, test } from "bun:test";

import { loadedEngine, warmMarkdownRenderer } from "./markdown-engine";
import { draftReading, parsedLinkWords } from "./parsed-references";
import { partyLink, partyMention } from "./party-mention";
import {
  applyInsertion,
  insertionFor,
  insertionText,
  matchesPickerDoor,
  matchesQuery,
  type RefPickerRow,
  rankPickerRows,
  readTrigger,
} from "./ref-picker";
import { readTextReferences } from "./text-references";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function row(kind: RefPickerRow["kind"], label: string, reference: string): RefPickerRow {
  return { detail: "", id: `${kind}-${label}`, kind, label, reference };
}

const rows: RefPickerRow[] = [
  row("issue", "Fix the thing", "dispatch://CORE-1"),
  row("document", "goals.md", "dispatch://CORE/artifact/goals-md"),
  row("comment", "a remark", "dispatch://CORE-1/comment/c1"),
  row("component", "The relay", "dispatch://CORE/component/relay"),
  row("agent", "Planner", "dispatch://agent/planner-session"),
  row("role", "reviewer", "dispatch://role/reviewer"),
  row("person", "alice@example.com", "dispatch://person/alice@example.com"),
];

test("the issue and mention triggers exclude other kinds", () => {
  expect(
    rows.filter((item) => matchesPickerDoor(item.kind, "issues")).map((item) => item.kind)
  ).toEqual(["issue"]);
  expect(
    rows.filter((item) => matchesPickerDoor(item.kind, "parties")).map((item) => item.kind)
  ).toEqual(["agent", "role", "person"]);
});

test("a normalized exact name beats a prefix and a body match", () => {
  const document = row("document", "release-notes.md", "dispatch://CORE/artifact/release-notes");
  const component = row("component", "Release Notes", "dispatch://CORE/component/notes");
  const longer = row("document", "release-notes-archive.md", "dispatch://CORE/artifact/archive");
  const bodyHit = row("document", "week.md", "dispatch://CORE/artifact/week");
  expect(rankPickerRows([bodyHit, longer, document, component], "release_notes")).toEqual([
    document,
    component,
    longer,
    bodyHit,
  ]);
});

test("a trigger opens only at a word boundary", () => {
  const opens = { inAddress: false };
  expect(readTrigger("@")).toEqual({ ...opens, chars: "@", door: "parties", query: "", start: 0 });
  expect(readTrigger("see @pl")).toEqual({
    ...opens,
    chars: "@",
    door: "parties",
    query: "pl",
    start: 4,
  });
  expect(readTrigger("(#CO")).toEqual({
    ...opens,
    chars: "#",
    door: "issues",
    query: "CO",
    start: 1,
  });
  expect(readTrigger("a line\n#")).toEqual({
    ...opens,
    chars: "#",
    door: "issues",
    query: "",
    start: 7,
  });
  expect(readTrigger("see [[go")).toEqual({
    ...opens,
    chars: "[[",
    door: "all",
    query: "go",
    start: 4,
  });

  expect(readTrigger("alice@example.com")).toBeUndefined();
  expect(readTrigger("issue#5")).toBeUndefined();
  expect(readTrigger("note[[")).toBeUndefined();
});

test("a trigger whose door is shut opens nothing, and an earlier open door reads past it", () => {
  const notIssues = ["all", "parties"] as const;
  expect(readTrigger("#requirement", undefined, "markdown", notIssues)).toBeUndefined();
  expect(readTrigger("(#CO", undefined, "markdown", notIssues)).toBeUndefined();
  expect(readTrigger("#check see [[CO", undefined, "markdown", notIssues)).toEqual({
    chars: "[[",
    door: "all",
    inAddress: false,
    query: "CO",
    start: "#check see ".length,
  });
  expect(readTrigger("[[CO #pl", undefined, "markdown", notIssues)).toEqual({
    chars: "[[",
    door: "all",
    inAddress: false,
    query: "CO #pl",
    start: 0,
  });
  expect(readTrigger("ask @pl", undefined, "markdown", notIssues)?.door).toBe("parties");
  expect(readTrigger("[[CO #pl")?.door).toBe("issues");
});

test("a space immediately after a trigger leaves a heading a heading", () => {
  expect(readTrigger("# ")).toBeUndefined();
  expect(readTrigger("# Heading")).toBeUndefined();
  expect(readTrigger("# Heading with @pl")).toEqual({
    chars: "@",
    door: "parties",
    inAddress: false,
    query: "pl",
    start: 15,
  });
});

test("the trigger keeps spaces between words and stops at a new line", () => {
  expect(readTrigger("@release coordinator")?.query).toBe("release coordinator");
  expect(readTrigger("#ACME 83")?.query).toBe("ACME 83");
  expect(readTrigger("[[release notes ")?.query).toBe("release notes ");
  expect(readTrigger("[[release\nnotes")).toBeUndefined();
});

test("no trigger opens over a written link, though a mention's words start with one", () => {
  const mention = "[@Planner](dispatch://agent/planner-session)";
  expect(readTrigger("[@reviewer](dispatch://role/reviewer)")).toBeUndefined();
  expect(readTrigger(`see ${mention} and`)).toBeUndefined();
  expect(readTrigger(mention, "[@Plan".length)).toBeUndefined();
  expect(readTrigger(mention, "[@Planner".length)).toBeUndefined();
  expect(readTrigger(mention, "[@Planner](dispatch://agent/plan".length)).toBeUndefined();
  expect(readTrigger("[@A\\[b\\]](dispatch://agent/a)", "[@A\\[b".length)).toBeUndefined();
  expect(readTrigger("[@reviewer")).toEqual({
    chars: "@",
    door: "parties",
    inAddress: false,
    query: "reviewer",
    start: 1,
  });
  expect(readTrigger(`ask @pl then ${mention}`, "ask @pl".length)).toEqual({
    chars: "@",
    door: "parties",
    inAddress: false,
    query: "pl",
    start: 4,
  });
});

test("each door opens in a link's address on a trigger typed there, and says it stands there", () => {
  const start = "[the plan](".length;
  const opens = { inAddress: true, start };
  expect(readTrigger("[the plan](#pl")).toEqual({
    ...opens,
    chars: "#",
    door: "issues",
    query: "pl",
  });
  expect(readTrigger("[the plan](@")).toEqual({ ...opens, chars: "@", door: "parties", query: "" });
  expect(readTrigger("[the plan]([[go")).toEqual({
    ...opens,
    chars: "[[",
    door: "all",
    query: "go",
  });
  const closed = "[the plan](#plan)";
  const atEnd = readTrigger(closed, "[the plan](#plan".length);
  expect(atEnd).toEqual({ ...opens, chars: "#", door: "issues", query: "plan" });
  if (atEnd === undefined) throw new Error("the trigger reads nothing");
  expect(
    applyInsertion(
      closed,
      insertionFor(row("issue", "Fix", "dispatch://CORE-1"), atEnd, "[the plan](#plan".length)
    ).text
  ).toBe("[the plan](dispatch://CORE-1)");
});

test("no door opens in a link's address the caret has left, nor before the rest of one", () => {
  expect(readTrigger("[the plan](#plan)")).toBeUndefined();
  expect(readTrigger("see [the plan](#plan).")).toBeUndefined();
  expect(readTrigger("[the plan](@ana)")).toBeUndefined();
  expect(readTrigger("[the plan]([[goals)")).toBeUndefined();
  expect(readTrigger("[the plan](#plan)", "[the plan](#pl".length)).toBeUndefined();
  expect(readTrigger("[the plan](#plan", "[the plan](#pl".length)).toBeUndefined();
  expect(readTrigger("[the plan](#pl")).toEqual({
    chars: "#",
    door: "issues",
    inAddress: true,
    query: "pl",
    start: "[the plan](".length,
  });
  expect(readTrigger("[the plan](#plan) and #CO")).toEqual({
    chars: "#",
    door: "issues",
    inAddress: false,
    query: "CO",
    start: "[the plan](#plan) and ".length,
  });
});

test("the browser-side filter matches a row's words, its detail and its address", () => {
  const agent = {
    ...row("agent", "Planner", "dispatch://agent/planner-session"),
    detail: "/w/one",
  };
  expect(matchesQuery(agent, "")).toBe(true);
  expect(matchesQuery(agent, "plan")).toBe(true);
  expect(matchesQuery(agent, "/w/")).toBe(true);
  expect(matchesQuery(agent, "planner-session")).toBe(true);
  expect(matchesQuery(agent, "reviewer")).toBe(false);
});

test("a party pick inserts its mention and every other pick the bare address", () => {
  const prose = { inAddress: false };
  expect(insertionText(row("agent", "Planner", "dispatch://agent/planner-session"), prose)).toBe(
    "[@Planner](dispatch://agent/planner-session)"
  );
  expect(insertionText(row("role", "reviewer", "dispatch://role/reviewer"), prose)).toBe(
    "[@reviewer](dispatch://role/reviewer)"
  );
  expect(
    insertionText(row("person", "alice@example.com", "dispatch://person/alice@example.com"), prose)
  ).toBe("[@alice@example.com](dispatch://person/alice@example.com)");
  expect(insertionText(row("agent", "Planner [2]", "dispatch://agent/two"), prose)).toBe(
    "[@Planner \\[2\\]](dispatch://agent/two)"
  );

  expect(insertionText(row("issue", "Fix the thing", "dispatch://CORE-1"), prose)).toBe(
    "dispatch://CORE-1"
  );
  expect(
    insertionText(row("component", "The relay", "dispatch://CORE/component/relay"), prose)
  ).toBe("dispatch://CORE/component/relay");
  expect(
    insertionText(row("document-block", "First words", "dispatch://CORE-1/spec#b-one"), prose)
  ).toBe("dispatch://CORE-1/spec#b-one");
});

function engine() {
  const loaded = loadedEngine();
  if (loaded === undefined) throw new Error("the Markdown engine did not load");
  return loaded;
}

function chip(body: string) {
  const [found] = readTextReferences(body).references;
  if (found?.route === undefined) throw new Error(`${body} holds no reference`);
  return draftReading(engine(), body, { ...found, route: found.route });
}

test("a party's name holding Markdown's markup is written as literal words, which read as a mention", () => {
  const agent = "dispatch://agent/planner-session";
  const picked = row("agent", "fix *the* cache", agent);
  const written = `[@fix \\*the\\* cache](${agent})`;
  expect(insertionText(picked, { inAddress: false })).toBe(written);
  expect(partyMention("session:planner-session", "fix *the* cache")).toBe(written);
  expect(chip(`Ask ${written} now.`)).toEqual({
    picture: false,
    reads: "mention",
    words: "@fix *the* cache",
  });

  const odd = "a_b `c` ~~d~~ \\e [f]";
  const oddWritten = partyLink(odd, agent);
  expect(oddWritten).toBe(`[@a\\_b \\\`c\\\` \\~\\~d\\~\\~ \\\\e \\[f\\]](${agent})`);
  expect(chip(`Ask ${oddWritten} now.`)).toEqual({
    picture: false,
    reads: "mention",
    words: `@${odd}`,
  });

  const trigger = readTrigger("ask @fi");
  if (trigger === undefined) throw new Error("the trigger reads nothing");
  expect(insertionFor(picked, trigger, "ask @fi".length).link).toEqual({
    href: agent,
    words: "@fix *the* cache",
  });
});

test("a party's name holding an angle bracket or an ampersand reads back as written", () => {
  const agent = "dispatch://agent/s1";
  expect(
    ["Fix <Suspense> fallback", "Tom &amp; Jerry"].map(
      (name) => parsedLinkWords(engine(), partyLink(name, agent))?.words
    )
  ).toEqual(["@Fix <Suspense> fallback", "@Tom &amp; Jerry"]);
  expect(partyLink("Fix <Suspense> fallback", agent)).toBe(
    `[@Fix \\<Suspense> fallback](${agent})`
  );
  expect(partyLink("Tom &amp; Jerry", agent)).toBe(`[@Tom \\&amp; Jerry](${agent})`);
  expect(partyMention("session:s1", "Fix <Suspense> fallback")).toBe(
    partyLink("Fix <Suspense> fallback", agent)
  );
});

test("a pick in a link's address inserts the bare address, a party's too, and no link", () => {
  const text = "[the plan](@";
  const trigger = readTrigger(text);
  if (trigger === undefined) throw new Error("the trigger reads nothing");
  for (const party of [
    row("agent", "Planner", "dispatch://agent/planner-session"),
    row("role", "reviewer", "dispatch://role/reviewer"),
    row("person", "alice@example.com", "dispatch://person/alice@example.com"),
  ]) {
    expect(insertionText(party, trigger)).toBe(party.reference);
    expect(insertionFor(party, trigger, text.length)).toEqual({
      end: text.length,
      start: "[the plan](".length,
      text: party.reference,
      trigger: "@",
    });
  }
  expect(
    applyInsertion(
      text,
      insertionFor(
        row("agent", "Planner", "dispatch://agent/planner-session"),
        trigger,
        text.length
      )
    )
  ).toEqual({
    caret: "[the plan](dispatch://agent/planner-session".length,
    text: "[the plan](dispatch://agent/planner-session",
  });
});

test("an issue picked in a link's address completes the link", () => {
  const text = "[the plan](#CO";
  const trigger = readTrigger(text);
  if (trigger === undefined) throw new Error("the trigger reads nothing");
  const insertion = insertionFor(row("issue", "Fix", "dispatch://CORE-1"), trigger, text.length);
  expect(insertion).toEqual({
    end: text.length,
    start: "[the plan](".length,
    text: "dispatch://CORE-1",
    trigger: "#",
  });
  expect(applyInsertion(`${text}) first`, insertion)).toEqual({
    caret: "[the plan](dispatch://CORE-1".length,
    text: "[the plan](dispatch://CORE-1) first",
  });
});

test("an insertion replaces the trigger through the caret and keeps the text after it", () => {
  const text = "see #CO and the rest";
  const caret = "see #CO".length;
  const trigger = readTrigger(text.slice(0, caret));
  if (trigger === undefined) throw new Error("the trigger reads nothing");
  const insertion = insertionFor(row("issue", "Fix", "dispatch://CORE-1"), trigger, caret);

  expect(insertion).toEqual({
    end: 7,
    start: 4,
    text: "dispatch://CORE-1",
    trigger: "#",
  });
  expect(applyInsertion(text, insertion)).toEqual({
    caret: "see dispatch://CORE-1".length,
    text: "see dispatch://CORE-1 and the rest",
  });
});

test("a party's insertion carries its words and its address, and no other pick does", () => {
  const text = "ask @pl";
  const trigger = readTrigger(text);
  if (trigger === undefined) throw new Error("the trigger reads nothing");

  const party = insertionFor(
    row("agent", "Planner", "dispatch://agent/planner-session"),
    trigger,
    text.length
  );
  expect(party).toEqual({
    end: 7,
    link: { href: "dispatch://agent/planner-session", words: "@Planner" },
    start: 4,
    text: "[@Planner](dispatch://agent/planner-session)",
    trigger: "@",
  });

  const issue = insertionFor(row("issue", "Fix", "dispatch://CORE-1"), trigger, text.length);
  expect(issue.link).toBeUndefined();
});
