import { afterEach, beforeAll, expect, test } from "bun:test";
import { cleanup, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement } from "react";
import { renderWithQueries } from "../__tests__/query-provider";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { PostBody } from "../features/refs/PostBody";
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
