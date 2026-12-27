import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { graphNode } from "../../__tests__/graph-fixture";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import type { GraphEdge } from "../../api/types";
import { showMoreName } from "../issue-page/show-more-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  CITATION,
  COUNT_KEY,
  closeList,
  comments,
  control,
  controlOf,
  FORMS,
  notesBlock,
  openList,
  rows,
  rowWords,
  stubReads,
} from "./referenced-by-list-fixture";
import type { ReferencedByCount as Count } from "./referenced-by-pages";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(closeList);

const ORDER = "dispatch://CORE-71/artifact/order-md";
const ORDER_PAGE = "/issues/CORE-71/artifacts/order-md";

function orderBlock(block: string, minute: number, seq: number | null = null): GraphEdge {
  return {
    created_at: `2026-11-30T10:${minute}:00Z`,
    direction: "in",
    excerpt: { block_id: block, text: `Block ${block} of the order cites the issue.` },
    kind: "mentions",
    node: graphNode({
      block_id: block,
      document: ORDER,
      id: `CORE-71/order-md#${block}`,
      issue_key: "CORE-71",
      kind: "block",
      project: "CORE",
      ref: `${ORDER}#b-${block}`,
    }),
    source_seq: seq,
  };
}

const ORDER_ROWS = [orderBlock("b1", 23), orderBlock("b2", 22), orderBlock("b1", 21)];
const ORDER_DRAWN = [
  "2026-11-30T10:23:00Z #b-b1",
  "2026-11-30T10:22:00Z #b-b2",
  "2026-11-30T10:21:00Z #b-b1",
];
const ACROSS = [
  ...comments(1, 18).map((edge) => ({ ...edge, created_at: "2026-11-30T10:30:00Z" })),
  ...ORDER_ROWS,
  ...comments(19, 42),
];

const orderRows = () =>
  rows().flatMap((row) => {
    const href = row.querySelector("a[href]")?.getAttribute("href");
    if (href?.startsWith(ORDER_PAGE) !== true) return [];
    const at = row.querySelector("time")?.getAttribute("datetime");
    return [`${at} ${href.slice(ORDER_PAGE.length)}`];
  });

for (const form of FORMS) {
  test(`${form.name}: two rows of one block at two times, another block's row between them, on one page draw in time order, as many as the count names`, async () => {
    const reads = stubReads(ORDER_ROWS);
    const { client } = openList(form, reads);

    await waitFor(() => expect(rows().length).toBeGreaterThan(0));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(orderRows()).toEqual(ORDER_DRAWN);
    expect(rows()).toHaveLength(3);
    if (form.page) expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(3);
    expect(control(form)).toBeNull();
  });
}

for (const form of FORMS) {
  test(`${form.name}: a block's earlier row that the next page holds draws under its later row and another block's row, and the count names the rows drawn and left`, async () => {
    const user = userEvent.setup();
    const reads = stubReads(ACROSS);
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    expect(orderRows()).toEqual(ORDER_DRAWN.slice(0, 2));
    if (form.page) await waitFor(() => expect(controlOf(form).textContent).toBe(showMoreName(25)));

    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    await waitFor(() => expect(rows().length).toBeGreaterThan(20));
    expect(orderRows()).toEqual(ORDER_DRAWN);
    expect(rows()).toHaveLength(40);
    await waitFor(() =>
      expect(controlOf(form).textContent).toBe(form.page ? showMoreName(5) : "Show more")
    );
  });
}

for (const form of FORMS) {
  test(`${form.name}: a row that a new link moves onto the next page draws once, a block's two rows draw on each side of it, and a refresh keeps them in order`, async () => {
    const user = userEvent.setup();
    const reads = stubReads(ACROSS);
    const { client } = openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));

    reads.rows = [{ ...notesBlock("b0"), created_at: "2026-11-30T10:31:00Z" }, ...ACROSS];
    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    await waitFor(() => expect(rows().length).toBeGreaterThan(20));
    expect(orderRows()).toEqual(ORDER_DRAWN);
    expect(rows()).toHaveLength(39);

    act(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(rowWords()[0]).toBe("Block b0");
    expect(orderRows()).toEqual(ORDER_DRAWN);
    expect(rows()).toHaveLength(40);
    if (form.page) {
      await waitFor(() => expect(controlOf(form).textContent).toBe(showMoreName(6)));
    }
  });
}

for (const form of FORMS) {
  test(`${form.name}: two rows of one block at one time that their seq tells apart both draw`, async () => {
    const reads = stubReads([orderBlock("b1", 23, 7), orderBlock("b1", 23), orderBlock("b2", 22)]);
    const { client } = openList(form, reads);

    await waitFor(() => expect(rows().length).toBeGreaterThan(0));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(orderRows()).toEqual([
      "2026-11-30T10:23:00Z #b-b1",
      "2026-11-30T10:23:00Z #b-b1",
      "2026-11-30T10:22:00Z #b-b2",
    ]);
  });
}
