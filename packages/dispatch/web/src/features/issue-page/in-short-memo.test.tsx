import { afterEach, beforeAll, beforeEach, describe, expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { primarySpec } from "../../api/issue-cache";
import type { IssueDetails } from "../../api/types";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { IssueOutlinePage } from "./IssueOutlinePage";
import { presetPath } from "./issue-address";
import { AppProviders, inDocument, stubReads } from "./slots/stage-fixtures";
import { treeAnswer, treeNode } from "./tree-read/tree-fixtures";
import type { TreeAnswer, TreeAnswerNode } from "./tree-read/tree-read";

/**
 * In short's sentences come from the issue read before the tree read answers (R3, decision 628).
 *
 * Below 1024 px In short stands above the view's first row (`contents-frame.tsx`'
 * `ThreeThingsAbove`), with the children's section under it, and from 1024 px up at the head of
 * the Contents pane (`IssueContentsPane`, which draws `slots/contents.tsx`' `ContentsSlot`), with
 * the Contents heading under it. Its three sentences are the spec's memo, a summary callout. The
 * tree read carries that callout as a node, and it answers after the page first draws In short,
 * so drawn from the tree alone the sentences came late and pushed In short's rows, and what
 * stands under them, down. The issue read (`GET /api/v1/issues/{key}`), which the page holds
 * before it draws, now carries the memo's id and its words too (`IssueDetails.memo`), each member
 * as the tree read's memo node carries it: In short draws its sentences from that field until the
 * tree's memo node stands, and then from the node, with the same words. The tree read's answer is
 * the newer, so once the tree is built from it the field is drawn no more. Where the field is
 * absent, In short draws as it did before the field.
 *
 * The issue read is the server's own answer on the load rows' seed with its summary callout
 * (`__fixtures__/issue-read-memo.json`, whose first member names the head it was captured at),
 * and the tree's memo node carries the field's words, as the tree read answers that callout:
 * the spec's first block. Each case draws the page (`IssueOutlinePage`) at Conversation's address
 * at its width, under what the app provides above it, with every outline read held until the case
 * answers it, and reads In short where the page draws it. A watcher of the document notes each
 * change to In short's sentences: their list put into an In short already drawn, and any change
 * inside that list, so a sentence that was not in In short's first drawing, or that changed after
 * it, is named. What stands under In short keeps its box where it is the same element with the
 * same elements before it (`placeOf`).
 */

/** The issue read's answer, as the server answered it on the seed with its summary callout. */
const ISSUE: IssueDetails = JSON.parse(
  readFileSync(new URL("./__fixtures__/issue-read-memo.json", import.meta.url), "utf8")
).answer;

/** The memo's id and words the issue read carries. */
const MEMO: NonNullable<IssueDetails["memo"]> = (() => {
  if (ISSUE.memo === undefined) throw new Error("the captured issue read carries no memo");
  return ISSUE.memo;
})();

/** The sentences In short draws of the seed's summary callout, each after its label. */
const MEMO_SENTENCES = [
  "What it is: The issue page draws its first screen within two and a half seconds at the largest issue's size.",
  "Why it matters: Each act the reader makes shows its result within two hundred milliseconds, so no reader waits on the page.",
  "Done when: It is done when nothing the page has drawn moves once it is drawn.",
];

/** Other words for the memo, which a tree read that answers after an edit of the spec holds. */
const EDITED = "It is a list. It matters to writers. It is done when it reads.";

/** The sentences In short draws of `EDITED`. */
const EDITED_SENTENCES = [
  "What it is: It is a list.",
  "Why it matters: It matters to writers.",
  "Done when: It is done when it reads.",
];

/** The tree read's memo node: the summary callout, the first block of the issue's spec, with the
 *  words `memo` carries. */
function memoNode(memo: Pick<typeof MEMO, "supertag" | "text" | "text_tree">): TreeAnswerNode {
  const spec = primarySpec(ISSUE);
  if (spec === undefined) throw new Error("the captured issue read holds no spec");
  return treeNode("summary", memo.supertag, ISSUE.key, {
    ...inDocument(spec, 0),
    issue: ISSUE.key,
    text: memo.text,
    ...(memo.text_tree === undefined ? {} : { text_tree: memo.text_tree }),
  });
}

/** The tree read's answer for the issue holding `memo` under it first, or no memo. */
function treeWith(memo: TreeAnswerNode | undefined): TreeAnswer {
  const issue = treeNode(ISSUE.key, "issue", null);
  return treeAnswer(memo === undefined ? [issue] : [issue, memo], [], { issue: ISSUE.key });
}

/** The tree read's memo node with the issue read's words. */
const SAME_MEMO = memoNode(MEMO);

/** The tree read's memo node with `EDITED` in place of the issue read's words, as a tree read
 *  that answers after an edit of the spec holds it. */
const EDITED_MEMO = memoNode({
  supertag: MEMO.supertag,
  text: EDITED,
  text_tree: {
    content: [
      {
        content: [{ content: [{ text: EDITED, type: "text" }], type: "paragraph" }],
        type: MEMO.supertag,
      },
    ],
    type: "doc",
  },
});

/** In short, wherever the page draws it. */
const IN_SHORT = "[data-testid='issue-three-things']";

/** The Contents pane, which stands beside the stage from 1024 px up. */
const PANE = "[data-testid='issue-contents']";

/** The rooms whose words change in place, each holding its box from its first drawing: In
 *  short's counts, the view row's signals and the header's count. */
const HELD_ROOMS = "[data-brief-counts], [data-preset-signal], [data-testid='issue-whose-turn']";

let stubs: { mockRestore(): void }[] = [];
let restoreViewport: () => void = () => {};
let held: ((answer: TreeAnswer) => void)[] = [];
let watcher: MutationObserver | undefined;
/** Each change to In short's sentences the watcher saw, in the words of `noteChanges`. */
let changes: string[] = [];

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  held = [];
  changes = [];
});

