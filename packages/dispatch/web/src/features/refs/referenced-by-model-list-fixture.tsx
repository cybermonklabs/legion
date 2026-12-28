import { jest } from "bun:test";
import { act } from "@testing-library/react";

import { userOnFakeClock } from "../../__tests__/user";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  closeList,
  type Form,
  LIST,
  newClient,
  type OpenedList,
  openList,
  stubReads,
} from "./referenced-by-list-fixture";
import {
  type Driver,
  type DriverMaker,
  type Observed,
  settled,
  wholeReadWatch,
} from "./referenced-by-model-fixture";

const section = () => document.querySelector<HTMLElement>('section[aria-label="Referenced by"]');

function rowsOf(list: HTMLElement): number[] {
  return [...list.querySelectorAll(":scope > ul > li > ul > li")].map((row) => {
    const words = row.textContent?.match(/Comment (\d+) cites/u);
    if (words === null || words === undefined)
      throw new Error(`a drawn row names no comment: ${row.textContent}`);
    return Number(words[1]);
  });
}

function retryOf(list: HTMLElement): HTMLButtonElement | undefined {
  return [...list.querySelectorAll("button")].find((button) =>
    /^Retry(ing…)?$/u.test(button.textContent ?? "")
  );
}

function showMoreOf(list: HTMLElement): HTMLButtonElement | undefined {
  const inline = list.querySelector<HTMLButtonElement>('button[data-design-inline="show-more"]');
  if (inline !== null) return inline;
  return [...list.querySelectorAll<HTMLButtonElement>("button")].find(
    (button) =>
      button.closest("ul") === null && /^(Show more|Loading…)$/u.test(button.textContent ?? "")
  );
}

const footerRetryOf = (list: HTMLElement | null) =>
  list?.querySelector<HTMLButtonElement>('button[data-design-inline="retry"]') ?? null;

const held = (button: HTMLElement) =>
  button.getAttribute("aria-busy") === "true" || button.getAttribute("aria-disabled") === "true";

async function listTurn(): Promise<void> {
  await act(async () => {
    for (let microtask = 0; microtask < 50; microtask += 1) await Promise.resolve();
    jest.advanceTimersByTime(1000);
    for (let microtask = 0; microtask < 50; microtask += 1) await Promise.resolve();
  });
}

class ListDriver implements Driver {
  readonly client = newClient();
  readonly reads = stubReads(LIST, { every: true });
  readonly #watch = wholeReadWatch(this.client);
  readonly #user = userOnFakeClock();
  readonly #form: Form;
  readonly #view: OpenedList;
  #headerWindow = 20;
  #pending: { readonly target: number } | undefined;
  #failedWindow: number | undefined;

  constructor(form: Form) {
    this.#form = form;
    this.#view = openList(form, this.reads, this.client, { margin: true });
  }

  observe(): Observed {
    const margin = document.querySelector("[data-margin-window]");
    const list = section();
    if (margin === null) {
      return {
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
    }
    const named = document.querySelector("[data-listed-count]")?.textContent ?? "";
    const showMore = list === null ? undefined : showMoreOf(list);
    const retry = list === null ? undefined : retryOf(list);
    const left = showMore?.textContent?.match(/\((\d+) /u)?.[1];
    return {
      listed: named === "" ? undefined : Number(named),
      more:
        showMore === undefined
          ? undefined
          : { disabled: held(showMore), left: left === undefined ? undefined : Number(left) },
      mounted: true,
      open: list !== null,
      pressing: (showMore !== undefined && held(showMore)) || (retry !== undefined && held(retry)),
      retry: retry !== undefined,
      rows: list === null ? [] : rowsOf(list),
      unavailable: list?.textContent?.includes("Referenced by unavailable.") === true,
      window: this.#form.page
        ? Number(margin.getAttribute("data-margin-window"))
        : this.#headerWindow,
    };
  }

  async run(change: () => void | Promise<void>): Promise<void> {
    await act(async () => {
      await change();
    });
    await settled(() => JSON.stringify([this.reads.sent(), this.observe()]), listTurn);
    this.#follow();
  }

  #follow(): void {
    const list = section();
    if (this.#form.page || list === null) return;
    const footerRetry = footerRetryOf(list);
    if (footerRetry === null) this.#failedWindow = undefined;
    else this.#failedWindow ??= this.#pending?.target ?? this.#headerWindow;
    const pending = this.#pending;
    if (pending === undefined || this.observe().pressing) return;
    this.#pending = undefined;
    if (footerRetry === null) this.#headerWindow = Math.max(this.#headerWindow, pending.target);
  }

  open(): void {
    this.#headerWindow = 20;
    this.#pending = undefined;
    this.#view.open();
  }

  close(): void {
    this.#pending = undefined;
    this.#view.close();
  }

  unmount(): void {
    this.#pending = undefined;
    this.#view.unmount();
  }

  mount(): void {
    this.#view.mount();
  }

  async press(): Promise<void> {
    const list = section();
    const showMore = list === null ? undefined : showMoreOf(list);
    if (showMore === undefined || held(showMore)) return;
    this.#pending = { target: this.#headerWindow + 20 };
    await this.#user.click(showMore);
  }

  async retry(): Promise<void> {
    const list = section();
    const retry = list === null ? undefined : retryOf(list);
    if (retry === undefined || held(retry)) return;
    if (retry === footerRetryOf(list)) {
      this.#pending = { target: this.#failedWindow ?? this.#headerWindow };
    }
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
    for (let turn = 0; turn < 3; turn += 1) await listTurn();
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
