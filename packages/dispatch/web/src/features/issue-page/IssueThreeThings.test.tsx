import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { SENTENCE_TABLE } from "../../__tests__/sentence-table";
import { pageStateText } from "../../theme/classes";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { IssueThreeThings } from "./IssueThreeThings";
import { type BriefCounts, briefCountsOf } from "./in-short-counts";
import { presetPath } from "./issue-address";
import { useIssueNames } from "./one-line";
import {
  type CheckState,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  FILTER_SIGNAL_WORDS,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  VERIFICATION_WORDS,
} from "./page-words";
import { Publisher, publishedNames } from "./projection-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "CORE-1";

function countsFor(steps: number, states: readonly CheckState[]): BriefCounts {
  return briefCountsOf({ count: states.length, states }, { count: steps, unit: "steps" }, false);
}

const NOTHING = countsFor(0, []);

function Head({
  counts,
  look,
  summary,
}: {
  counts: BriefCounts | undefined;
  look: "contents" | "spec";
  summary: string | undefined;
}): ReactNode {
  return (
    <IssueThreeThings
      counts={counts}
      lineNames={useIssueNames(KEY)}
      look={look}
      summary={summary === undefined ? undefined : displayTree(summary)}
      to={(filter) => presetPath(KEY, filter)}
    />
  );
}

interface Drawn {
  readonly counts?: BriefCounts | undefined;
  readonly look?: "contents" | "spec";
  readonly names?: ReadonlyMap<string, string>;
}