afterEach(() => {
  watcher?.disconnect();
  watcher = undefined;
  cleanup();
  restoreViewport();
  for (const stub of stubs.reverse()) stub.mockRestore();
  stubs = [];
});

/** What a node of the document is, in a few words: an element by its tag and its words, a text
 *  by its words. */
function named(node: Node): string {
  const words = (node.textContent ?? "").trim();
  return node instanceof Element ? `${node.tagName} "${words}"` : `text "${words}"`;
}

/** Notes, from `records`, each change to In short's sentences: their list put into an In short
 *  the document already held, and every node put into or taken out of that list, or text changed
 *  inside it. */
function noteChanges(records: readonly MutationRecord[]): void {
  for (const record of records) {
    const { target } = record;
    const element = target instanceof Element ? target : target.parentElement;
    const section = element?.closest(IN_SHORT);
    if (element === null || element === undefined || section === null || section === undefined) {
      continue;
    }
    if (element === section) {
      for (const added of record.addedNodes) {
        if (added.nodeName === "UL") changes.push(`the sentences put in: ${named(added)}`);
      }
      for (const removed of record.removedNodes) {
        if (removed.nodeName === "UL") changes.push(`the sentences taken out: ${named(removed)}`);
      }
      continue;
    }
    if (element.closest("ul")?.parentElement !== section) continue;
    if (record.type === "characterData") {
      changes.push(`text changed to "${target.textContent ?? ""}" in ${named(element)}`);
      continue;
    }
    for (const added of record.addedNodes) changes.push(`${named(added)} put in ${named(element)}`);
    for (const removed of record.removedNodes) {
      changes.push(`${named(removed)} taken out of ${named(element)}`);
    }
  }
}

/** A place where the page draws In short (decision 628): its width, the view it is drawn at,
 *  what stands under it, and the tree read it reads the memo from. */
