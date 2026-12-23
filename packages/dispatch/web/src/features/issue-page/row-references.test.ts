import { expect, spyOn, test } from "bun:test";

import type { Actor } from "../../api/types";
import * as textReferences from "../refs/text-references";
import { chipWords } from "./node-row-chip";
import { NODE_TYPE_NAMES } from "./page-words";
import {
  citedReferences,
  knownIssueKeys,
  linkRowReferences,
  rowReferenceNames,
  rowReferences,
  rowReferenceWords,
} from "./row-references";

const NAMES = new Map([
  ["dispatch://CORE-7", "The header draws the approval of each step"],
  ["dispatch://CORE-1/ask/ask-1", "CORE-1 · question by release-planner@example.test"],
]);

const ISSUE = "CORE-1";

const STATUSES = new Map([["dispatch://CORE-7", "in_progress"]]);

const CORE_7_NAME = "CORE-7, In progress, The header draws the approval of each step";

const NO_STATUSES: ReadonlyMap<string, string> = new Map();

test("what a text cites is every whole address and every bare key, each once", () => {
  expect(
    citedReferences(
      "From: dispatch://CORE-7, and dispatch://CORE-9 R28. See CORE-7 and UTF-16, and CORE-12."
    )
  ).toEqual(["dispatch://CORE-7", "dispatch://CORE-9", "dispatch://UTF-16", "dispatch://CORE-12"]);
  expect(citedReferences("Nothing is cited here.")).toEqual([]);
  expect(citedReferences("")).toEqual([]);
});

test("an address that writes its id short is asked for as written, and named from its answer", () => {
  const short = "dispatch://CORE-1/comment/c0b271c7";
  const shortBlock = "dispatch://CORE-1/spec#b-abcd1234";
  expect(
    citedReferences(
      `see ${short} and dispatch://CORE-1/comment/c0b271c7-1111-4222-8333-444455556666 and ${shortBlock} and dispatch://CORE-1/spec#b-r1`
    )
  ).toEqual([
    short,
    "dispatch://CORE-1/comment/c0b271c7-1111-4222-8333-444455556666",
    shortBlock,
    "dispatch://CORE-1/spec#b-r1",
  ]);
  const [link] = rowReferences(`see ${short}`, []);
  if (link === undefined) throw new Error("the text holds one reference");
  expect(link.reference).toBe(short);
  expect(
    rowReferenceWords(
      link,
      { names: new Map([[short, "The comment its short id names"]]), statuses: NO_STATUSES },
      ISSUE
    )
  ).toEqual({
    key: undefined,
    words: "The comment its short id names",
  });
});

test("a bare key links only where the batched read answered that its issue exists", () => {
  const issues = knownIssueKeys(NAMES);
  expect(issues).toEqual(["CORE-7"]);
  const text = "CORE-7 is encoded as UTF-16, as dispatch://CORE-9 says.";
  expect(
    rowReferences(text, issues).map((one) => [text.slice(one.start, one.end), one.reference])
  ).toEqual([
    ["CORE-7", "dispatch://CORE-7"],
    ["dispatch://CORE-9", "dispatch://CORE-9"],
  ]);
});

test("a party is never asked for", () => {
  const parties =
    "Ask dispatch://role/reviewer, dispatch://person/alice@example.com and " +
    "dispatch://agent/01a1bb84-93b2-74d6-9d65-fb75e08653ce about dispatch://CORE-7.";
  expect(citedReferences(parties)).toEqual(["dispatch://CORE-7"]);
});

function partyLinks(text: string, names: ReadonlyMap<string, string> = NAMES): (string | null)[][] {
  const root = document.createElement("div");
  root.innerHTML = `<p>${text}</p>`;
  linkRowReferences(root, { issues: knownIssueKeys(names), names, statuses: STATUSES }, ISSUE);
  linkRowReferences(root, { issues: knownIssueKeys(names), names, statuses: STATUSES }, ISSUE);
  return [...root.querySelectorAll("a")].map((link) => [
    link.getAttribute("href"),
    link.getAttribute("aria-label") ?? link.textContent,
  ]);
}

test("an agent's session links to its live view, in the words its writer wrote", () => {
  const agent = "dispatch://agent/01a1bb84-93b2-74d6-9d65-fb75e08653ce";
  expect(partyLinks(`Ask ${agent}.`)).toEqual([
    ["/agents/01a1bb84-93b2-74d6-9d65-fb75e08653ce/live", agent],
  ]);
});

