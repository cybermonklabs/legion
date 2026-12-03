import { afterEach, beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import type { IDCandidate } from "../../api/types";
import { badgeLow } from "../../theme/classes";
import { linkText, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ItemMatches } from "./ItemMatches";
import { AUTHOR_TEXT_ATTRIBUTE, PAGE_CHROME_ATTRIBUTE } from "./page-structure";
import { CONTROL_LABELS, ITEM_MATCH_WORDS } from "./page-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

/** Two comments of CORE-1 whose ids share their first eight characters, `c0ffee00`. */
const FIRST = "c0ffee00-0000-4000-8000-000000000001";
const TWIN = "c0ffee00-1111-4111-8111-111111111111";

function comment(id: string, first_line: string, more: Partial<IDCandidate> = {}): IDCandidate {
  return {
    first_line,
    id,
    issue_key: "CORE-1",
    kind: "comment",
    ref: `dispatch://CORE-1/comment/${id}`,
    ...more,
  };
}

/** The list of `candidates` for `c0ffee00` written short on CORE-1, in the box its heading
 *  stands in. */
async function drawMatches(
  candidates: readonly IDCandidate[],
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
): Promise<HTMLElement> {
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ItemMatches
          candidates={candidates}
          route={{ id: "c0ffee00", key: "CORE-1", kind: "comment" }}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const heading = await screen.findByRole("heading", { level: 2, name: ITEM_MATCH_WORDS.matched });
  const list = heading.parentElement;
  if (list === null) throw new Error("the matches' heading stands in no list");
  return list;
}

/** The text of every text node in `root` that stands in neither the page's mark nor an
 *  author's, which the page divides into neither (c-plain-words' `undividedTexts`). */
function undividedTexts(root: HTMLElement): string[] {
  const found: string[] = [];
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    const text = (node.textContent ?? "").trim();
    const marked = node.parentElement?.closest(
      `[${PAGE_CHROME_ATTRIBUTE}], [${AUTHOR_TEXT_ATTRIBUTE}]`
    );
    if (text !== "" && (marked === null || marked === undefined)) found.push(text);
  }
  return found;
}

// Part N's R9 and R13, and the reviewer's finding 1 on 24988f44: the new page's list of the items
// an id written short names stands under the issue title's heading, at the page's second level,
// in the page's colours, with its own words marked as the page's and each match's words as its
// author's. Each match links to its whole address, and nothing else is linked: the list draws no
// link back to the issue and no sentence that tells the reader what to do. Drawn by today's list
// (`ItemMatchList`), the heading would be a second `<h1>`, the words would carry no mark, and the
// list would draw today's ink, link and badge colours.
test("the list of an id's matches is headed at the page's second level, links each match whole, marks its words and draws none of today's colours", async () => {
  const list = await drawMatches([
    comment(FIRST, "Anchored note."),
    comment(TWIN, "The twin note.", { edited_at: "2026-11-20T10:00:00Z" }),
  ]);
  expect(screen.queryAllByRole("heading", { level: 1 })).toEqual([]);
  expect(within(list).getByRole("heading", { level: 2 })).toHaveAttribute(PAGE_CHROME_ATTRIBUTE);

  expect(within(list).getAllByRole("listitem")).toHaveLength(2);
  for (const [id, words] of [
    [FIRST, "Anchored note."],
    [TWIN, "The twin note."],
  ] as const) {
    const link = within(list).getByRole("link", { name: words });
    expect(link).toHaveAttribute("href", `/issues/CORE-1/comments/${id}`);
    expect(
      within(link).getByText(words).closest(`[${AUTHOR_TEXT_ATTRIBUTE}]`),
      `the first line of ${id} is not marked as its author's`
    ).not.toBeNull();
  }
  const nouns = within(list).getAllByText(ITEM_MATCH_WORDS.kinds.comment, { exact: true });
  expect(nouns).toHaveLength(2);
  for (const noun of nouns) expect(noun).toHaveAttribute(PAGE_CHROME_ATTRIBUTE);
  expect(
    [...list.querySelectorAll(`[${PAGE_CHROME_ATTRIBUTE}]`)].filter(
      (element) => element.textContent === ` · ${CONTROL_LABELS.post_edited}`
    ),
    "the edited match's mark is not the page's own word"
  ).toHaveLength(1);

  expect(within(list).getAllByRole("link"), "the list links more than its matches").toHaveLength(2);

  // The line names the id, the count and the issue, each its author's, in the page's words.
  const line = list.querySelector("p");
  expect(line).toHaveAttribute(PAGE_CHROME_ATTRIBUTE);
  expect(line?.textContent).toBe(
    `c0ffee00${ITEM_MATCH_WORDS.line.before_count}2${ITEM_MATCH_WORDS.line.before_key}CORE-1`
  );
  expect(
    [...(line?.querySelectorAll(`[${AUTHOR_TEXT_ATTRIBUTE}]`) ?? [])].map(
      (element) => element.textContent
    )
  ).toEqual(["c0ffee00", "2", "CORE-1"]);

  expect(undividedTexts(list)).toEqual([]);
  const today = [textPrimaryOnCanvas, linkText, badgeLow.bg].flatMap((classes) =>
    classes.split(" ")
  );
  expect(
    [list, ...list.querySelectorAll("*")]
      .flatMap((element) => [...element.classList])
      .filter((name) => today.includes(name))
  ).toEqual([]);
});

// A link's words hold no markup, so a match's first line is read as its plain-text projection,
// the reading list's `issue-page-item-match-first-line`: the bold goes and a `dispatch://`
// address reads as its target's name. CORE-2's summary is in the cache before the list draws, so
// the name is there at once. Drawn as the characters it is, the link would read
// `**Warm** dispatch://CORE-2 first.`.
test("a match's first line reads its plain-text projection, as its author's words", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["issue-summary", "CORE-2"], {
    documents: [],
    key: "CORE-2",
    project: "CORE",
    status: "in_progress",
    title: "Cut the release",
  });
  const list = await drawMatches([comment(FIRST, "**Warm** dispatch://CORE-2 first.")], client);
  const link = await within(list).findByRole("link", {
    name: "Warm CORE-2 Cut the release first.",
  });
  expect(link).toHaveAttribute("href", `/issues/CORE-1/comments/${FIRST}`);
  expect(link.querySelector(`[${AUTHOR_TEXT_ATTRIBUTE}]`)?.textContent).toBe(
    "Warm CORE-2 Cut the release first."
  );
});

// A document's first line is its file's name, which the server sends no tree of: the link draws
// the name as the characters it is, as its author's words, under the page's noun for a document.
test("a document match's first line is its file's name, drawn as its characters", async () => {
  const list = await drawMatches([
    {
      first_line: "*draft*.md",
      id: "c0ffee00-0000-4000-8000-000000000003",
      issue_key: "CORE-1",
      kind: "artifact",
      ref: "dispatch://CORE-1/artifact/draft-md",
    },
  ]);
  const link = within(list).getByRole("link", { name: "*draft*.md" });
  expect(link.querySelector(`[${AUTHOR_TEXT_ATTRIBUTE}]`)?.textContent).toBe("*draft*.md");
  expect(within(list).getByText(ITEM_MATCH_WORDS.kinds.artifact, { exact: true })).toHaveAttribute(
    PAGE_CHROME_ATTRIBUTE
  );
});