function draw(summary: string | undefined, drawn: Drawn = {}): { unmount: () => void } {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
        <ReferenceNamesProvider>
          <Publisher published={publishedNames(drawn.names ?? new Map())} />
          <Head
            counts={"counts" in drawn ? drawn.counts : NOTHING}
            look={drawn.look ?? "contents"}
            summary={summary}
          />
          <Where />
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

function bullets(
  summary: string | undefined,
  drawn?: Drawn
): { labels: string[]; lines: string[]; unmount: () => void } {
  const { unmount } = draw(summary, drawn);
  const items = within(screen.getByTestId("issue-three-things")).queryAllByRole("listitem");
  return {
    labels: items.map((item) => item.querySelector("[data-page-chrome]")?.textContent ?? ""),
    lines: items.map((item) => item.querySelector("[data-author-text]")?.textContent ?? ""),
    unmount,
  };
}

function rowsOf(head: HTMLElement): HTMLElement[] {
  return [...head.querySelectorAll<HTMLElement>("[data-brief-row]")];
}

function rowFor(filter: "plan" | "verification"): HTMLElement {
  const row = rowsOf(screen.getByTestId("issue-three-things")).find(
    (one) => one.getAttribute("data-brief-row") === filter
  );
  if (row === undefined) throw new Error(`the head draws no row for ${filter}`);
  return row;
}

function countsOf(filter: "plan" | "verification"): string {
  return rowFor(filter).querySelector("[data-brief-counts]")?.textContent ?? "";
}

function Where(): ReactNode {
  return <output data-testid="where">{useLocation().pathname}</output>;
}

function where(): string {
  return screen.getByTestId("where").textContent ?? "";
}

test("each sentence stands after its label, with the two rows under them", () => {
  for (const look of ["contents", "spec"] as const) {
    const { labels, lines, unmount } = bullets(
      "One body. Every property shows. The reasoning is one press away.",
      { look }
    );
    try {
      expect(labels).toEqual(["What it is:", "Why it matters:", "Done when:"]);
      expect(lines).toEqual([
        "One body.",
        "Every property shows.",
        "The reasoning is one press away.",
      ]);
      const head = screen.getByTestId("issue-three-things");
      const rows = rowsOf(head);
      expect(rows.map((row) => row.getAttribute("data-brief-row"))).toEqual([
        "plan",
        "verification",
      ]);
      expect(rows.map((row) => row.querySelector("[data-page-chrome]")?.textContent)).toEqual([
        CONTROL_LABELS.in_short_how,
        CONTROL_LABELS.in_short_shown,
      ]);
      const list = head.querySelector("ul");
      expect(list, `${look}: the sentences are not a list`).not.toBeNull();
      for (const row of rows) {
        expect(
          (list?.compareDocumentPosition(row) ?? 0) & Node.DOCUMENT_POSITION_FOLLOWING,
          `${look}: a row does not stand under the sentences`
        ).not.toBe(0);
      }
      expect(head.querySelector("a")).toBeNull();
    } finally {
      unmount();
    }
  }
});

test("a summary of four sentences draws the first three of them", () => {
  const { lines, unmount } = bullets(
    "The issue page draws one ordered body. Every property is visible at every width. " +
      "The reasoning behind each requirement is one press away. Nothing the page drew is lost."
  );
  try {
    expect(lines).toEqual([
      "The issue page draws one ordered body.",
      "Every property is visible at every width.",
      "The reasoning behind each requirement is one press away.",
    ]);
  } finally {
    unmount();
  }
});

test("a summary of two sentences draws two bullets and says nothing about the third", () => {
  const { labels, lines, unmount } = bullets(
    "The page is one outline. It opens folded to the work in front of the reader."
  );
  try {
    expect(lines).toEqual([
      "The page is one outline.",
      "It opens folded to the work in front of the reader.",
    ]);
    expect(labels).toEqual(["What it is:", "Why it matters:"]);
  } finally {
    unmount();
  }
});

test("a summary with no sentence end draws its first line as one sentence", () => {
  for (const [text, line] of [
    ["The page is one outline", "The page is one outline"],
    [
      "The page is one outline that a reader opens folded to the work in front of them, and " +
        "reads at every width with nothing lost along the way",
      "The page is one outline that a reader opens folded to the work in front of them, and " +
        "reads at every…",
    ],
  ] as const) {
    const { lines, unmount } = bullets(text);
    try {
      expect(lines).toEqual([line]);
    } finally {
      unmount();
    }
  }
});

test("a summary that says one sentence twice draws both, each under a key of its own", () => {
  const errors = spyOn(console, "error").mockImplementation(() => {});
  try {
    const { lines, unmount } = bullets(
      "The page is one outline. The page is one outline. It fits a phone."
    );
    try {
      expect(lines).toEqual([
        "The page is one outline.",
        "The page is one outline.",
        "It fits a phone.",
      ]);
      expect(errors.mock.calls.filter((call) => String(call[0]).includes("same key"))).toEqual([]);
    } finally {
      unmount();
    }
  } finally {
    errors.mockRestore();
  }
});

test("a spec with no summary draws the two rows alone", () => {
  const { lines, unmount } = bullets(undefined);
  try {
    expect(lines).toEqual([]);
    const head = screen.getByTestId("issue-three-things");
    expect(head.querySelector("ul")).toBeNull();
    expect(head.textContent).toBe(
      [
        CONTROL_LABELS.in_short,
        CONTROL_LABELS.in_short_how,
        EMPTY_STATE_LINES.plan,
        CONTROL_LABELS.in_short_shown,
        EMPTY_STATE_LINES.verification,
      ].join("")
    );
  } finally {
    unmount();
  }
});

test("while the reads are out, the head draws its heading and labels alone", () => {
  const { lines, unmount } = bullets(undefined, { counts: undefined });
  try {
    expect(lines).toEqual([]);
    const head = screen.getByTestId("issue-three-things");
    expect(head.querySelector("ul")).toBeNull();
    expect(head.textContent).toBe(
      `${CONTROL_LABELS.in_short}${CONTROL_LABELS.in_short_how}${CONTROL_LABELS.in_short_shown}`
    );
    for (const row of rowsOf(head)) {
      expect(row.getAttribute("aria-describedby"), "a row with no counts is described").toBeNull();
    }
  } finally {
    unmount();
  }
});

test("a row's press turns its filter on", async () => {
  const user = userEvent.setup();
  const view = draw(undefined, { counts: countsFor(1, ["passed"]) });
  try {
    expect(where()).toBe(`/issues/${KEY}`);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.in_short_how }));
    expect(where()).toBe(presetPath(KEY, "plan"));
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.in_short_shown }));
    expect(where()).toBe(presetPath(KEY, "verification"));
  } finally {
    view.unmount();
  }
});