test("a role links to the agents list that role filters, and reads as its token once named", () => {
  const role = "dispatch://role/reviewer";
  expect(partyLinks(`Ask ${role}.`)).toEqual([["/agents?role=reviewer", role]]);
  expect(partyLinks(`Ask ${role}.`, new Map([[role, "reviewer"]]))).toEqual([
    ["/agents?role=reviewer", "reviewer"],
  ]);
});

test("a person links to nothing, and reads as their login once named", () => {
  const person = "dispatch://person/alice@example.com";
  const text = `Ask ${person} about dispatch://CORE-7.`;
  expect(partyLinks(text)).toEqual([["/issues/CORE-7", CORE_7_NAME]]);
  expect(rowReferences(text, []).map((one) => [one.reference, one.path])).toEqual([
    [person, undefined],
    ["dispatch://CORE-7", "/issues/CORE-7"],
  ]);
  const root = document.createElement("div");
  root.innerHTML = `<p>${text}</p>`;
  linkRowReferences(
    root,
    { issues: [], names: new Map([[person, "alice@example.com"]]), statuses: NO_STATUSES },
    ISSUE
  );
  expect(root.textContent).toBe("Ask alice@example.com about dispatch://CORE-7.");
  expect(root.querySelector(`[data-row-reference="${person}"]`)?.localName).toBe("span");
});

test("an issue reads as its status mark and key, its title in its name, and a post as its citation, whole", () => {
  const [issue, unnamed, ask, tab] = rowReferences(
    "dispatch://CORE-7 dispatch://CORE-9 dispatch://CORE-1/ask/ask-1 dispatch://CORE-7/plan",
    []
  );
  if (issue === undefined || unnamed === undefined || ask === undefined || tab === undefined) {
    throw new Error("the text holds four references");
  }
  expect(rowReferenceWords(issue, { names: NAMES, statuses: STATUSES }, ISSUE)).toEqual({
    key: "CORE-7",
    status: "in_progress",
    title: "The header draws the approval of each step",
  });
  expect(tab.reference).toBe("dispatch://CORE-7");
  expect(
    rowReferenceWords(
      tab,
      { names: NAMES, statuses: new Map([["dispatch://CORE-7", "done"]]) },
      ISSUE
    )
  ).toEqual({
    key: "CORE-7",
    status: "done",
    title: "The header draws the approval of each step",
  });
  expect(rowReferenceWords(issue, { names: NAMES, statuses: NO_STATUSES }, ISSUE)).toEqual({
    key: undefined,
    words: "dispatch://CORE-7",
  });
  expect(rowReferenceWords(unnamed, { names: NAMES, statuses: STATUSES }, ISSUE)).toEqual({
    key: undefined,
    words: "dispatch://CORE-9",
  });
  expect(rowReferenceWords(ask, { names: NAMES, statuses: STATUSES }, ISSUE)).toEqual({
    key: undefined,
    words: "CORE-1 · question by release-planner@example.test",
  });
  expect(rowReferenceWords(ask, { names: new Map(), statuses: STATUSES }, ISSUE)).toEqual({
    key: undefined,
    words: "dispatch://CORE-1/ask/ask-1",
  });
});

test("a reference is named by its citation, else its chip's line, else its published name", () => {
  const deleted = "dispatch://CORE-1/comment/c-deleted";
  const block = "dispatch://CORE-1/spec#b-r1";
  const notes = "dispatch://CORE-1/artifact/notes";
  const issue = "dispatch://CORE-7";
  const unnamed = "dispatch://CORE-9";
  const found = rowReferences(`${deleted} ${block} ${notes} ${issue} ${unnamed}`, []);
  const published = new Map([
    [deleted, "CORE-1 · comment by session-2 · Deleted by session-1"],
    [block, "R1. Every node is whole, and so is every row of it"],
    [notes, "notes.md"],
    [issue, "The header draws the approval of each step"],
  ]);
  const by: Actor = { id: "alice", kind: "user" };
  const names = rowReferenceNames(
    found,
    {
      cited: new Map([[deleted, { author: { id: "bob", kind: "user" } }]]),
      deleted: new Map([[deleted, { at: "2026-11-05T10:00:00Z", by }]]),
      lines: new Map([[block, "R1. Every node is whole"]]),
    },
    (reference) => published.get(reference),
    ISSUE,
    (actor) => (actor === undefined ? "nobody" : `the author ${actor.id}`)
  );
  expect([...names]).toEqual([
    [deleted, "CORE-1 · comment by the author bob · Deleted by the author alice"],
    [block, "R1. Every node is whole"],
    [issue, "The header draws the approval of each step"],
  ]);
  const [, , ofNotes, , ofUnnamed] = found;
  if (ofNotes === undefined || ofUnnamed === undefined) {
    throw new Error("the text holds five references");
  }
  expect(rowReferenceWords(ofNotes, { names, statuses: NO_STATUSES }, ISSUE)).toEqual({
    key: undefined,
    words: NODE_TYPE_NAMES.document,
  });
  expect(rowReferenceWords(ofUnnamed, { names, statuses: NO_STATUSES }, ISSUE)).toEqual({
    key: undefined,
    words: unnamed,
  });
});

