import { readFile } from "node:fs/promises";
import { isDeepStrictEqual } from "node:util";
import { gunzipSync, gzipSync } from "node:zlib";
import type { ListIssuesV2Page } from "../../api/client";
import type { DispatchEvent } from "../../api/types";
import type { ListAddress } from "./list-declaration";
import type { ListIssue } from "./list-order";

export type ListCaptureIssueState = Pick<
  ListIssue,
  "key" | "status" | "labels" | "assignee" | "priority" | "resolved_priority" | "parent"
>;

export interface ListRefreshCapture<Page = ListIssuesV2Page> {
  readonly id: string;
  readonly address: ListAddress;
  readonly pages: readonly Page[];
  readonly after: readonly Page[];
  readonly event: DispatchEvent;
  readonly expectedOffsets: readonly number[];
  readonly pins: readonly string[];
  readonly login: string;
  readonly command: string;
  /** Raw seed reads and events for the status change that unlinks a child from its parent. */
  readonly sourceWrite?: {
    readonly method: "POST";
    readonly path: string;
    readonly input: { readonly status: "done"; readonly unlink_children: true };
    readonly parentBefore: ListCaptureIssueState;
    readonly childBefore: ListCaptureIssueState;
    readonly labelL: string;
    readonly labelZ: string;
    readonly events: readonly DispatchEvent[];
  };
  /** This event was read from a pre-envelope server, not edited into an older shape. */
  readonly retained?: true;
}

export interface RetainedListEventCapture {
  readonly source: "dispatch-real-harness";
  readonly serverCommit: string;
  readonly capturedAt: string;
  readonly command: string;
  readonly event: DispatchEvent;
}

export interface ListModelCapture<Page = ListIssuesV2Page, Row = ListIssue> {
  readonly source: "dispatch-real-harness";
  readonly serverCommit: string;
  readonly capturedAt: string;
  readonly commands: readonly string[];
  readonly login: string;
  readonly retained: RetainedListEventCapture;
  readonly pins: readonly string[];
  readonly reference: readonly Row[];
  readonly orders: readonly { readonly address: ListAddress; readonly answer: Page }[];
  readonly filters: readonly {
    readonly name: string;
    readonly address: ListAddress;
    readonly answer: Page;
  }[];
  readonly refresh: readonly ListRefreshCapture<Page>[];
}

/** A page as the committed file holds it: each item is an index into the capture's `issues`. */
type PackedListPage = Omit<ListIssuesV2Page, "items"> & {
  readonly items: readonly number[] | null;
};

/** The committed file's capture: the capture with one member more, `issues`, each distinct issue
 *  object once in the order it first appears, and the reference and every page's items as
 *  indices into it. Every other member, events and `sourceWrite` included, is as captured. */
type PackedListModelCapture = ListModelCapture<PackedListPage, number> & {
  readonly issues: readonly ListIssue[];
};

/** What `e2e/capture-list-model.ts` writes to `testdata/list-model.json.gz`: the capture
 *  packed, as compact JSON, gzipped at level 9, so one capture always gives the same bytes. Two
 *  issue objects are one entry of `issues` when their JSON texts are equal: the pages of one
 *  capture hold the same issues many times over. */
export function packListCapture(capture: ListModelCapture): Uint8Array {
  const issues: ListIssue[] = [];
  const indices = new Map<string, number>();
  const index = (issue: ListIssue): number => {
    const text = JSON.stringify(issue);
    let at = indices.get(text);
    if (at === undefined) {
      at = issues.push(issue) - 1;
      indices.set(text, at);
    }
    return at;
  };
  const page = (answer: ListIssuesV2Page): PackedListPage => ({
    ...answer,
    items: answer.items === null ? null : answer.items.map(index),
  });
  // Read in the capture's own member order, so `issues` is in the order of the capture's text.
  const reference = capture.reference.map(index);
  const orders = capture.orders.map((row) => ({ ...row, answer: page(row.answer) }));
  const filters = capture.filters.map((row) => ({ ...row, answer: page(row.answer) }));
  const refresh = capture.refresh.map((row) => ({
    ...row,
    pages: row.pages.map(page),
    after: row.after.map(page),
  }));
  const packed: PackedListModelCapture = {
    ...capture,
    reference,
    orders,
    filters,
    refresh,
    issues,
  };
  return gzipSync(JSON.stringify(packed), { level: 9 });
}

