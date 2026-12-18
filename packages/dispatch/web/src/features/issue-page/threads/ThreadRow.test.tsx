import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import {
  READING_MATH_LINE,
  READING_MATH_LINE_WORDS,
  READING_MATH_TEXT,
  READING_MATH_TEXT_TREE,
  READING_MATH_TREE,
} from "../../../__tests__/reading-math";
import { api } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import type { PublishedReferences } from "../../refs/reference-names";
import { NoTooltips } from "../NoTooltips";
import { Publisher, publishedNames } from "../projection-fixture";
import { AppProviders } from "../slots/stage-fixtures";
import { ThreadRow } from "./ThreadRow";
import { fixtureRecord as record } from "./thread-fixtures";
import type { ThreadRecord } from "./thread-records";
import { threadRow } from "./thread-row";

/**
 * A row's first line (R7): the page's one line of its record's root, through the projection the
 * page draws a node's first line with (`node-line.tsx`), over the server's answers captured at
 * the stack base (`fixtures/README.md`).
 */

const KEY = "PDFD720CB-1";

/** Renders one row of `shown` under the page's providers. */
function drawRow(shown: ThreadRecord, published?: PublishedReferences) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter>
      <AppProviders client={client}>
        {published === undefined ? null : <Publisher published={published} />}
        <NoTooltips>
          <ol>
            <ThreadRow
              href="/"
              issueKey={KEY}
              mark={undefined}
              record={shown}
              text={threadRow(shown, { author: (actor) => actor.id, project: "PDFD720CB" })}
            />
          </ol>
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
}

/** The first line the row of `shown` draws, once the projection has answered. */
async function firstLineOf(shown: ThreadRecord, published?: PublishedReferences): Promise<string> {
  const view = drawRow(shown, published);
  try {
    const line = () => view.container.querySelector("[data-thread-first-line]")?.textContent ?? "";
    await waitFor(() => expect(line()).not.toBe(""));
    return line();
  } finally {
    view.unmount();
  }
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("a row's first line is its root's first block of words, to its sentence's end", async () => {
  expect(await firstLineOf(record("18ddeb81"))).toBe("The list reads three routes.");
  expect(await firstLineOf(record("0d7bfef6"))).toBe("The row draws its first line.");
  expect(await firstLineOf(record("b5979723"))).toBe("Filler comment 38 on the list.");
  expect(await firstLineOf(record("4b7efdcf"))).toBe(
    "Should Waiting on me leave out the daemon's threads?"
  );
});

test("a first line longer than the row is cut at a word with an ellipsis", async () => {
  const root = record("a59f2ee7").root;
  const whole = "body" in root ? (root.body.split("\n")[0] ?? "") : "";
  const drawn = await firstLineOf(record("a59f2ee7"));
  expect(drawn.endsWith("…")).toBe(true);
  const stem = drawn.slice(0, -1);
  expect(stem.length).toBeLessThanOrEqual(100);
  expect(whole.startsWith(stem)).toBe(true);
  expect(whole.charAt(stem.length)).toBe(" ");
});

test("a row's first line reads a reference in its root's words as its target's name", async () => {
  const cited = "dispatch://CORE-2/spec#b-r1";
  const name = "the queue's drain";
  const references = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
  const base = record("b5979723");
  const shown = {
    ...base,
    root: {
      ...base.root,
      body: `Ask about ${cited} **first**.\n\nThen the rest.`,
      body_tree: undefined,
    },
  } as ThreadRecord;
  try {
    expect(await firstLineOf(shown, publishedNames(new Map([[cited, name]])))).toBe(
      `Ask about ${name} first.`
    );
  } finally {
    references.mockRestore();
  }
});

// A row's first line is its root's first block, which holds the inline formula; the display
// formula and the fence are blocks after it, so the line holds neither.
test("node-row-first-line: a thread row's first line holds the inline source and none of the later blocks", async () => {
  const base = record("b5979723");
  for (const [tree, expected] of [
    [READING_MATH_TREE, READING_MATH_LINE_WORDS],
    [READING_MATH_TEXT_TREE, READING_MATH_LINE],
  ] as const) {
    const shown = {
      ...base,
      root: { ...base.root, body: READING_MATH_TEXT, body_tree: tree },
    } as ThreadRecord;
    expect(await firstLineOf(shown)).toBe(expected);
  }
});

test("a row draws its last activity in one time element with no nested time", () => {
  const shown = record("18ddeb81");
  const view = drawRow(shown);
  try {
    const times = view.container.querySelectorAll("time");
    expect(times.length, "the row drew more or fewer than one time element").toBe(1);
    const activityTime = view.container.querySelector("[data-thread-activity] time[datetime]");
    expect(activityTime?.getAttribute("datetime")).toBe(shown.lastActivity);
    expect(view.container.querySelector("time time")).toBeNull();
  } finally {
    view.unmount();
  }
});