test("the pass links what painted words cite, and names it again when the names arrive", () => {
  const root = document.createElement("div");
  root.innerHTML =
    "<p>From: dispatch://CORE-7, and <code>dispatch://CORE-7</code> in UTF-16.</p>" +
    '<p><a href="https://example.com">dispatch://CORE-7</a></p>';
  linkRowReferences(root, { issues: [], names: new Map(), statuses: NO_STATUSES }, ISSUE);
  const links = () => [...root.querySelectorAll<HTMLAnchorElement>("a[data-row-reference]")];
  expect(
    links().map((link) => [link.getAttribute("href"), link.textContent, link.tabIndex])
  ).toEqual([["/issues/CORE-7", "dispatch://CORE-7", -1]]);
  expect(root.firstElementChild?.textContent).toBe(
    "From: dispatch://CORE-7, and dispatch://CORE-7 in UTF-16."
  );
  expect(root.querySelector("code")?.textContent).toBe("dispatch://CORE-7");
  expect(root.querySelector('a[href="https://example.com"]')?.textContent).toBe(
    "dispatch://CORE-7"
  );
  linkRowReferences(
    root,
    { issues: knownIssueKeys(NAMES), names: NAMES, statuses: STATUSES },
    ISSUE
  );
  expect(
    links().map((link) => [
      link.getAttribute("aria-label"),
      link.querySelector("span.whitespace-nowrap > svg[role='img']")?.getAttribute("aria-label"),
      link.querySelector("svg")?.getAttribute("data-status-glyph"),
      link.textContent,
    ])
  ).toEqual([[CORE_7_NAME, "In progress", "◐", " CORE-7"]]);
  linkRowReferences(
    root,
    { issues: knownIssueKeys(NAMES), names: NAMES, statuses: STATUSES },
    ISSUE
  );
  expect(links()).toHaveLength(1);
});

test("a status change redraws a row's mark and name, and an issue with no status reads as written", () => {
  const root = document.createElement("div");
  root.innerHTML = "<p>See dispatch://CORE-7 today</p>";
  const link = () => {
    const found = root.querySelector<HTMLAnchorElement>("a[data-row-reference]");
    if (found === null) throw new Error("the pass linked no reference");
    return found;
  };
  const drawn = () => [
    link().getAttribute("aria-label"),
    link().querySelector("svg")?.getAttribute("data-status-glyph"),
    link().querySelectorAll("svg").length,
    link().textContent,
  ];
  linkRowReferences(
    root,
    { issues: knownIssueKeys(NAMES), names: NAMES, statuses: NO_STATUSES },
    ISSUE
  );
  expect(drawn()).toEqual([null, undefined, 0, "dispatch://CORE-7"]);

  linkRowReferences(
    root,
    { issues: knownIssueKeys(NAMES), names: NAMES, statuses: STATUSES },
    ISSUE
  );
  expect(drawn()).toEqual([CORE_7_NAME, "◐", 1, " CORE-7"]);
  const mark = link().querySelector("svg");
  linkRowReferences(
    root,
    { issues: knownIssueKeys(NAMES), names: NAMES, statuses: STATUSES },
    ISSUE
  );
  expect(link().querySelector("svg")).toBe(mark);

  const done = new Map([["dispatch://CORE-7", "done"]]);
  linkRowReferences(root, { issues: knownIssueKeys(NAMES), names: NAMES, statuses: done }, ISSUE);
  expect(drawn()).toEqual([
    "CORE-7, Done, The header draws the approval of each step",
    "✓",
    1,
    " CORE-7",
  ]);
  expect(link().querySelector("svg")?.getAttribute("aria-label")).toBe("Done");

  linkRowReferences(
    root,
    { issues: knownIssueKeys(NAMES), names: NAMES, statuses: NO_STATUSES },
    ISSUE
  );
  expect(drawn()).toEqual([null, undefined, 0, "dispatch://CORE-7"]);
  expect(root.textContent).toBe("See dispatch://CORE-7 today");
});