interface Place {
  /** The place, in words, which names its cases. */
  readonly name: string;
  /** What stands under In short there, in words. */
  readonly underName: string;
  /** The view whose address the page is drawn at. */
  readonly preset: "conversation" | "spec";
  readonly width: number;
  /** Whether In short stands in the Contents pane there. */
  readonly paned: boolean;
  /** Whether a call of the tree route with `view` is the read In short reads the memo from,
   *  which the case holds until it answers it (`answerTree`). */
  readonly holds: (view: string | undefined) => boolean;
  /** That read's answer for the issue holding `memo` first, or no memo. */
  readonly answer: (memo: TreeAnswerNode | undefined) => TreeAnswer;
  /** What stands under In short now, or null where it is not drawn. */
  readonly under: () => Element | null;
  /** Waits for the page to draw what that read's answer brings. */
  readonly settled: () => void;
}

/** The statement the Spec view's read answers beside the memo, whose row the Spec view draws once
 *  that answer is drawn. */
const STATEMENT = (() => {
  const spec = primarySpec(ISSUE);
  if (spec === undefined) throw new Error("the captured issue read holds no spec");
  return {
    ...treeNode("r1", "requirement", ISSUE.key, {
      ...inDocument(spec, 1),
      issue: ISSUE.key,
      text: "The page draws its first screen within the bound.",
    }),
    role: "query" as const,
  };
})();

/** In short's rows draw their counts once the tree is built from every read
 *  (`useDeferredBriefCounts`), from the same tree In short reads its memo node in. */
function countsDrawn(): void {
  const counts = document.querySelector(`${IN_SHORT} [data-brief-row='plan'] [data-brief-counts]`);
  expect(counts?.textContent ?? "", "In short's rows drew no counts").not.toBe("");
}

/** Below 1024 px above the stage, In short over the children's section. */
const ABOVE: Place = {
  answer: treeWith,
  holds: (view) => view === undefined,
  name: "below 1024 px, above the stage",
  paned: false,
  preset: "conversation",
  settled: countsDrawn,
  under: () => document.querySelector("[data-children-section]"),
  underName: "the children's section",
  width: PHONE_WIDTH,
};

/** From 1024 px up in the Contents pane, In short over the Contents heading. */
const PANED: Place = {
  answer: treeWith,
  holds: (view) => view === undefined,
  name: "from 1024 px up, in the Contents pane",
  paned: true,
  preset: "conversation",
  settled: countsDrawn,
  under: () => {
    const pane = document.querySelector(PANE);
    return (
      [...(pane?.querySelectorAll("h2") ?? [])].find((one) => one.closest(IN_SHORT) === null) ??
      null
    );
  },
  underName: "the Contents heading",
  width: DESKTOP_WIDTH,
};

/** Below 1024 px in the Spec view, In short as its own first group, over the statements. Its memo
 *  comes from the Spec view's read, which a load of Spec sends, and no outline read below
 *  1024 px. */
const SPEC_GROUP: Place = {
  answer: (memo) =>
    treeAnswer(
      [treeNode(ISSUE.key, "issue", null), ...(memo === undefined ? [] : [memo]), STATEMENT],
      [],
      { issue: ISSUE.key, view: "spec" }
    ),
  holds: (view) => view === "spec" || view === undefined,
  name: "below 1024 px, as the Spec view's own first group",
  paned: false,
  preset: "spec",
  settled: () =>
    expect(
      document.querySelector("[data-spec-body] [data-spec-statement]"),
      "the Spec view drew no statement"
    ).not.toBeNull(),
  under: () =>
    document.querySelector(`[data-spec-body] ${IN_SHORT}`)?.parentElement?.nextElementSibling ??
    null,
  underName: "the statements under it",
  width: PHONE_WIDTH,
};

/**
 * The page at `place`'s view's address and width, under what the app provides above it. The issue
 * read answered `issue`; each call of the read In short reads the memo from is held until
 * `answerTree`; any other view read answers at once with an empty tree (In short's rows count the
 * plan's tasks from Plan's view read, `planTasksOut`). The watcher notes each change to In short's
 * sentences from before the first drawing.
 */
