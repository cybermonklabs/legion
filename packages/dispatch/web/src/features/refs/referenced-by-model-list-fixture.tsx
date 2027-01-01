import { jest } from "bun:test";
import type { InfiniteData } from "@tanstack/react-query";
import { act } from "@testing-library/react";

import { userOnFakeClock } from "../../__tests__/user";
import { removeReaderReads } from "../../api/query-client";
import { warmMarkdownRenderer } from "./markdown-engine";
import { type ReferencedByDrawing, referencedByDrawing } from "./referenced-by-drawing";
import {
  closeList,
  countKey,
  type Form,
  LIST,
  marginWindow,
  newClient,
  type OpenedList,
  openList,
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
  REFERENCED_BY_PAGE_ROWS,
  type ReferencedByCount,
  type ReferencedByList,
  type ReferencedByPage,
  type ReferencedByRead,
  referencedByRead,
  referencedByView,
} from "./referenced-by-pages";

const section = () => document.querySelector<HTMLElement>('section[aria-label="Referenced by"]');

function rowsOf(list: HTMLElement): number[] {
  return [...list.querySelectorAll(":scope > ul > li > ul > li")].map((row) => {
    const words = row.textContent?.match(/Comment (\d+) cites/u);
    if (words === null || words === undefined)
      throw new Error(`a drawn row names no comment: ${row.textContent}`);
    return Number(words[1]);
  });
}

const retriesOf = (list: HTMLElement) =>
  [...list.querySelectorAll("button")].filter((button) =>
    /^Retry(ing…)?$/u.test(button.textContent ?? "")
  );

const footerRetryOf = (list: HTMLElement) =>
  list.querySelector<HTMLButtonElement>(':scope > ul ~ * button[data-design-inline="retry"]') ??
  undefined;

function showMoreOf(list: HTMLElement): HTMLButtonElement | undefined {
  const inline = list.querySelector<HTMLButtonElement>('button[data-design-inline="show-more"]');
  if (inline !== null) return inline;
  return [...list.querySelectorAll<HTMLButtonElement>("button")].find(
    (button) =>
      button.closest("ul") === null && /^(Show more|Loading…)$/u.test(button.textContent ?? "")
  );
}

const held = (button: HTMLElement) =>
  button.getAttribute("aria-busy") === "true" || button.getAttribute("aria-disabled") === "true";

const LINE = "Referenced by unavailable.";

function partOf(child: Element): string {
  const text = child.textContent ?? "";
  if (child.tagName === "UL") return "the rows";
  if (child.matches("ul ~ *") && child.querySelector('[data-design-inline="retry"]') !== null) {
    return `Retry in Show more's place: ${text}`;
  }
  if (text.startsWith(LINE)) return `the line: ${text}`;
  if (text === "Loading references…") return "the loading line";
  if (text === "Nothing references this yet.") return "the empty line";
  if (/^(Show more|Loading…|Loading more)/u.test(text)) return "Show more";
  return `"${text.slice(0, 60)}"`;
}

class ListDriver implements Driver {
  readonly client = newClient();
  readonly reads = stubReads(LIST, { every: true });
  readonly #watch = wholeReadWatch(this.client);
  readonly #user = userOnFakeClock();
  readonly #form: Form;
  readonly #view: OpenedList;
  #read: ReferencedByRead;
  #list: ReferencedByList | undefined;

  constructor(form: Form) {
    this.#form = form;
    this.#read = this.#adopted();
    this.#view = openList(form, this.reads, this.client, { margin: true });
  }

  #adopted(): ReferencedByRead {
    const read = referencedByRead(this.client, REFERENCE, this.#form.surface);
    const made = read.list.bind(read);
    read.list = (window) => {
      this.#list = made(window);
      return this.#list;
    };
    return read;
  }

  #window(): number {
    if (!this.#form.page) return this.#list?.state().window ?? REFERENCED_BY_PAGE_ROWS;
    return marginWindow() ?? REFERENCED_BY_PAGE_ROWS;
  }

