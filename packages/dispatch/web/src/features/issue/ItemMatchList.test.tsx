import { afterEach, beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { BeforeEffects, stepBeforeEffects } from "../../__tests__/before-effects";
import { countEngineParses, displayTree } from "../../__tests__/display-trees";
import { answerQuestionOf, NAMED_QUESTION } from "../../__tests__/question-answers";
import {
  READING_MATH_LINE,
  READING_MATH_LINE_TEXT_TREE,
  READING_MATH_LINE_TEXT_WORDS,
  READING_MATH_LINE_TREE,
  READING_MATH_LINE_WORDS,
} from "../../__tests__/reading-math";
import type { IDCandidate } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ItemMatchList } from "./ItemMatchList";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

// A link's words hold no markup, so each match's first line is read as its plain-text
// projection: the bold goes and a `dispatch://` address to an issue reads as the issue's key - the
// reading list's `item-match-first-line`. CORE-2's summary is in the cache before the list draws,
// so the issue is read at once. Drawn as the characters it is, the link would read
// `**Warm** dispatch://CORE-2 first.`.
test("a match's first line reads its plain-text projection", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["issue-summary", "CORE-2"], {
    documents: [],
    key: "CORE-2",
    project: "CORE",
    status: "in_progress",
    title: "Cut the release",
  });
  const candidates: IDCandidate[] = [
    {
      first_line: "**Warm** dispatch://CORE-2 first.",
      id: "c0ffee00-0000-4000-8000-000000000001",
      issue_key: "CORE-1",
      kind: "comment",
      ref: "dispatch://CORE-1/comment/c0ffee00-0000-4000-8000-000000000001",
    },
  ];
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ItemMatchList
          candidates={candidates}
          route={{ id: "c0ffee00", key: "CORE-1", kind: "comment" }}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  expect(await screen.findByRole("link", { name: "Warm CORE-2 first." })).toHaveAttribute(
    "href",
    "/issues/CORE-1/comments/c0ffee00-0000-4000-8000-000000000001"
  );
});

// A match's first line is the head of the match's own text, so it reads a `#id` against that
// record, and it is drawn from the reading the server sends with it: the link shows the tree's
// words, never a parse of the line. Handed no record, `#q2` would stay as written; drawn from the
// line's markdown, the link would read `now` where the tree reads `later`.
test("a match's first line is drawn from its tree and reads a #id against its own record", async () => {
  const answers = answerQuestionOf("comment", "c0ffee00-0000-4000-8000-000000000002");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const candidates: IDCandidate[] = [
    {
      first_line: "Decide #q2 now.",
      first_line_tree: displayTree("Decide #q2 later."),
      id: "c0ffee00-0000-4000-8000-000000000002",
      issue_key: "CORE-1",
      kind: "comment",
      ref: "dispatch://CORE-1/comment/c0ffee00-0000-4000-8000-000000000002",
    },
  ];
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ItemMatchList
          candidates={candidates}
          route={{ id: "c0ffee00", key: "CORE-1", kind: "comment" }}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(
      await screen.findByRole("link", { name: `Decide ${NAMED_QUESTION} later.` })
    ).toBeDefined();
  } finally {
    answers.restore();
  }
});

// A document's first line is its file's name, which the server sends no tree of: the link draws
// the name as the characters it is and parses nothing, so `*draft*.md` keeps its asterisks. Read
// as markdown, the link would read `draft.md`, and the page would have parsed a stored name.
test("a document match's first line is its file's name, drawn as its characters", async () => {
  const parses = countEngineParses();
  try {
    const candidates: IDCandidate[] = [
      {
        first_line: "*draft*.md",
        id: "c0ffee00-0000-4000-8000-000000000003",
        issue_key: "CORE-1",
        kind: "artifact",
        ref: "dispatch://CORE-1/artifact/draft-md",
      },
    ];
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <ItemMatchList
            candidates={candidates}
            route={{ id: "c0ffee00", key: "CORE-1", kind: "comment" }}
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    expect(await screen.findByRole("link", { name: "*draft*.md" })).toBeDefined();
    expect(parses.count()).toBe(0);
  } finally {
    parses.restore();
  }
});

/** A comment of CORE-1 whose text is the math fixture's: the server cuts its first line, which
 *  holds the inline formula and neither block form. */
const mathMatch: IDCandidate = {
  first_line: READING_MATH_LINE,
  id: "c0ffee00-0000-4000-8000-000000000004",
  issue_key: "CORE-1",
  kind: "comment",
  ref: "dispatch://CORE-1/comment/c0ffee00-0000-4000-8000-000000000004",
};

/** The list of `candidate` alone, with `mounted` run in the commit that mounts it, once its DOM
 *  is in place and before the projection's answer is drawn. */
function drawMatch(candidate: IDCandidate, mounted: () => void = () => {}) {
  const { beforeEffects, step } = stepBeforeEffects();
  beforeEffects(mounted);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ItemMatchList
          candidates={[candidate]}
          route={{ id: "c0ffee00", key: "CORE-1", kind: "comment" }}
        />
        <BeforeEffects step={step} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// A record's first line is drawn from the tree the server cut and read it into: the inline
// formula of a stored tree reads as its source among the words, with no dollars. Over an ordinary
// server's tree the dollars are text, and the link reads them. Until the engine answers, the link
// carries the line as written, and nothing on the page parses it.
test("item-match-first-line: a record's first line shows the stored formula's source among its words, and the line as written until the engine answers", async () => {
  for (const [tree, words] of [
    [READING_MATH_LINE_TREE, READING_MATH_LINE_WORDS],
    [READING_MATH_LINE_TEXT_TREE, READING_MATH_LINE_TEXT_WORDS],
  ] as const) {
    const parses = countEngineParses();
    const drawn: (string | null)[] = [];
    const view = drawMatch({ ...mathMatch, first_line_tree: tree }, () => {
      const link = document.querySelector(`a[href="/issues/CORE-1/comments/${mathMatch.id}"]`);
      drawn.push(link?.textContent ?? null);
    });
    try {
      const link = await screen.findByRole("link", { name: words });
      expect(link.textContent).toBe(words);
      expect(drawn).toEqual([READING_MATH_LINE]);
      expect(parses.count()).toBe(0);
    } finally {
      view.unmount();
      parses.restore();
    }
  }
});

// A document's first line is its file's name, which has no tree: it is drawn as the characters
// it is, so a name holding an inline formula keeps its dollars, on any Dispatch.
test("item-match-first-line: a document match's file name keeps an inline formula's dollars as written", async () => {
  const parses = countEngineParses();
  const view = drawMatch({
    ...mathMatch,
    kind: "artifact",
    ref: "dispatch://CORE-1/artifact/math-md",
  });
  try {
    const link = await screen.findByRole("link", { name: READING_MATH_LINE });
    expect(link.textContent).toBe(READING_MATH_LINE_TEXT_WORDS);
    expect(parses.count()).toBe(0);
  } finally {
    view.unmount();
    parses.restore();
  }
});