function drawPage(issue: IssueDetails, place: Place): void {
  stubs = [
    ...stubReads(),
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getIssueTree").mockImplementation((_key, query = {}) => {
      if (!place.holds(query.view)) {
        return Promise.resolve(treeAnswer([], [], { issue: issue.key, view: query.view ?? "" }));
      }
      const answer = Promise.withResolvers<TreeAnswer>();
      held.push(answer.resolve);
      return answer.promise;
    }),
  ];
  restoreViewport = stubViewport(place.width);
  watcher = new MutationObserver(noteChanges);
  watcher.observe(document.body, { characterData: true, childList: true, subtree: true });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <MemoryRouter initialEntries={[presetPath(issue.key, place.preset)]}>
      <AppProviders client={client}>
        <IssueOutlinePage />
      </AppProviders>
    </MemoryRouter>
  );
}

/** What In short draws at one moment (`inShortNow`). */
interface InShortDrawn {
  /** The sentences' items, in their order. */
  readonly items: readonly Element[];
  /** The sentences' list, or null where In short draws no sentence. */
  readonly list: Element | null;
  /** In short itself. */
  readonly section: Element;
  /** Each sentence's words, its label first. */
  readonly sentences: readonly string[];
  /** What stands under In short (`Place.under`); null where it is not drawn. */
  readonly under: Element | null;
}

/** What In short draws now (`InShortDrawn`): its section, which the page draws once, where
 *  `place` puts it. */
function inShortNow(place: Place): InShortDrawn {
  const sections = [...document.querySelectorAll(IN_SHORT)];
  expect(sections.length, "the page draws In short once").toBe(1);
  const [section] = sections;
  if (section === undefined) throw new Error("the page draws no In short");
  expect(
    section.closest(PANE) !== null,
    place.paned ? "In short stands in the Contents pane" : "In short stands outside the pane"
  ).toBe(place.paned);
  const list = section.querySelector(":scope > ul");
  const items = [...(list?.querySelectorAll(":scope > li") ?? [])];
  return {
    items,
    list,
    section,
    sentences: items.map((item) => item.textContent ?? ""),
    under: place.under(),
  };
}

/** The words of `element`'s own text, not its children's elements'. */
function ownWords(element: Element): string {
  return [...element.childNodes]
    .filter((node) => node.nodeType === Node.TEXT_NODE)
    .map((node) => node.textContent ?? "")
    .join("")
    .trim();
}

/** Where `box` stands under In short: each element before it in document order inside the
 *  nearest element that holds both, by its tag and its own words, its ancestors by their tag
 *  alone, and nothing inside a room whose words change in place (`HELD_ROOMS`); or undefined where
 *  the document no longer holds it. */
function placeOf(box: Element, inShort: Element): string | undefined {
  if (!box.isConnected) return undefined;
  let within: Element | null = inShort;
  while (within !== null && !within.contains(box)) within = within.parentElement;
  const parts: string[] = [];
  const visit = (element: Element): boolean => {
    for (const child of element.children) {
      if (child === box) return true;
      if (child.matches(HELD_ROOMS)) continue;
      if (child.contains(box)) {
        parts.push(child.tagName);
        return visit(child);
      }
      parts.push(`${child.tagName} ${ownWords(child)}`);
      visit(child);
    }
    return false;
  };
  visit(within ?? document.body);
  return parts.join("\n");
}

/** Waits for the read In short reads the memo from to be sent, which stays held, and for In short
 *  and what stands under it to be drawn, and answers what In short draws then: that read has not
 *  answered. */
async function beforeTheTree(place: Place): Promise<InShortDrawn> {
  await waitFor(() => expect(held.length, "the page sent no such read").toBeGreaterThan(0));
  await waitFor(() => {
    expect(document.querySelector(IN_SHORT), "the page drew no In short").not.toBeNull();
    expect(place.under(), `the page drew no ${place.underName}`).not.toBeNull();
  });
  return inShortNow(place);
}

/** Answers every held read with `answer`, then waits for the page to draw what it brings
 *  (`Place.settled`). */