test("each row is one tab stop, and Enter on it turns its filter on", async () => {
  const user = userEvent.setup();
  const view = draw(undefined);
  try {
    await user.tab();
    expect(document.activeElement).toBe(rowFor("plan"));
    await user.tab();
    expect(document.activeElement).toBe(rowFor("verification"));
    await user.keyboard("{Enter}");
    expect(where()).toBe(presetPath(KEY, "verification"));
  } finally {
    view.unmount();
  }
});

test("an Enter held down on a row turns its filter on once", () => {
  const view = draw(undefined);
  try {
    for (const filter of ["plan", "verification"] as const) {
      const presses = (init: KeyboardEventInit) =>
        rowFor(filter).dispatchEvent(
          new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter", ...init })
        );
      expect(presses({}), `${filter}: the first Enter`).toBe(true);
      expect(presses({ repeat: true }), `${filter}: an Enter that repeats`).toBe(false);
    }
  } finally {
    view.unmount();
  }
});

test("the checks are drawn by state, adding up to the number of checks", () => {
  const view = draw(undefined, {
    counts: countsFor(0, ["passed", "passed", "failed", "no-result"]),
  });
  try {
    const row = rowFor("verification");
    const total = row.querySelector("[data-brief-total]")?.textContent;
    expect(total).toBe(`4 ${VERIFICATION_WORDS.check_many}`);
    const drawn = [...row.querySelectorAll<HTMLElement>("[data-brief-state]")];
    expect(
      drawn.map((part) => ({
        count: part.querySelector("[data-author-text]")?.textContent,
        shape: part.querySelector("svg")?.getAttribute("data-glyph"),
        state: part.getAttribute("data-brief-state"),
        tone: [pageStateText.failed, pageStateText.passed, pageStateText.quiet].find((one) =>
          part.querySelector("svg")?.classList.contains(one)
        ),
        word: part.querySelector("[data-page-chrome]")?.textContent,
      }))
    ).toEqual([
      {
        count: "1",
        shape: GLYPH_TOKENS.states.check.failed,
        state: "failed",
        tone: pageStateText.failed,
        word: NODE_STATE_WORDS.check.failed,
      },
      {
        count: "1",
        shape: GLYPH_TOKENS.states.check["no-result"],
        state: "no-result",
        tone: pageStateText.quiet,
        word: NODE_STATE_WORDS.check["no-result"],
      },
      {
        count: "2",
        shape: GLYPH_TOKENS.states.check.passed,
        state: "passed",
        tone: pageStateText.passed,
        word: NODE_STATE_WORDS.check.passed,
      },
    ]);
  } finally {
    view.unmount();
  }
});

test("a plan with no task and an issue with no check draw the page's line, and one check reads in the singular", () => {
  for (const { counts, plan, verification } of [
    {
      counts: NOTHING,
      plan: EMPTY_STATE_LINES.plan,
      verification: EMPTY_STATE_LINES.verification,
    },
    {
      counts: countsFor(2, []),
      plan: `2 ${FILTER_SIGNAL_WORDS.steps}`,
      verification: EMPTY_STATE_LINES.verification,
    },
    {
      counts: countsFor(0, ["passed"]),
      plan: EMPTY_STATE_LINES.plan,
      verification: `1 ${VERIFICATION_WORDS.check_one}1 ${NODE_STATE_WORDS.check.passed}`,
    },
  ]) {
    const { unmount } = draw(undefined, { counts });
    try {
      expect(countsOf("plan")).toBe(plan);
      expect(countsOf("verification")).toBe(verification);
    } finally {
      unmount();
    }
  }
});

test("a summary written as bullets draws each item as a sentence", () => {
  const { lines, unmount } = bullets(
    "- What: the page is one outline\n- Why: a reader finds the work\n- Done: it fits a phone"
  );
  try {
    expect(lines).toEqual([
      "What: the page is one outline",
      "Why: a reader finds the work",
      "Done: it fits a phone",
    ]);
  } finally {
    unmount();
  }
});

