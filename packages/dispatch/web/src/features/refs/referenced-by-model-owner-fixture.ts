import { jest } from "bun:test";
import { type InfiniteData, InfiniteQueryObserver, QueryObserver } from "@tanstack/react-query";

import { standsFailed } from "./reference-target";
import {
  type Form,
  LIST,
  newClient,
  pagesKey,
  REFERENCE,
  stubReads,
} from "./referenced-by-list-fixture";
import {
  countKey,
  type Driver,
  type DriverMaker,
  type Observed,
  rowNumber,
  settled,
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
  type ReferencedByView,
  referencedByCountQuery,
  referencedByPagesQuery,
  referencedByRead,
  referencedByView,
} from "./referenced-by-pages";

async function ownerTurn(): Promise<void> {
  for (let microtask = 0; microtask < 50; microtask += 1) await Promise.resolve();
  jest.advanceTimersByTime(1000);
  for (let microtask = 0; microtask < 50; microtask += 1) await Promise.resolve();
}

interface Control {
  window: number;
  busy: boolean;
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
  window: number;
  busy: boolean;
  readonly stop: () => void;
}

const CLOSED: Observed = {
  listed: undefined,
  more: undefined,
  mounted: false,
  open: false,
  pressing: false,
  retry: false,
  rows: [],
  unavailable: false,
  window: 0,
};

class OwnerDriver implements Driver {
  readonly client = newClient();
  readonly reads = stubReads(LIST, { every: true });
  readonly #form: Form;
  readonly #read: ReferencedByRead;
  readonly #watch = wholeReadWatch(this.client);
  #control: Control | undefined;
  #open: OpenList | undefined;

  constructor(form: Form) {
    this.#form = form;
    this.#read = referencedByRead(this.client, REFERENCE, form.surface);
    this.mount();
  }

  #pages(): InfiniteData<ReferencedByPage> | undefined {
    return this.client.getQueryData(pagesKey(this.#form));
  }

  #window(): number {
    if (this.#form.page) return this.#control?.window ?? REFERENCED_BY_PAGE_ROWS;
    return this.#open?.window ?? REFERENCED_BY_PAGE_ROWS;
  }

  #pressBusy(): boolean {
    return (this.#form.page ? this.#control?.busy : this.#open?.busy) === true;
  }

  #view(): ReferencedByView {
    return referencedByView(
      this.#read.state(),
      this.#pages(),
      this.client.getQueryData<ReferencedByCount>(countKey(this.#form)),
      this.#window()
    );
  }

  #listFailed(open: OpenList): boolean {
    const state = this.client.getQueryState(pagesKey(this.#form));
    if (state !== undefined && standsFailed(state)) return true;
    if (this.#form.page) return false;
    const result = open.pages.getCurrentResult();
    return result.isError && !result.isFetchNextPageError;
  }

  #more(): Observed["more"] {
    const view = this.#view();
    if (view.failed) return undefined;
    if (!this.#form.page)
      return view.more ? { disabled: this.#pressBusy(), left: undefined } : undefined;
    const window = this.#window();
    const held = heldReferencedByRows(this.#pages())?.length ?? 0;
    const count = view.left === undefined ? held : window + view.left;
    if (count <= window && !view.reads) return undefined;
    return { disabled: this.#pressBusy(), left: view.left };
  }

  observe(): Observed {
    const open = this.#open;
    if (this.#control === undefined) return CLOSED;
    const view = this.#view();
    const listFailed = open !== undefined && this.#listFailed(open);
    const more = open === undefined ? undefined : this.#more();
    const held = (heldReferencedByRows(this.#pages()) ?? []).map(rowNumber);
    const fetching = open?.pages.getCurrentResult().isFetching === true;
    return {
      listed: view.listed,
      more,
      mounted: true,
      open: open !== undefined,
      pressing:
        open !== undefined &&
        ((view.failed && open.busy) ||
          (!view.failed && listFailed && fetching) ||
          (more !== undefined && this.#pressBusy())),
      retry: open !== undefined && (view.failed || listFailed),
      rows: open === undefined ? [] : held.slice(0, view.rows),
      unavailable: open !== undefined && (view.failed || listFailed),
      window: this.#window(),
    };
  }

  async run(change: () => void): Promise<void> {
    change();
    await settled(
      () => JSON.stringify([this.reads.sent(), this.observe(), this.#read.state()]),
      ownerTurn
    );
  }

  #reveal(control: Control, open: OpenList | undefined, window: number): void {
    const next = Math.max(REFERENCED_BY_PAGE_ROWS, window);
    if (this.#form.page) {
      control.window = next;
      if (this.#control === control) this.#open?.list.show(next);
    } else if (open !== undefined && this.#open === open) {
      open.window = next;
      open.list.show(next);
    }
  }

  open(): void {
    if (this.#control === undefined || this.#open !== undefined) return;
    const window = this.#form.page ? this.#control.window : REFERENCED_BY_PAGE_ROWS;
    const pages = new InfiniteQueryObserver(
      this.client,
      referencedByPagesQuery(REFERENCE, this.#form.surface)
    );
    const stopPages = pages.subscribe(() => undefined);
    const list = this.#read.open(window);
    const stopCount = new QueryObserver(
      this.client,
      referencedByCountQuery(REFERENCE, this.#form.surface)
    ).subscribe(() => undefined);
    this.#open = {
      busy: false,
      list,
      pages,
      stop: () => {
        stopCount();
        stopPages();
        list.close();
      },
      window,
    };
  }

  close(): void {
    this.#open?.stop();
    this.#open = undefined;
  }

  unmount(): void {
    this.close();
    this.#control?.unmount();
    this.#control = undefined;
  }

  mount(): void {
    if (this.#control !== undefined) return;
    this.#control = {
      busy: false,
      unmount: mountReferencedByMargin(this.client, REFERENCE, this.#form.surface),
      window: REFERENCED_BY_PAGE_ROWS,
    };
  }

  press(): void {
    const control = this.#control;
    const open = this.#open;
    if (control === undefined || open === undefined || this.#pressBusy()) return;
    if (this.#more() === undefined) return;
    const window = this.#window();
    if (!this.#view().reads) {
      this.#reveal(control, open, window + REFERENCED_BY_PAGE_ROWS);
      return;
    }
    const holder = this.#form.page ? control : open;
    holder.busy = true;
    void this.#read
      .press(window)
      .catch(() => undefined)
      .then((available) => {
        holder.busy = false;
        if (available === true) this.#reveal(control, open, window + REFERENCED_BY_PAGE_ROWS);
      });
  }

  retry(): void {
    const control = this.#control;
    const open = this.#open;
    if (control === undefined || open === undefined) return;
    const failed = this.#read.state().failed;
    if (failed !== undefined) {
      if (open.busy) return;
      open.busy = true;
      void this.#read
        .retry()
        .catch(() => undefined)
        .then((answer) => {
          open.busy = false;
          if (answer === true) this.#reveal(control, open, failed.window);
        });
      return;
    }
    if (this.#listFailed(open) && !open.pages.getCurrentResult().isFetching) {
      void open.pages.refetch({ cancelRefetch: false });
    }
  }

  wholeReadTouched(): boolean {
    return this.#watch.touched();
  }

  async dispose(): Promise<void> {
    this.unmount();
    this.#watch.stop();
    this.client.clear();
    for (let turn = 0; turn < 3; turn += 1) await ownerTurn();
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
