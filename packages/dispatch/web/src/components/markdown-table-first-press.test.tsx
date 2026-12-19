import { afterAll, beforeAll, expect, test } from "bun:test";
import { act, render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import {
  loadedEngine,
  type MarkdownEngine,
  warmMarkdownRenderer,
} from "../features/refs/markdown-engine";
import { importMarkdownTableModelForTests, MarkdownTableFrames } from "./MarkdownTableFrame";
import { readMarkdownTable, readTableColumns } from "./markdown-table-cells";
import { domTableFrameHost, frameTableElement } from "./markdown-table-dom-host";
import type { MarkdownTableFrameHost } from "./markdown-table-frame-host";
import * as modelParts from "./markdown-table-model-parts";
import { EMPTY_TABLE_VIEW, updateTableView } from "./markdown-table-state";

/** The chunk of the part that builds a table's model, held until the row lets it in. The file
 *  holds that one row, so nothing draws the part, or loads its chunk, before it. */
const held = Promise.withResolvers<typeof modelParts>();

let engine: MarkdownEngine;

beforeAll(async () => {
  importMarkdownTableModelForTests(() => held.promise);
  await warmMarkdownRenderer();
  const ready = loadedEngine();
  if (ready === undefined) throw new Error("the Markdown engine did not load");
  engine = ready;
});

afterAll(() => importMarkdownTableModelForTests(null));

/** The first cell's text of each body row, in the order the rows stand, with whether each is
 *  hidden. */
function rowsShown(host: MarkdownTableFrameHost): string[] {
  return [...host.table.querySelectorAll("tbody[data-markdown-table-content] > tr")]
    .slice(1)
    .map(
      (row) =>
        `${row.querySelector("td")?.textContent}${(row as HTMLElement).hidden ? " (hidden)" : ""}`
    );
}

test("a press on a sort control and on Search and filter while the model's part loads acts once it is in", async () => {
  const user = userEvent.setup();
  const node = engine.parse(
    [
      "| Name | Count |",
      "| --- | --: |",
      "| cherry | 3 |",
      "| apple | 10 |",
      "| banana | 2 |",
    ].join("\n"),
    "space",
    "text"
  )?.firstChild;
  if (node === null || node === undefined) throw new Error("no table");
  const holder = document.createElement("div");
  holder.className = "dispatch-markdown";
  holder.append(
    engine.serializer.serializeFragment(node.type.schema.topNodeType.create(null, node).content, {
      document,
    })
  );
  document.body.append(holder);
  const table = holder.querySelector("table");
  if (table === null) throw new Error("the engine painted no table");
  const stateKey = `first-press-${crypto.randomUUID()}`;
  const host = domTableFrameHost(frameTableElement(table), {
    columns: readTableColumns(node),
    id: stateKey,
    ownsScrollStop: true,
    readTable: () => readMarkdownTable(node),
    revision: 0,
    stateKey,
  });
  const view = render(<MarkdownTableFrames hosts={[host]} />);
  try {
    const name = host.headers[0];
    if (name === undefined) throw new Error("no header");
    await user.click(within(name.controls).getByRole("button", { name: "Sort by Name" }));
    // The press is kept while the part is out: the header and the line say the sort.
    expect(name.cell).toHaveAttribute("aria-sort", "ascending");
    expect(
      within(host.bar).getByRole("button", { name: /^Sorted by Name, A to Z/ })
    ).toBeInTheDocument();
    expect(rowsShown(host)).toEqual(["cherry", "apple", "banana"]);
    await user.click(within(host.bar).getByRole("button", { name: "Search and filter" }));
    expect(host.bar.querySelector('[data-control="control-row"]')).toBeNull();

    await act(async () => {
      held.resolve(modelParts);
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      await promise;
    });
    expect(rowsShown(host)).toEqual(["apple", "banana", "cherry"]);
    expect(within(host.bar).getByRole("searchbox", { name: "Search this table" })).toHaveFocus();
  } finally {
    view.unmount();
    holder.remove();
    updateTableView(stateKey, () => EMPTY_TABLE_VIEW);
  }
});
