import { jest } from "bun:test";
import { type InfiniteData, InfiniteQueryObserver, QueryObserver } from "@tanstack/react-query";
import { removeReaderReads } from "../../api/query-client";
import { type ReferencedByDrawing, referencedByDrawing } from "./referenced-by-drawing";
import {
  countKey,
  type Form,
  LIST,
  newClient,
  pagesKey,
  REFERENCE,
  stubReads,
} from "./referenced-by-list-fixture";
import {
  type Driver,
  type DriverMaker,
  fail,
  type Observed,
  rowNumber,
  settled,
  turn,
  UNMOUNTED,
  wholeReadWatch,
} from "./referenced-by-model-fixture";
import {
  heldReferencedByRows,
  mountReferencedByMargin,
  REFERENCED_BY_PAGE_ROWS,
  type ReferencedByCount,
  type ReferencedByList,
  type ReferencedByPage,
  type ReferencedByRead,
  type ReferencedBySurface,
  referencedByCountQuery,
  referencedByPagesQuery,
  referencedByRead,
  referencedByView,
} from "./referenced-by-pages";

const CHECKED: Readonly<Record<string, readonly string[]>> = {
  drawing: ["empty", "footer", "loading", "rows", "unavailable"],
  more: ["disabled", "kind", "left"],
  retry: ["busy", "kind"],
  unavailable: ["retrying"],
};

function checked(drawing: ReferencedByDrawing): ReferencedByDrawing {
  const parts: readonly (readonly [string, object | undefined])[] = [
    ["drawing", drawing],
    [drawing.footer?.kind ?? "more", drawing.footer],
    ["unavailable", drawing.unavailable],
  ];
  for (const [part, value] of parts) {
    const unknown = Object.keys(value ?? {}).filter((key) => !CHECKED[part]?.includes(key));
    if (unknown.length > 0) {
      fail(
        "drawing",
        `referencedByDrawing returns ${part === "drawing" ? "" : `${part} `}fields the model does not check: ${unknown.join(", ")}`
      );
    }
  }
  return drawing;
}

interface Margin {
  drawn: number;
  readonly keep: (window: number) => void;
  readonly unmount: () => void;
}

interface OpenList {
  readonly list: ReferencedByList;
  readonly pages: InfiniteQueryObserver<
    ReferencedByPage,
    Error,
    InfiniteData<ReferencedByPage>,
    readonly ["referenced-by", string, ReferencedBySurface],
    number
  >;
  readonly stop: () => void;
}

class OwnerDriver implements Driver {
  readonly client = newClient();
  readonly reads = stubReads(LIST, { every: true });
  readonly #form: Form;
  readonly #watch = wholeReadWatch(this.client);
  #read: ReferencedByRead;
  #margin: Margin | undefined;
  #open: OpenList | undefined;

  constructor(form: Form) {
    this.#form = form;
    this.#read = referencedByRead(this.client, REFERENCE, form.surface);
    this.mount();
  }