  #pages(): InfiniteData<ReferencedByPage> | undefined {
    return this.client.getQueryData(pagesKey(this.#form));
  }

  #count(): ReferencedByCount | undefined {
    return this.client.getQueryData(countKey(this.#form));
  }

  #drawing(list: ReferencedByList): ReferencedByDrawing {
    const state = this.client.getQueryState(pagesKey(this.#form));
    return referencedByDrawing({
      count: this.#count(),
      pages: this.#pages(),
      read: {
        errorUpdateCount: state?.errorUpdateCount ?? 0,
        isFetching: state?.fetchStatus === "fetching",
        isPending: state === undefined || state.status === "pending",
      },
      state: list.state(),
    });
  }

  #checkMargin(margin: Element): void {
    const pages = this.#pages();
    const listed = referencedByView(
      this.#read.state(),
      pages,
      this.#count(),
      this.#window()
    ).listed;
    const text = margin.textContent ?? "";
    const named = text === "" ? undefined : Number(text);
    if (named !== listed) {
      fail(
        "drawing",
        `the margin names the count ${named}, and the owner's view the count ${listed}`
      );
    }
  }

  #checkDrawing(list: HTMLElement, owned: ReferencedByList): void {
    const heading = list.querySelector(":scope > h3");
    if (heading !== null) {
      fail("drawing", `the mounted list draws a heading: "${heading.textContent}"`);
    }
    const drawn = this.#drawing(owned);
    const mismatch = (what: string, list: string, drawing: string) =>
      fail("drawing", `the mounted list draws ${what} ${list}, and referencedByDrawing ${drawing}`);
    const rows = rowsOf(list);
    const expected = (heldReferencedByRows(this.#pages()) ?? [])
      .slice(0, drawn.rows)
      .map(rowNumber);
    if (rows.join(",") !== expected.join(",")) {
      mismatch("the rows", `[${rows.join(",")}]`, `the rows [${expected.join(",")}]`);
    }
    const footer = drawn.footer;
    const retryAlone = footer?.kind === "retry" && expected.length === 0;
    const retryText = (busy: boolean) => (busy ? "Retrying…" : "Retry");
    const parts = [
      ...(drawn.loading ? ["the loading line"] : []),
      ...(drawn.unavailable === undefined
        ? []
        : [`the line: ${LINE}${retryText(drawn.unavailable.retrying)}`]),
      ...(drawn.empty ? ["the empty line"] : []),
      ...(expected.length > 0 ? ["the rows"] : []),
      ...(footer?.kind === "retry"
        ? [
            `${retryAlone ? "the line" : "Retry in Show more's place"}: ${LINE}${retryText(footer.busy)}`,
          ]
        : []),
      ...(footer?.kind === "more" ? ["Show more"] : []),
    ];
    const drawnParts = [...list.children].map(partOf);
    if (drawnParts.join(" | ") !== parts.join(" | ")) {
      mismatch("the parts", `[${drawnParts.join(" | ")}]`, `[${parts.join(" | ")}]`);
    }
    const footerRetry = retryAlone ? retriesOf(list)[0] : footerRetryOf(list);
    const lineRetry = retriesOf(list).find((button) => button !== footerRetry);
    if (
      lineRetry !== undefined &&
      drawn.unavailable !== undefined &&
      held(lineRetry) !== drawn.unavailable.retrying
    ) {
      mismatch("its line Retry", held(lineRetry) ? "held" : "free", "the other");
    }
    if (
      footerRetry !== undefined &&
      footer?.kind === "retry" &&
      held(footerRetry) !== footer.busy
    ) {
      mismatch("Retry in Show more's place", held(footerRetry) ? "held" : "free", "the other");
    }
    const showMore = showMoreOf(list);
    if (showMore !== undefined && footer?.kind === "more") {
      const left = showMore.textContent?.match(/\((\d+) /u)?.[1];
      const named = left === undefined ? undefined : Number(left);
      if (named !== footer.left) {
        mismatch("Show more's number", String(named), `the number ${footer.left}`);
      }
      if (held(showMore) !== footer.disabled) {
        mismatch("Show more", held(showMore) ? "held" : "free", "the other");
      }
    }
  }

  observe(): Observed {
    if (marginWindow() === undefined) return UNMOUNTED;
    const named = document.querySelector("[data-listed-count]")?.textContent ?? "";
    const listed = named === "" ? undefined : Number(named);
    const list = section();
    if (list === null) return { ...UNMOUNTED, listed, mounted: true, window: this.#window() };
    const showMore = showMoreOf(list);
    const retries = retriesOf(list);
    const left = showMore?.textContent?.match(/\((\d+) /u)?.[1];
    const parts = [...list.children].map(partOf);
    return {
      empty: parts.includes("the empty line"),
      failedAt: parts.some((part) => part.startsWith("the line: "))
        ? "line"
        : footerRetryOf(list) === undefined
          ? undefined
          : "footer",
      listed,
      loading: parts.includes("the loading line"),
      more:
        showMore === undefined
          ? undefined
          : { disabled: held(showMore), left: left === undefined ? undefined : Number(left) },
      mounted: true,
      open: true,
      retries: retries.length,
      retry: retries[0] === undefined ? undefined : { busy: held(retries[0]) },
      rows: rowsOf(list),
      unavailable: list.textContent?.includes("Referenced by unavailable.") === true,
      window: this.#window(),
    };
  }

  async run(change: () => void | Promise<void>): Promise<void> {
    await act(async () => {
      await change();
    });
    await settled(
      () => JSON.stringify([this.reads.sent(), this.observe()]),
      () => act(turn)
    );
    const margin = document.querySelector("[data-listed-count]");
    if (margin !== null) this.#checkMargin(margin);
    const list = section();
    if (list === null) return;
    if (this.#list === undefined) fail("drawing", "the mounted list made no list of the owner");
    this.#checkDrawing(list, this.#list);
  }

  open(): void {
    this.#view.open();
  }

  close(): void {
    this.#view.close();
  }

  unmount(): void {
    this.#view.unmount();
  }

  mount(): void {
    if (referencedByRead(this.client, REFERENCE, this.#form.surface) !== this.#read) {
      this.#read = this.#adopted();
    }
    this.#view.mount();
  }

  signOut(): void {
    removeReaderReads(this.client);
    this.#view.unmount();
  }

  async press(): Promise<void> {
    const list = section();
    const showMore = list === null ? undefined : showMoreOf(list);
    if (showMore === undefined || held(showMore)) return;
    await this.#user.click(showMore);
  }

  async retry(): Promise<void> {
    const list = section();
    const retry = list === null ? undefined : retriesOf(list)[0];
    if (retry === undefined || held(retry)) return;
    await this.#user.click(retry);
  }

  wholeReadTouched(): boolean {
    return this.#watch.touched();
  }

  async dispose(): Promise<void> {
    this.#watch.stop();
    await act(async () => {
      this.#view.unmount();
      this.client.clear();
    });
    for (let round = 0; round < 3; round += 1) await act(turn);
    closeList();
    jest.clearAllTimers();
  }
}

export const MOUNTED: DriverMaker = {
  name: "the mounted list",
  start: async (form) => {
    await warmMarkdownRenderer();
    const driver = new ListDriver(form);
    await driver.run(() => undefined);
    return driver;
  },
};