async function answerTree(place: Place, answer: TreeAnswer): Promise<void> {
  await act(async () => {
    for (const resolve of held.splice(0)) resolve(answer);
  });
  await waitFor(place.settled, { timeout: 10_000 });
}

/** In short's first drawing, before the read it reads the memo from answered, with the issue
 *  read's memo: its three sentences, and no change to them since. */
async function drawsTheField(place: Place): Promise<InShortDrawn> {
  const first = await beforeTheTree(place);
  expect(
    { changes: [...changes], sentences: first.sentences },
    "In short's first drawing, before any tree read answered"
  ).toEqual({ changes: [], sentences: MEMO_SENTENCES });
  return first;
}

for (const place of [ABOVE, PANED, SPEC_GROUP]) {
  describe(place.name, () => {
    // Rows 1 and 2: with the issue read answered, its `memo` set, and the read In short reads the
    // memo from not answered, In short draws the field's three sentences in its first drawing;
    // once that read's memo node stands with the same words, the same list and items hold the
    // same words, with no change between, and what stands under In short keeps its place.
    test(`In short draws the issue read's memo in its first drawing, before any tree read answers, and the tree's same node changes neither its words nor the box of ${place.underName}`, async () => {
      drawPage(ISSUE, place);
      const first = await drawsTheField(place);
      const was = first.under === null ? undefined : placeOf(first.under, first.section);
      await answerTree(place, place.answer(SAME_MEMO));
      const after = inShortNow(place);
      expect(
        {
          changes: [...changes],
          sameItems:
            after.items.length === first.items.length &&
            after.items.every((item, at) => item === first.items[at]),
          sameList: after.list !== null && after.list === first.list,
          sameSection: after.section === first.section,
          sameUnder: after.under !== null && after.under === first.under,
          sentences: after.sentences,
          underPlace: after.under === null ? undefined : placeOf(after.under, after.section),
        },
        "In short once the tree's memo node stands with the field's words"
      ).toEqual({
        changes: [],
        sameItems: true,
        sameList: true,
        sameSection: true,
        sameUnder: true,
        sentences: MEMO_SENTENCES,
        underPlace: was,
      });
    });

    // Row 3: the read holds other words than the issue read, as after an edit of the spec
    // between the two reads: once its memo node stands, In short draws the read's words.
    test("In short draws the tree's memo once it stands where its words are not the issue read's", async () => {
      drawPage(ISSUE, place);
      await drawsTheField(place);
      await answerTree(place, place.answer(EDITED_MEMO));
      await waitFor(() =>
        expect(inShortNow(place).sentences, "In short once the tree's memo node stands").toEqual(
          EDITED_SENTENCES
        )
      );
    });

    // Row 4: an issue read with no `memo` - a server of the release before, or a spec that
    // opens with no callout - draws In short as before the field: no sentence until the read
    // answers, then the read's.
    test("an issue read with no memo draws In short as before: no sentence until the tree's memo node stands, then its words", async () => {
      const { memo: _memo, ...bare } = ISSUE;
      drawPage(bare, place);
      const first = await beforeTheTree(place);
      expect(
        { list: first.list !== null, sentences: first.sentences },
        "In short before the tree read"
      ).toEqual({ list: false, sentences: [] });
      await answerTree(place, place.answer(SAME_MEMO));
      await waitFor(() =>
        expect(inShortNow(place).sentences, "In short once the tree's memo node stands").toEqual(
          MEMO_SENTENCES
        )
      );
    });

    // Row 4a: the read answers with no memo node, the memo taken out of the spec between the two
    // reads. Its answer is the newer, so In short draws as for an issue with no memo, and the
    // field is not drawn after it.
    test("In short draws no sentence once the tree is built from an answer that holds no memo, though the issue read held one", async () => {
      drawPage(ISSUE, place);
      await drawsTheField(place);
      await answerTree(place, place.answer(undefined));
      const after = inShortNow(place);
      expect(
        { list: after.list !== null, sentences: after.sentences },
        "In short once the tree is built from an answer with no memo"
      ).toEqual({ list: false, sentences: [] });
    });
  });
}