  #pages(): InfiniteData<ReferencedByPage> | undefined {
    return this.client.getQueryData(pagesKey(this.#form));
  }

  #count(): ReferencedByCount | undefined {
    return this.client.getQueryData(countKey(this.#form));
  }

  #window(): number {
    if (this.#open !== undefined) return this.#open.list.state().window;
    if (this.#form.page) return this.#margin?.drawn ?? REFERENCED_BY_PAGE_ROWS;
    return REFERENCED_BY_PAGE_ROWS;
  }

  #drawing(open: OpenList): ReferencedByDrawing {
    return checked(
      referencedByDrawing({
        count: this.#count(),
        pages: this.#pages(),
        read: open.pages.getCurrentResult(),
        state: open.list.state(),
      })
    );
  }

  observe(): Observed {
    if (this.#margin === undefined) return UNMOUNTED;
    const listed = referencedByView(
      this.#read.state(),
      this.#pages(),
      this.#count(),
      this.#window()
    ).listed;
    const open = this.#open;
    if (open === undefined) {
      return { ...UNMOUNTED, listed, mounted: true, window: this.#window() };
    }
    const drawn = this.#drawing(open);
    const { footer, unavailable } = drawn;
    const retry =
      unavailable !== undefined
        ? { busy: unavailable.retrying }
        : footer?.kind === "retry"
          ? { busy: footer.busy }
          : undefined;
    return {
      empty: drawn.empty,
      failedAt:
        unavailable !== undefined ? "line" : footer?.kind === "retry" ? "footer" : undefined,
      listed,
      loading: drawn.loading,
      more: footer?.kind === "more" ? { disabled: footer.disabled, left: footer.left } : undefined,
      mounted: true,
      open: true,
      retries: (unavailable === undefined ? 0 : 1) + (footer?.kind === "retry" ? 1 : 0),
      retry,
      rows: (heldReferencedByRows(this.#pages()) ?? []).slice(0, drawn.rows).map(rowNumber),
      unavailable: unavailable !== undefined || footer?.kind === "retry",
      window: this.#window(),
    };
  }

  async run(change: () => void): Promise<void> {
    change();
    await settled(
      () => JSON.stringify([this.reads.sent(), this.observe(), this.#read.state()]),
      turn
    );
  }

  open(): void {
    const margin = this.#margin;
    if (margin === undefined || this.#open !== undefined) return;
    const pages = new InfiniteQueryObserver(
      this.client,
      referencedByPagesQuery(REFERENCE, this.#form.surface)
    );
    const stopPages = pages.subscribe(() => undefined);
    const list = this.#form.page
      ? this.#read.list(margin.drawn, margin.keep)
      : this.#read.list(REFERENCED_BY_PAGE_ROWS);
    const close = list.open();
    const stopCount = new QueryObserver(
      this.client,
      referencedByCountQuery(REFERENCE, this.#form.surface)
    ).subscribe(() => undefined);
    this.#open = {
      list,
      pages,
      stop: () => {
        stopCount();
        stopPages();
        close();
      },
    };
  }

  close(): void {
    this.#open?.stop();
    this.#open = undefined;
  }

  unmount(): void {
    this.close();
    this.#margin?.unmount();
    this.#margin = undefined;
  }

  mount(): void {
    if (this.#margin !== undefined) return;
    this.#read = referencedByRead(this.client, REFERENCE, this.#form.surface);
    const margin: Margin = {
      drawn: REFERENCED_BY_PAGE_ROWS,
      keep: (window) => {
        margin.drawn = Math.max(REFERENCED_BY_PAGE_ROWS, window);
      },
      unmount: mountReferencedByMargin(this.client, REFERENCE, this.#form.surface),
    };
    this.#margin = margin;
  }

  signOut(): void {
    removeReaderReads(this.client);
    this.unmount();
  }

  press(): void {
    const open = this.#open;
    if (open === undefined) return;
    const footer = this.#drawing(open).footer;
    if (footer?.kind !== "more" || footer.disabled) return;
    void open.list.press();
  }

  retry(): void {
    const open = this.#open;
    if (open === undefined) return;
    const { footer, unavailable } = this.#drawing(open);
    if (unavailable !== undefined) {
      if (!unavailable.retrying) void open.list.retry();
      return;
    }
    if (footer?.kind !== "retry" || footer.busy) return;
    void open.list.retry();
  }

  wholeReadTouched(): boolean {
    return this.#watch.touched();
  }

  async dispose(): Promise<void> {
    this.unmount();
    this.#watch.stop();
    this.client.clear();
    for (let round = 0; round < 3; round += 1) await turn();
    jest.clearAllTimers();
    this.reads.restore();
  }
}

export const OWNER: DriverMaker = {
  name: "the owner over a QueryClient",
  start: async (form) => {
    const driver = new OwnerDriver(form);
    await driver.run(() => driver.open());
    return driver;
  },
};