const AMBIGUOUS = "dispatch://CORE-1/comment/c0b271c7";

test("a reference the read answered ambiguous is no reference a row links", () => {
  const text = `see ${AMBIGUOUS} and dispatch://CORE-7`;
  expect(rowReferences(text, []).map((one) => one.reference)).toEqual([
    AMBIGUOUS,
    "dispatch://CORE-7",
  ]);
  expect(rowReferences(text, [], new Set([AMBIGUOUS])).map((one) => one.reference)).toEqual([
    "dispatch://CORE-7",
  ]);
});

test("the pass draws an ambiguous reference as written, and a link it made for one as written", () => {
  const painted = `<p>See ${AMBIGUOUS} and dispatch://CORE-7 today</p>`;
  const drawn = `See ${AMBIGUOUS} and  CORE-7 today`;
  const linked = (root: HTMLElement) =>
    [...root.querySelectorAll("a[data-row-reference]")].map((link) =>
      link.getAttribute("data-row-reference")
    );
  const root = document.createElement("div");
  root.innerHTML = painted;
  linkRowReferences(
    root,
    {
      ambiguous: new Set([AMBIGUOUS]),
      issues: knownIssueKeys(NAMES),
      names: NAMES,
      statuses: STATUSES,
    },
    ISSUE
  );
  expect(linked(root)).toEqual(["dispatch://CORE-7"]);
  expect(root.textContent).toBe(drawn);

  const earlier = document.createElement("div");
  earlier.innerHTML = painted;
  linkRowReferences(
    earlier,
    { issues: knownIssueKeys(NAMES), names: NAMES, statuses: STATUSES },
    ISSUE
  );
  expect(linked(earlier)).toEqual([AMBIGUOUS, "dispatch://CORE-7"]);
  linkRowReferences(
    earlier,
    {
      ambiguous: new Set([AMBIGUOUS]),
      issues: knownIssueKeys(NAMES),
      names: NAMES,
      statuses: STATUSES,
    },
    ISSUE
  );
  expect(linked(earlier)).toEqual(["dispatch://CORE-7"]);
  expect(earlier.textContent).toBe(drawn);
  linkRowReferences(
    earlier,
    {
      ambiguous: new Set([AMBIGUOUS]),
      issues: knownIssueKeys(NAMES),
      names: NAMES,
      statuses: STATUSES,
    },
    ISSUE
  );
  expect(linked(earlier)).toEqual(["dispatch://CORE-7"]);
  expect(earlier.textContent).toBe(drawn);
});

const EDITED = "dispatch://CORE-1/comment/comment-9";
const LONG_CITATION = "CORE-1 · comment by release-planner@example.test";

test("an edited post's citation longer than a chip's room keeps its author and ` · edited` after it", () => {
  expect(chipWords(LONG_CITATION).length).toBeLessThan(LONG_CITATION.length);
  const [link] = rowReferences(`see ${EDITED}`, []);
  if (link === undefined) throw new Error("the text holds one reference");
  const names = new Map([[EDITED, LONG_CITATION]]);
  expect(
    rowReferenceWords(link, { edited: new Set([EDITED]), names, statuses: NO_STATUSES }, undefined)
  ).toEqual({
    key: undefined,
    words: `${LONG_CITATION} · edited`,
  });
  expect(rowReferenceWords(link, { names, statuses: NO_STATUSES }, undefined)).toEqual({
    key: undefined,
    words: LONG_CITATION,
  });
  expect(
    rowReferenceWords(
      link,
      { edited: new Set([EDITED]), names: new Map(), statuses: NO_STATUSES },
      undefined
    )
  ).toEqual({
    key: undefined,
    words: EDITED,
  });
  const root = document.createElement("div");
  root.innerHTML = `<p>See ${EDITED} today</p>`;
  linkRowReferences(
    root,
    { edited: new Set([EDITED]), issues: [], names, statuses: NO_STATUSES },
    undefined
  );
  expect(root.textContent).toBe(`See ${LONG_CITATION} · edited today`);
});