test("a summary in bold, or ending in a bold sentence, draws that sentence", () => {
  const whole = bullets("**The page is one outline.**");
  try {
    expect(whole.lines).toEqual(["The page is one outline."]);
  } finally {
    whole.unmount();
  }
  const last = bullets("The page is one outline. Nothing is lost. **It fits a phone.**");
  try {
    expect(last.lines).toEqual([
      "The page is one outline.",
      "Nothing is lost.",
      "It fits a phone.",
    ]);
  } finally {
    last.unmount();
  }
});

test("a bulleted summary draws its last item though it has no end mark", () => {
  const { lines, unmount } = bullets(
    "1. The page is one outline.\n2. A reader finds the work in it.\n3. It fits a phone"
  );
  try {
    expect(lines).toEqual([
      "The page is one outline.",
      "A reader finds the work in it.",
      "It fits a phone",
    ]);
  } finally {
    unmount();
  }
});

test("a sentence is ended neither at a leading label nor before a word in lower case", () => {
  const { lines, unmount } = bullets(
    "R1. The page draws one body. It matters to readers, e.g. tester and owner. Done when it ships."
  );
  try {
    expect(lines).toEqual([
      "R1. The page draws one body.",
      "It matters to readers, e.g. tester and owner.",
      "Done when it ships.",
    ]);
  } finally {
    unmount();
  }
});

test("a summary of each row of the sentence table draws the row's stored sentence first", () => {
  for (const row of SENTENCE_TABLE.filter(({ summary }) => summary)) {
    const { labels, lines, unmount } = bullets(row.text);
    try {
      expect(labels[0], `${row.id}: the label`).toBe(CONTROL_LABELS.in_short_what);
      expect(lines[0], row.id).toBe(row.stored);
    } finally {
      unmount();
    }
  }
});

test("a summary of a leading label and words with no end draws its first line", () => {
  const { lines, unmount } = bullets("R1. The page draws one body");
  try {
    expect(lines).toEqual(["R1. The page draws one body"]);
  } finally {
    unmount();
  }
});

test("a summary sentence that cites a block draws the block's name, not its address", () => {
  const cited = `dispatch://${KEY}/spec#b-r1`;
  const summary = `The page is one outline. It draws ${cited} first.`;
  const names = new Map([[cited, "the whole issue in one reading"]]);
  const { lines, unmount } = bullets(summary, { names });
  try {
    expect(lines).toEqual([
      "The page is one outline.",
      "It draws the whole issue in one reading first.",
    ]);
    const head = screen.getByTestId("issue-three-things").textContent;
    expect(head).not.toContain("dispatch://");
    expect(head).not.toContain("#b-");
  } finally {
    unmount();
  }
});

test("a summary sentence that cites a labelled statement stays one sentence under its own label", () => {
  const cited = `dispatch://${KEY}/spec#b-r1`;
  const summary = `The page draws ${cited} first. Every reader finds the work. It fits a phone.`;
  const names = new Map([[cited, "R1. Every node is whole"]]);
  const { labels, lines, unmount } = bullets(summary, { names });
  try {
    expect(lines).toEqual([
      "The page draws R1. Every node is whole first.",
      "Every reader finds the work.",
      "It fits a phone.",
    ]);
    expect(labels).toHaveLength(3);
  } finally {
    unmount();
  }
});

test("a summary with no sentence end that cites a labelled statement draws it as one sentence", () => {
  const cited = `dispatch://${KEY}/spec#b-r1`;
  const summary = `The page draws ${cited} first on every phone`;
  const names = new Map([[cited, "R1. Every node is whole"]]);
  const { labels, lines, unmount } = bullets(summary, { names });
  try {
    expect(lines).toEqual(["The page draws R1. Every node is whole first on every phone"]);
    expect(labels).toEqual(["What it is:"]);
  } finally {
    unmount();
  }
});
