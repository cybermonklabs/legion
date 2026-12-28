import { type Mock, spyOn } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { type ReactNode, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { graphNode, referencedByPageAt } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import { trackQueryFetches } from "../../api/query-refresh";
import type { DispatchEvent, GraphEdge } from "../../api/types";
import { useListPages } from "../issue-page/details-leaves";
import { SHOW_MORE } from "../issue-page/show-more-fixture";
import { ReferencedBy } from "./ReferencedBy";
import {
  type ReferencedByCount as Count,
  type ReferencedByPage as Page,
  useListedCount,
} from "./referenced-by-pages";

export const REFERENCE = "dispatch://CORE-1";
export const ISSUE = graphNode({
  id: "CORE-1",
  issue_key: "CORE-1",
  kind: "issue",
  project: "CORE",
  ref: REFERENCE,
});
export const CREATED_AT = "2026-11-30T10:00:00Z";

export function comment(n: number): GraphEdge {
  const id = `44444444-4444-4444-8444-${String(n).padStart(12, "0")}`;
  return {
    created_at: CREATED_AT,
    direction: "in",
    excerpt: { text: `Comment ${n} cites the issue.` },
    kind: "mentions",
    node: graphNode({
      id,
      issue_key: "CORE-2",
      kind: "comment",
      project: "CORE",
      ref: `dispatch://CORE-2/comment/${id}`,
    }),
    source_seq: n,
  };
}

const NOTES = "dispatch://CORE-3/artifact/notes-md";

export function notesBlock(block: string): GraphEdge {
  return {
    created_at: CREATED_AT,
    direction: "in",
    excerpt: { block_id: block, text: `Block ${block} of the notes cites the issue.` },
    kind: "mentions",
    node: graphNode({
      block_id: block,
      document: NOTES,
      id: `CORE-3/notes-md#${block}`,
      issue_key: "CORE-3",
      kind: "block",
      project: "CORE",
      ref: `${NOTES}#b-${block}`,
    }),
    source_seq: 100,
  };
}

export const comments = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, index) => comment(from + index));

export const LIST = comments(1, 45);

interface Held<T> {
  readonly promise: Promise<T>;
  readonly reject: (reason: unknown) => void;
  readonly resolve: (value: T) => void;
}

export interface Reads {
  readonly count: Mock<typeof api.getReferencedByCount>;
  readonly page: Mock<typeof api.getReferencedByPage>;
  rows: readonly GraphEdge[];
  hold(offset: number): Held<Page>;
  holdCount(): Held<Count>;
  offsets(): readonly (number | undefined)[];
  restore(): void;
}

export function stubReads(rows: readonly GraphEdge[] = LIST): Reads {
  const heldPages = new Map<number, Held<Page>>();
  let heldCount: Held<Count> | undefined;
  const reads: Reads = {
    count: spyOn(api, "getReferencedByCount").mockImplementation(() => {
      const held = heldCount;
      heldCount = undefined;
      return held?.promise ?? Promise.resolve({ count: reads.rows.length });
    }),
    hold: (offset) => {
      const held = Promise.withResolvers<Page>();
      heldPages.set(offset, held);
      return held;
    },
    holdCount: () => {
      heldCount = Promise.withResolvers<Count>();
      return heldCount;
    },
    offsets: () => reads.page.mock.calls.map(([query]) => query.offset),
    page: spyOn(api, "getReferencedByPage").mockImplementation((query) => {
      const offset = query.offset ?? 0;
      const held = heldPages.get(offset);
      heldPages.delete(offset);
      return held?.promise ?? Promise.resolve(referencedByPageAt(ISSUE, reads.rows, offset));
    }),
    restore: () => {
      reads.page.mockRestore();
      reads.count.mockRestore();
    },
    rows,
  };
  return reads;
}

export interface Form {
  readonly name: string;
  readonly page: boolean;
  readonly surface: "details" | "header";
}

export const DETAILS: Form = { name: "the new page's Details", page: true, surface: "details" };
export const HEADER: Form = { name: "today's header", page: false, surface: "header" };
export const FORMS = [DETAILS, HEADER] as const;

function Panel({ form, open }: { form: Form; open: boolean }): ReactNode {
  const pages = useListPages();
  const retried = useRef(false);
  if (!open) return null;
  return form.page ? (
    <ReferencedBy
      page
      pages={pages}
      reference={REFERENCE}
      retried={retried}
      toggle={{ id: "referenced-by" }}
    />
  ) : (
    <ReferencedBy reference={REFERENCE} toggle={{ id: "referenced-by" }} />
  );
}

function ListedCount(): ReactNode {
  return <p data-listed-count="">{useListedCount(REFERENCE)}</p>;
}

export const listedCount = () => document.querySelector("[data-listed-count]")?.textContent;

export function newClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  trackQueryFetches(client);
  return client;
}

let cleanup: (() => void) | undefined;

export function closeList(): void {
  cleanup?.();
  cleanup = undefined;
}

export function openList(
  form: Form,
  reads: Reads,
  client = newClient(),
  options?: { readonly dialog?: boolean; readonly margin?: boolean }
) {
  const dialog = options?.dialog ?? false;
  let mounts = 0;
  const tree = (open: boolean) => {
    const panel = <Panel form={form} key={mounts} open={open} />;
    return (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          {options?.margin === true ? <ListedCount /> : null}
          {dialog ? (
            <Dialog open={open} restoreFocusTo={() => false}>
              <DialogPopup aria-label="Details" initialFocus={false} keepMounted>
                {panel}
              </DialogPopup>
            </Dialog>
          ) : (
            panel
          )}
        </QueryClientProvider>
      </MemoryRouter>
    );
  };
  const view = render(tree(true));
  cleanup = () => {
    view.unmount();
    client.clear();
    reads.restore();
  };
  return {
    client,
    close: () => view.rerender(tree(false)),
    open: () => view.rerender(tree(true)),
    remount: () => {
      mounts += 1;
      view.rerender(tree(true));
    },
  };
}

export const panel = () => screen.getByRole("region", { name: "Referenced by" });
export const rows = () => [...panel().querySelectorAll<HTMLElement>(":scope > ul > li > ul > li")];
export const rowWords = () =>
  rows().map((row) => row.textContent?.match(/(Comment|Block) \S+/u)?.[0]);
export const control = (form: Form) =>
  within(panel()).queryByRole("button", {
    name: form.page ? SHOW_MORE : /^(Show more|Loading…)$/u,
  });
export function controlOf(form: Form): HTMLElement {
  const found = control(form);
  if (found === null) throw new Error(`${form.name} draws no Show more`);
  return found;
}

export const COUNT_KEY = ["referenced-by-count", REFERENCE, "details"];

export const pagesKey = (form: Form) => ["referenced-by", REFERENCE, form.surface];

export const CITATION = {
  actor: { id: "planner", kind: "session" },
  created_at: CREATED_AT,
  id: 12,
  issue_key: "CORE-2",
  notify: true,
  payload: { id: "message-2", references_changed: [{ id: "CORE-1", kind: "issue" }] },
  project: "CORE",
  seq: 4,
  type: "message.created",
} as unknown as DispatchEvent;