/** `packListCapture` undone: each index replaced by its issue. An index that names no entry of
 *  `issues` is refused with the place that holds it. */
function expandListCapture(packed: PackedListModelCapture): ListModelCapture {
  const { issues, ...capture } = packed;
  const rows = (indices: readonly number[], where: string): ListIssue[] =>
    indices.map((index, at) => {
      const row = Number.isInteger(index) ? issues[index] : undefined;
      if (row === undefined) {
        throw new Error(
          `testdata/list-model.json.gz: ${where}[${at}] is ${JSON.stringify(index)}, which names none of its ${issues.length} issues`
        );
      }
      return row;
    });
  const page = (answer: PackedListPage, where: string): ListIssuesV2Page => ({
    ...answer,
    items: answer.items === null ? null : rows(answer.items, `${where}.items`),
  });
  return {
    ...capture,
    reference: rows(capture.reference, "reference"),
    orders: capture.orders.map((row, at) => ({
      ...row,
      answer: page(row.answer, `orders[${at}].answer`),
    })),
    filters: capture.filters.map((row, at) => ({
      ...row,
      answer: page(row.answer, `filters[${at}].answer`),
    })),
    refresh: capture.refresh.map((row, at) => ({
      ...row,
      pages: row.pages.map((answer, n) => page(answer, `refresh[${at}].pages[${n}]`)),
      after: row.after.map((answer, n) => page(answer, `refresh[${at}].after[${n}]`)),
    })),
  };
}

let captured: Promise<ListModelCapture> | undefined;

/** The immutable, committed capture is read once per test process, not once per table row. */
export function readListCapture(): Promise<ListModelCapture> {
  captured ??= loadListCapture();
  return captured;
}

/** No checked-in dummy answer and no skip when the integration capture is absent: these rows
 *  pass only on what `e2e/capture-list-model.ts` read from a real server seeded by
 *  `e2e/issues-list-seed.ts`. */
async function loadListCapture(): Promise<ListModelCapture> {
  let bytes: Uint8Array;
  try {
    bytes = await readFile(new URL("./testdata/list-model.json.gz", import.meta.url));
  } catch (cause) {
    throw new Error(
      "Real Issues-list capture is required at features/issues-list/testdata/list-model.json.gz: from packages/dispatch, on a fresh local harness, run `bun e2e/capture-list-model.ts --server-commit <sha>` (after its `--capture-retained` run on a base server), then commit what it writes with these tests.",
      { cause }
    );
  }
  const packed = JSON.parse(gunzipSync(bytes).toString("utf8")) as PackedListModelCapture;
  if (
    packed.source !== "dispatch-real-harness" ||
    !/^[0-9a-f]{12,40}$/.test(packed.serverCommit) ||
    packed.commands.length === 0
  ) {
    throw new Error(
      "Issues-list fixtures must identify their real harness source, server commit and capture commands"
    );
  }
  const capture = expandListCapture(packed);
  const retained = JSON.parse(
    await readFile(new URL("./testdata/retained-event.json", import.meta.url), "utf8")
  ) as RetainedListEventCapture;
  if (
    retained.source !== "dispatch-real-harness" ||
    !/^[0-9a-f]{12,40}$/.test(retained.serverCommit) ||
    Object.hasOwn(retained.event, "issue_list") ||
    !isDeepStrictEqual(retained, capture.retained)
  ) {
    throw new Error("The retained fixture must be the real, unchanged base-server event capture");
  }
  return capture;
}
