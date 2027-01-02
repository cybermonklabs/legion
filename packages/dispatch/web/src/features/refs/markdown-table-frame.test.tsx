import { afterEach, beforeAll, expect, test } from "bun:test";
import type { DispatchEvent, DisplayTree } from "@legion/contracts";
import { act, cleanup, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { countEngineParses } from "../../__tests__/display-trees";
import { pick } from "../../__tests__/list-picks";
import { stepPageTasks } from "../../__tests__/page-tasks";
import { renderWithQueries } from "../../__tests__/query-provider";
import { markdownTableModelsBuilt } from "../../components/markdown-table-model";
import { MarkdownTableViewsProvider } from "../../components/markdown-table-state";
import { EventBody } from "../activity/EventBody";
import fixtures from "./__fixtures__/display-trees.json";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { warmMarkdownRenderer } from "./markdown-engine";
import { ATTACH_BATCH } from "./markdown-paint";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import { PostBody } from "./PostBody";
import { installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { WHOLE_TEXT } from "./task-comments";

const FRAME = "[data-markdown-table-frame]";
const SMALL_TABLE = "| Item | State |\n| --- | --- |\n| Alder | Ready |";

interface StoredTable {
  readonly name: string;
  readonly markdown: string;
  readonly latest: DisplayTree;
}

function stored(name: string): StoredTable {
  const fixture = (fixtures as StoredTable[]).find((candidate) => candidate.name === name);
  if (fixture === undefined) throw new Error(`Missing stored table fixture ${name}`);
  return fixture;
}

function onlyTable(container: HTMLElement, firstCell: string): HTMLTableElement {
  const tables = container.querySelectorAll<HTMLTableElement>("table");
  expect(tables).toHaveLength(1);
  const [table] = tables;
  expect(table.querySelector("td")?.textContent).toBe(firstCell);
  return table;
}

function onlyFrame(container: HTMLElement, table: HTMLTableElement): HTMLElement {
  const frames = container.querySelectorAll<HTMLElement>(FRAME);
  expect(frames).toHaveLength(1);
  const [frame] = frames;
  expect(frame.querySelector("[data-markdown-table-scroll] table")).toBe(table);
  return frame;
}

beforeAll(warmMarkdownRenderer);
afterEach(cleanup);

test("frames the table nested in a list in a stored display tree", () => {
  const { latest } = stored("table-in-list");
  const { container } = renderWithQueries(
    <MarkdownBody
      markdown="Fallback prose without a table."
      taskComments={WHOLE_TEXT}
      tree={latest}
    />
  );
  const table = onlyTable(container, "Willow");
  expect(table.closest("li")?.textContent).toContain("Inventory");
  onlyFrame(container, table);
});

test("frames the table parsed by the browser", () => {
  const parses = countEngineParses();
  try {
    const { container } = renderWithQueries(
      <MarkdownBody markdown={SMALL_TABLE} taskComments={WHOLE_TEXT} />
    );
    const table = onlyTable(container, "Alder");
    expect(parses.count()).toBeGreaterThan(0);
    onlyFrame(container, table);
  } finally {
    parses.restore();
  }
});

test("frames the table returned by a worker parse", async () => {
  const fixture = stored("table-reference");
  const markdown = `${"Worker prose ".repeat(markdownWorkerThreshold)}\n\n${fixture.markdown}`;
  const worker = installFakeParseWorker();
  try {
    const { container } = renderWithQueries(
      <MarkdownBody markdown={markdown} resolveReferences={false} taskComments={WHOLE_TEXT} />
    );
    await worker.waitForRequests(1);
    expect(worker.requests[0]?.markdown).toBe(markdown);
    expect(container.querySelector("table")).toBeNull();
    await act(() => worker.answer(0));
    await waitFor(() => expect(container.querySelector("td")?.textContent).toBe("Elm"));
    const table = onlyTable(container, "Elm");
    expect(table.querySelector("td + td")?.textContent).toContain("CORE-1");
    onlyFrame(container, table);
  } finally {
    cleanup();
    restoreParseWorker();
  }
});

test("frames a table attached after the first batch of a sliced paint", () => {
  const fixture = stored("table-five");
  const { content } = fixture.latest;
  if (!Array.isArray(content)) throw new Error("The table-five fixture has no content array.");
  const paragraphs = Array.from({ length: ATTACH_BATCH + 1 }, (_, index) => ({
    content: [{ text: `Paragraph ${index + 1}.`, type: "text" }],
    type: "paragraph",
  }));
  let finished = false;
  const clock = stepPageTasks();
  try {
    const { container } = renderWithQueries(
      <MarkdownBody
        markdown={fixture.markdown}
        onCurrentRendered={() => {
          finished = true;
        }}
        taskComments={WHOLE_TEXT}
        tree={{ ...fixture.latest, content: [...paragraphs, ...content] }}
      />
    );
    const paragraphsInBody = () => container.querySelectorAll(".dispatch-markdown > p");
    clock.stepUntil(() => paragraphsInBody().length > 0);
    expect(paragraphsInBody()[0].textContent).toBe("Paragraph 1.");
    expect(container.querySelector("table")).toBeNull();
    expect(finished).toBe(false);
    clock.stepUntil(() => finished);
    expect(paragraphsInBody()).toHaveLength(ATTACH_BATCH + 1);
    onlyFrame(container, onlyTable(container, "Fern"));
  } finally {
    cleanup();
    clock.restore();
  }
});

test.each([
  [
    "an inline MarkdownBody",
    <MarkdownBody key="inline" markdown={SMALL_TABLE} taskComments={WHOLE_TEXT} variant="inline" />,
  ],
  [
    "a MarkdownPreview",
    <MarkdownPreview key="preview" lines={3} markdown={SMALL_TABLE} taskComments={WHOLE_TEXT} />,
  ],
] as const)("%s keeps the table words visible without a frame", (_surface, content) => {
  const { container } = renderWithQueries(content);
  expect(within(container).getByText("Item State Alder Ready")).toBeVisible();
  expect(container.querySelector(FRAME)).toBeNull();
  expect(container.querySelector("table")).toBeNull();
});

test("a 51-row post table opens at 50 rows and turns the page without building a model", async () => {
  const fixture = stored("table-fifty-one");
  const before = markdownTableModelsBuilt();
  const reader = userEvent.setup();
  const { container } = renderWithQueries(
    <MarkdownBody markdown={fixture.markdown} taskComments={WHOLE_TEXT} tree={fixture.latest} />
  );
  const table = onlyTable(container, "Early");
  expect(table.querySelectorAll("td:first-child")).toHaveLength(51);
  const frame = onlyFrame(container, table);
  expect(frame.hasAttribute("data-markdown-table-first-page")).toBe(true);
  const controls = within(frame);
  await controls.findByText("Page 1 of 2");
  expect(controls.getByText("Rows 1–50 of 51")).toBeVisible();
  expect(markdownTableModelsBuilt() - before).toBe(0);

  await reader.click(controls.getByRole("button", { name: /Next/ }));
  await controls.findByText("Page 2 of 2");
  const shown = () => frame.querySelectorAll("[data-markdown-table-projected]:not([hidden]) tr");
  expect(shown()).toHaveLength(1);
  expect(shown()[0].querySelector("td")?.textContent).toBe("Last");
  expect(markdownTableModelsBuilt() - before).toBe(0);

  await pick(reader, "Rows per page", "All rows");
  await controls.findByText("All 51 rows");
  expect(shown()).toHaveLength(51);
  expect(shown()[50].querySelector("td")?.textContent).toBe("Last");
  expect(markdownTableModelsBuilt() - before).toBe(0);

  await pick(reader, "Rows per page", "50 per page");
  await controls.findByText("Page 1 of 2");
  expect(shown()).toHaveLength(0);
  expect(frame.hasAttribute("data-markdown-table-first-page")).toBe(true);
  expect(markdownTableModelsBuilt() - before).toBe(0);
});

test("an agent post table keeps reader-local timestamps after sorting and paging", async () => {
  const zone = process.env.TZ;
  process.env.TZ = "America/New_York";
  const utc = "2026-03-08 06:30:00 UTC";
  const instant = "2026-03-08T01:30:00-05:00";
  const mention = `[${instant}](dispatch-time:${instant})`;
  const local = "3/8/2026, 1:30:00 AM EST";
  const markdown = [
    "| Item | Starts | Date mention |",
    "| --- | --- | --- |",
    `| Zulu | ${utc} | ${mention} |`,
    ...Array.from({ length: 49 }, (_, index) => `| Item ${index + 1} | Later | |`),
    `| Alder | ${utc} | ${mention} |`,
  ].join("\n");
  try {
    const before = markdownTableModelsBuilt();
    const reader = userEvent.setup();
    const { container } = renderWithQueries(
      <PostBody
        deleted={null}
        markdown={markdown}
        resolveReferences={false}
        source={{
          authorKind: "session",
          document: null,
          id: "schedule",
          issue: undefined,
          kind: "message",
        }}
        taskComments={WHOLE_TEXT}
      />
    );
    const table = onlyTable(container, "Zulu");
    const frame = onlyFrame(container, table);
    const controls = within(frame);
    await controls.findByText("Page 1 of 2");
    expect(markdownTableModelsBuilt() - before).toBe(0);
    const timestamps = (item: Element | null) =>
      Array.from(
        item?.parentElement?.querySelectorAll("td + td") ?? [],
        (cell) => cell.textContent
      );
    const initial = timestamps(table.querySelector("td"));
    expect(initial.map((text) => text?.replace(/\s+/gu, " "))).toEqual([local, local]);
    expect(initial).not.toContain(utc);

    const projected = frame.querySelector<HTMLElement>("[data-markdown-table-projected]");
    if (projected === null) throw new Error("The table has no projected rows.");
    await reader.click(controls.getByRole("button", { name: "Sort by Item" }));
    const sorted = await within(projected).findByRole("cell", { name: "Alder" });
    const sortedTimes = timestamps(sorted);
    await reader.click(controls.getByRole("button", { name: /Next/ }));
    await controls.findByText("Page 2 of 2");
    const paged = await within(projected).findByRole("cell", { name: "Zulu" });
    expect({ sorted: sortedTimes, paged: timestamps(paged) }).toEqual({
      sorted: initial,
      paged: initial,
    });
    const [prose, date] = paged.parentElement?.querySelectorAll("td time") ?? [];
    expect(prose).toHaveAttribute("data-agent-timestamp", utc);
    expect(prose).toHaveAttribute("datetime", "2026-03-08T06:30:00Z");
    expect(date).toHaveAttribute("data-dispatch-time", instant);
    expect(date).toHaveAttribute("datetime", instant);
  } finally {
    if (zone === undefined) delete process.env.TZ;
    else process.env.TZ = zone;
  }
});

test("a retained post table updates its resting count after a row is added", async () => {
  const { container, rerender } = renderWithQueries(
    <MarkdownBody markdown={SMALL_TABLE} preservePaintedNodes taskComments={WHOLE_TEXT} />
  );
  const table = onlyTable(container, "Alder");
  const frame = onlyFrame(container, table);
  expect(within(frame).getByText("1 row")).toBeVisible();

  rerender(
    <MarkdownBody
      markdown={`${SMALL_TABLE}\n| Birch | Held |`}
      preservePaintedNodes
      taskComments={WHOLE_TEXT}
    />
  );
  await within(frame).findByText("2 rows");
  expect(onlyTable(container, "Alder")).toBe(table);
  expect(within(frame).getByText("Birch")).toBeVisible();
});

test("sorting an ask activity table keeps the question and answer independent", async () => {
  const at = new Date(0).toISOString();
  const event: Extract<DispatchEvent, { type: "ask.answered" }> = {
    actor: { id: "alice", kind: "user" },
    created_at: at,
    id: 3,
    issue_key: "CORE-1",
    notify: true,
    payload: {
      anchor: null,
      answer: {
        at,
        selected: [],
        text: "| Answer | Note |\n| --- | --- |\n| Delta | One |\n| Charlie | Two |",
        user: "alice",
      },
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: { id: "alice", kind: "user" },
      block_id: null,
      created_at: at,
      edited_at: null,
      id: "table-ask",
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [],
      question:
        "| Question | Note | Rank |\n| --- | --- | --- |\n| Birch | One | 1 |\n| Alder | Two | 2 |",
      state: "answered",
      urgency: "med",
    },
    seq: 3,
    type: "ask.answered",
  };
  const reader = userEvent.setup();
  const { container } = renderWithQueries(
    <MarkdownTableViewsProvider>
      <EventBody event={event} />
    </MarkdownTableViewsProvider>
  );
  const controls = within(container);
  const question = await controls.findByRole("button", { name: "Sort by Question" });
  const answer = await controls.findByRole("button", { name: "Sort by Answer" });
  const rank = controls.getByRole("button", { name: "Sort by Rank" });
  const order = (sort: HTMLElement) => {
    const table = sort.closest("table");
    const body =
      table?.querySelector("[data-markdown-table-projected]:not([hidden])") ??
      table?.querySelector("[data-markdown-table-content]");
    return Array.from(
      body?.querySelectorAll("tr > td:first-child") ?? [],
      (cell) => cell.textContent
    );
  };

  expect(order(question)).toEqual(["Birch", "Alder"]);
  expect(order(answer)).toEqual(["Delta", "Charlie"]);

  await reader.click(question);
  await waitFor(() => expect(order(question)).toEqual(["Alder", "Birch"]));
  expect(order(answer)).toEqual(["Delta", "Charlie"]);

  await reader.click(answer);
  await waitFor(() => expect(order(answer)).toEqual(["Charlie", "Delta"]));
  expect(order(question)).toEqual(["Alder", "Birch"]);

  await reader.click(rank);
  await waitFor(() => expect(rank.closest("th")?.getAttribute("aria-sort")).toBe("ascending"));
  expect(order(question)).toEqual(["Birch", "Alder"]);
  expect(order(answer)).toEqual(["Charlie", "Delta"]);
});