test("a text is read once however often a row draws it, and again for another text or other keys", () => {
  const reads = spyOn(textReferences, "readTextReferences");
  try {
    const text = "Kept reading: see dispatch://CORE-206/spec#b-r1 and CORE-207.";
    const issues = ["CORE-207"];
    const first = rowReferences(text, issues);
    expect(rowReferences(text, issues), "a second draw read other references").toEqual(first);
    expect(
      rowReferences(text, [...issues]),
      "the same keys in another list read other references"
    ).toEqual(first);
    expect(reads, "the same text and keys were read more than once").toHaveBeenCalledTimes(1);
    expect(first.map((one) => [one.reference, one.path])).toEqual([
      ["dispatch://CORE-206/spec#b-r1", "/issues/CORE-206/spec#b-r1"],
      ["dispatch://CORE-207", "/issues/CORE-207"],
    ]);

    const ambiguous = new Set(["dispatch://CORE-206/spec#b-r1"]);
    expect(
      rowReferences(text, issues, ambiguous).map((one) => one.reference),
      "a reference read ambiguous since is still linked"
    ).toEqual(["dispatch://CORE-207"]);
    expect(reads, "a new ambiguous set read the text again").toHaveBeenCalledTimes(1);

    expect(rowReferences(text, []).map((one) => one.reference)).toEqual([
      "dispatch://CORE-206/spec#b-r1",
    ]);
    rowReferences(`${text} More.`, issues);
    expect(reads, "other keys or another text were not read").toHaveBeenCalledTimes(3);
  } finally {
    reads.mockRestore();
  }
});

test("a text's citations are read once however often they are asked", () => {
  const reads = spyOn(textReferences, "readTextReferences");
  try {
    const text = "Cited once: see dispatch://CORE-601/spec#b-r1 and CORE-602.";
    const cited = citedReferences(text);
    expect(citedReferences(text), "a second ask cited other references").toEqual(cited);
    expect(reads, "the text cited twice was not read once").toHaveBeenCalledTimes(1);
    expect(cited).toEqual(["dispatch://CORE-601/spec#b-r1", "dispatch://CORE-602"]);
  } finally {
    reads.mockRestore();
  }
});

test("a text's fifth list of keys evicts the slot asked longest ago, and keeps one just asked again", () => {
  const reads = spyOn(textReferences, "readTextReferences");
  try {
    const text = "Slots kept: see CORE-301, CORE-302, CORE-303, CORE-304 and CORE-305.";
    const first = ["CORE-301"];
    const second = ["CORE-302"];
    for (const issues of [first, second, ["CORE-303"], ["CORE-304"]]) {
      rowReferences(text, issues);
    }
    expect(reads, "four lists of keys were not each read once").toHaveBeenCalledTimes(4);
    rowReferences(text, first);
    expect(reads, "a kept list was read again").toHaveBeenCalledTimes(4);
    rowReferences(text, ["CORE-305"]);
    expect(reads, "the fifth list of keys was not read").toHaveBeenCalledTimes(5);
    rowReferences(text, first);
    expect(reads, "the list just asked again was evicted by the fifth").toHaveBeenCalledTimes(5);
    rowReferences(text, second);
    expect(reads, "the list asked longest ago was kept past the fifth").toHaveBeenCalledTimes(6);
  } finally {
    reads.mockRestore();
  }
});

test("the 65th set of keys forgets the first 64, counted from a table the row starts empty", () => {
  for (let i = 1; i <= 63; i += 1) {
    rowReferences("A filler text.", [`CORE-${500 + i}`]);
  }
  const reads = spyOn(textReferences, "readTextReferences");
  try {
    const text = "Kept list: see CORE-401 and CORE-402.";
    rowReferences(text, ["CORE-401"]);
    rowReferences(text, ["CORE-402"]);
    expect(reads, "the two lists of keys were not each read once").toHaveBeenCalledTimes(2);
    rowReferences(text, ["CORE-401"]);
    expect(
      reads,
      "the 65th set of keys did not forget the first list's set, so the table did not start empty"
    ).toHaveBeenCalledTimes(3);
  } finally {
    reads.mockRestore();
  }
});
