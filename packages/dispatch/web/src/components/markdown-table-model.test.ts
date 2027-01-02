import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement } from "react";
import { renderWithQueries } from "../__tests__/query-provider";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { PostBody } from "../features/refs/PostBody";
import { loadMarkdownTableFrames } from "../features/refs/post-table-frames";
import { WHOLE_TEXT } from "../features/refs/task-comments";
import { markdownTableModelsBuilt } from "./markdown-table-model";
import { MarkdownTableViewsProvider } from "./markdown-table-state";

const MANY_TABLES = Array.from(
  { length: 20 },
  (_, index) =>
    `| Item | State |\n| --- | --- |\n| Zinnia ${index + 1} | Held |\n| Alder ${index + 1} | Ready |`
).join("\n\n");

function drawPostTables() {
  return renderWithQueries(
    createElement(
      MarkdownTableViewsProvider,
      null,
      createElement(PostBody, {
        deleted: null,
        markdown: MANY_TABLES,
        surface: "conversation-message",
        taskComments: WHOLE_TEXT,
        wholeText: true,
      })
    )
  );
}

async function readFrames(container: HTMLElement): Promise<readonly HTMLElement[]> {
  expect(await within(container).findAllByRole("table")).toHaveLength(20);
  const frames = Array.from(container.querySelectorAll<HTMLElement>("[data-markdown-table-frame]"));
  expect(frames).toHaveLength(20);
  for (const frame of frames) {
    expect(frame.querySelectorAll("table")).toHaveLength(1);
    within(frame).getByRole("button", { name: "Search and filter" });
  }
  return frames;
}

beforeAll(warmMarkdownRenderer);
afterEach(cleanup);

test("the first draw of twenty post table frames builds zero models", async () => {
  const before = markdownTableModelsBuilt();
  const { container } = drawPostTables();
  await readFrames(container);
  expect(markdownTableModelsBuilt() - before).toBe(0);
});

test("one sort press in a post with twenty table frames builds exactly one model", async () => {
  const reader = userEvent.setup();
  const { container } = drawPostTables();
  const [first] = await readFrames(container);
  expect(first.querySelector("td")?.textContent).toBe("Zinnia 1");
  const sort = await within(first).findByRole("button", { name: "Sort by Item" });
  const before = markdownTableModelsBuilt();

  await reader.click(sort);

  await waitFor(() => {
    expect(first.querySelector("th[aria-sort]")?.getAttribute("aria-sort")).toBe("ascending");
    const shown = first.querySelectorAll("[data-markdown-table-projected] td:first-child");
    expect(Array.from(shown, (cell) => cell.textContent)).toEqual(["Alder 1", "Zinnia 1"]);
  });
  expect(markdownTableModelsBuilt() - before).toBe(1);
});

test("resizing a column in a post changes its width and builds no model", async () => {
  await loadMarkdownTableFrames();
  const { container } = drawPostTables();
  const [first] = await readFrames(container);
  const [item, state] = first.querySelectorAll("th");
  item.getBoundingClientRect = () => new DOMRect(0, 0, 144, 24);
  state.getBoundingClientRect = () => new DOMRect(144, 0, 96, 24);
  const edge = item.querySelector("[data-markdown-table-resize]");
  expect(edge).not.toBeNull();
  const before = markdownTableModelsBuilt();
  const pointer = { bubbles: true, cancelable: true, pointerId: 1, pointerType: "touch" };
  await act(async () => {
    edge?.dispatchEvent(new PointerEvent("pointerdown", { ...pointer, buttons: 1, clientX: 144 }));
    edge?.dispatchEvent(new PointerEvent("pointermove", { ...pointer, buttons: 1, clientX: 224 }));
    edge?.dispatchEvent(new PointerEvent("pointerup", { ...pointer, clientX: 224 }));
  });
  expect(Array.from(first.querySelectorAll("col"), (column) => column.style.width)).toEqual([
    "224px",
    "96px",
  ]);
  expect(markdownTableModelsBuilt() - before).toBe(0);
});

test("resizing from Columns on a post changes its width and builds no model", async () => {
  const reader = userEvent.setup();
  const { container } = drawPostTables();
  const [first] = await readFrames(container);
  const [item, state] = first.querySelectorAll("th");
  item.getBoundingClientRect = () => new DOMRect(0, 0, 144, 24);
  state.getBoundingClientRect = () => new DOMRect(144, 0, 96, 24);
  const before = markdownTableModelsBuilt();
  const columns = within(first).getByRole("button", { name: "Columns" });
  await reader.click(columns);
  const menu = await screen.findByRole("dialog", { name: "Columns" });
  await reader.click(within(menu).getByRole("button", { name: "Make Item wider" }));
  expect(Array.from(first.querySelectorAll("col"), (column) => column.style.width)).toEqual([
    "168px",
    "96px",
  ]);
  expect(markdownTableModelsBuilt() - before).toBe(0);
});
