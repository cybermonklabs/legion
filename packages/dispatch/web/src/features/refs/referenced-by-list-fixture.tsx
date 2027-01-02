import { type Mock, spyOn } from "bun:test";
import type { DispatchEvent, GraphEdge } from "@legion/contracts";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { graphNode, referencedByPageAt } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import { trackQueryFetches } from "../../api/query-refresh";
import { LIST_MORE_WORDS } from "../issue-page/details-leaves";
import { SHOW_MORE } from "../issue-page/show-more-fixture";
import { IssueReferencedBy } from "./IssueReferencedBy";
import {
  type ReferencedByCount as Count,
  type ReferencedByPage as Page,
  type ReferencedByWindow,
  referencedByWindow,
  useReferencedByMargin,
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

export type Tagged<T> = T & { readonly fixtureRead: number };

export function fixtureReadOf(answer: unknown): number | undefined {
  if (typeof answer !== "object" || answer === null || !("fixtureRead" in answer)) return undefined;
  return typeof answer.fixtureRead === "number" ? answer.fixtureRead : undefined;
}

export interface HeldPageRead {
  readonly kind: "page";
  readonly offset: number;
  readonly seq: number;
  answer(page?: Page): void;
  fail(reason?: unknown): void;
}

export interface HeldCountRead {
  readonly kind: "count";
  readonly offset: undefined;
  readonly seq: number;
  answer(count?: Count): void;
  fail(reason?: unknown): void;
}

export type HeldRead = HeldCountRead | HeldPageRead;

export interface SentRead {
  readonly kind: HeldRead["kind"];
  readonly offset: number | undefined;
  readonly seq: number;
  readonly outcome: "aborted" | "answered" | "failed" | "pending";
}

export interface Reads {
  readonly count: Mock<typeof api.getReferencedByCount>;
  readonly page: Mock<typeof api.getReferencedByPage>;
  rows: readonly GraphEdge[];
  hold(offset: number): Held<Page>;
  holdCount(): Held<Count>;
  held(): readonly HeldRead[];
  offsets(): readonly (number | undefined)[];
  restore(): void;
  sent(): readonly SentRead[];
}

function signalOf(args: readonly unknown[]): AbortSignal | undefined {
  for (const arg of args) {
    if (typeof arg === "object" && arg !== null && "signal" in arg) {
      const { signal } = arg;
      if (signal instanceof AbortSignal) return signal;
    }
  }
  return undefined;
}

export function stubReads(
  rows: readonly GraphEdge[] = LIST,
  options?: { readonly every?: boolean }
): Reads {
  const heldPages = new Map<number, Held<Page>>();
  let heldCount: Held<Count> | undefined;
  const sent: SentRead[] = [];
  const pending: HeldRead[] = [];
  const holdRead = <T,>(
    kind: HeldRead["kind"],
    offset: number | undefined,
    args: readonly unknown[],
    answerOf: (value: T | undefined) => T,
    hand: (read: { seq: number; answer(value?: T): void; fail(reason?: unknown): void }) => HeldRead
  ) => {
    const seq = sent.length + 1;
    const held = Promise.withResolvers<Tagged<T>>();
    sent.push({ kind, offset, outcome: "pending", seq });
    const settle = (outcome: SentRead["outcome"]) => {
      const at = pending.findIndex((read) => read.seq === seq);
      if (at === -1) return false;
      pending.splice(at, 1);
      sent[seq - 1] = { kind, offset, outcome, seq };
      return true;
    };
    pending.push(
      hand({
        answer: (value) => {
          if (settle("answered")) held.resolve({ ...answerOf(value), fixtureRead: seq });
        },
        fail: (reason = new Error(`the ${kind} read failed`)) => {
          if (settle("failed")) held.reject(reason);
        },
        seq,
      })
    );
    const signal = signalOf(args);
    const abort = () => {
      if (settle("aborted")) held.reject(new DOMException("The read was aborted.", "AbortError"));
    };
    if (signal?.aborted === true) abort();
    else signal?.addEventListener("abort", abort, { once: true });
    return held.promise;
  };
  const reads: Reads = {
    count: spyOn(api, "getReferencedByCount").mockImplementation((...args: unknown[]) => {
      if (options?.every === true) {
        return holdRead<Count>(
          "count",
          undefined,
          args,
          (count) => count ?? { count: reads.rows.length },
          (read) => ({ ...read, kind: "count", offset: undefined })
        );
      }
      const held = heldCount;
      heldCount = undefined;
      return held?.promise ?? Promise.resolve({ count: reads.rows.length });
    }),
    held: () => [...pending],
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
    page: spyOn(api, "getReferencedByPage").mockImplementation((query, ...args: unknown[]) => {
      const offset = query.offset ?? 0;
      if (options?.every === true) {
        return holdRead<Page>(
          "page",
          offset,
          args,
          (page) => page ?? referencedByPageAt(ISSUE, reads.rows, offset),
          (read) => ({ ...read, kind: "page", offset })
        );
      }
      const held = heldPages.get(offset);
      heldPages.delete(offset);
      return held?.promise ?? Promise.resolve(referencedByPageAt(ISSUE, reads.rows, offset));
    }),
    restore: () => {
      reads.page.mockRestore();
      reads.count.mockRestore();
    },
    rows,
    sent: () => [...sent],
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

const marginWindows = new WeakMap<Element, ReferencedByWindow>();

export function marginWindow(): number | undefined {
  const margin = document.querySelector("[data-margin-window]");
  return margin === null ? undefined : marginWindows.get(margin)?.rows;
}

function Panel({ form, open }: { form: Form; open: boolean }): ReactNode {
  const [pages] = useState(() => ({ window: referencedByWindow(), words: LIST_MORE_WORDS }));
  const retried = useRef(false);
  const list = !open ? null : form.page ? (
    <IssueReferencedBy
      pages={pages}
      reference={REFERENCE}
      retried={retried}
      toggle={{ id: "referenced-by" }}
    />
  ) : (
    <IssueReferencedBy reference={REFERENCE} toggle={{ id: "referenced-by" }} />
  );
  return (
    <>
      <span
        data-margin-window=""
        hidden
        ref={(span) => void (span !== null && marginWindows.set(span, pages.window))}
      />
      {list}
    </>
  );
}

function ListedCount({ surface }: { surface: Form["surface"] }): ReactNode {
  return <p data-listed-count="">{useReferencedByMargin(REFERENCE, surface)}</p>;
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

export interface OpenedList {
  readonly client: QueryClient;
  close(): void;
  mount(): void;
  open(): void;
  remount(): void;
  unmount(): void;
}

export function openList(
  form: Form,
  reads: Reads,
  client = newClient(),
  options?: { readonly dialog?: boolean; readonly main?: boolean; readonly margin?: boolean }
): OpenedList {
  const dialog = options?.dialog ?? false;
  let mounts = 0;
  let margins = 0;
  let mounted = true;
  const tree = (open: boolean) => {
    const panel = <Panel form={form} key={mounts} open={open} />;
    return (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          {mounted && options?.margin === true ? (
            <ListedCount key={`margin-${margins}`} surface={form.surface} />
          ) : null}
          {!mounted ? null : dialog ? (
            <Dialog open={open} restoreFocusTo={() => false}>
              <DialogPopup aria-label="Details" initialFocus={false} keepMounted>
                {panel}
              </DialogPopup>
            </Dialog>
          ) : options?.main === true ? (
            <main>{panel}</main>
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
    mount: () => {
      mounts += 1;
      margins += 1;
      mounted = true;
      view.rerender(tree(false));
    },
    open: () => view.rerender(tree(true)),
    remount: () => {
      mounts += 1;
      view.rerender(tree(true));
    },
    unmount: () => {
      mounted = false;
      view.rerender(tree(false));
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

export const countKey = (form: Form) => ["referenced-by-count", REFERENCE, form.surface];

export const COUNT_KEY = countKey(DETAILS);

export const pagesKey = (form: Form) => ["referenced-by", REFERENCE, form.surface];

export const ACCESS_CHANGE = {
  actor: { id: "alice", kind: "user" },
  created_at: CREATED_AT,
  id: 14,
  notify: false,
  payload: {},
  type: "access_group.changed",
} as unknown as DispatchEvent;

export const PROJECT_ACCESS_CHANGE = {
  ...ACCESS_CHANGE,
  id: 15,
  payload: { project: "CORE" },
  project: "CORE",
  type: "project.access_changed",
} as unknown as DispatchEvent;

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
