import { setTimeout as sleep } from "node:timers/promises";
import type { InboxRow } from "@legion/contracts";
import type { MeInbox } from "@legion/contracts/dispatch-api-v2";
import { expect, type Locator, type Page, type Request } from "@playwright/test";
import type { IssueField } from "../web/src/features/issue/issue-field-writes";
import { getIssueEvents } from "./api";
import { listTrigger } from "./filters";
import { drawer, peekTrigger } from "./inbox-drawer";
import { issueDetailsButton } from "./issue-details";
import { detailsControl } from "./issue-page";
import { keptWrites, pendingWrites } from "./keyed-writes";
import { settledState } from "./settled";

export const PICK_HOLD_MS = 3_000;

export interface HeldPatch {
  readonly arrivedAt: number;
  readonly body: unknown;
  held: boolean;
  endedAt?: number;
}

export interface HeldPatches {
  readonly sent: HeldPatch[];
  readonly forwarded: unknown[];
  readonly holding: () => number;
  readonly release: () => void;
}

export async function holdIssuePatches(page: Page, issueKey: string): Promise<HeldPatches> {
  const path = `/api/v1/issues/${issueKey}`;
  const released = Promise.withResolvers<void>();
  const sent: HeldPatch[] = [];
  const forwarded: unknown[] = [];
  let holding = 0;
  await page.route(`**${path}`, async (route) => {
    const request = route.request();
    if (request.method() !== "PATCH") return route.fallback();
    holding += 1;
    const patch: HeldPatch = { arrivedAt: Date.now(), body: request.postDataJSON(), held: true };
    sent.push(patch);
    try {
      await Promise.all([heldFor(patch.arrivedAt), released.promise]);
      patch.held = false;
      await route.fallback();
      forwarded.push(patch.body);
    } catch {
    } finally {
      patch.held = false;
      patch.endedAt = Date.now();
      holding -= 1;
    }
  });
  return { forwarded, holding: () => holding, release: () => released.resolve(), sent };
}

async function heldFor(arrivedAt: number): Promise<void> {
  for (let left = PICK_HOLD_MS; left > 0; left = PICK_HOLD_MS - (Date.now() - arrivedAt)) {
    await sleep(left);
  }
}

export async function savesEnded(page: Page, held: HeldPatches): Promise<void> {
  await expect
    .poll(async () => held.holding() === 0 && (await keptWrites(page)) === 0, { timeout: 30_000 })
    .toBe(true);
}

export function savesAtRoute(held: HeldPatches): { body: unknown; held: boolean }[] {
  return held.sent.map((patch) => ({ body: patch.body, held: patch.held }));
}

export interface RefusedPatches {
  readonly refused: number[];
  readonly forwarded: unknown[];
  readonly admit: () => void;
}

export async function refuseIssuePatches(page: Page, issueKey: string): Promise<RefusedPatches> {
  const refused: number[] = [];
  const forwarded: unknown[] = [];
  let refusing = true;
  await page.route(`**/api/v1/issues/${issueKey}`, async (route) => {
    const request = route.request();
    if (request.method() !== "PATCH") return route.fallback();
    if (refusing) {
      refused.push(Date.now());
      return route.fulfill({
        headers: { "Retry-After": "1" },
        json: { code: "DATABASE_BUSY", error: "the database is too busy to take this request" },
        status: 503,
      });
    }
    await route.fallback();
    forwarded.push(request.postDataJSON());
  });
  const admit = () => {
    refusing = false;
  };
  return { admit, forwarded, refused };
}

export function stopTrying(page: Page, label: string): Locator {
  return pendingWrites(page)
    .getByRole("listitem")
    .filter({ hasText: label })
    .getByRole("button", { name: "Stop trying", exact: true });
}

export interface LoggedRead {
  readonly url: string;
  readonly sentAt: number;
  answeredAt?: number;
}

export function logReads(page: Page, matches: (url: URL) => boolean): LoggedRead[] {
  const reads: LoggedRead[] = [];
  const byRequest = new Map<Request, LoggedRead>();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET" || !matches(url)) return;
    const read: LoggedRead = { sentAt: Date.now(), url: `${url.pathname}${url.search}` };
    reads.push(read);
    byRequest.set(request, read);
  });
  page.on("requestfinished", (request) => {
    const read = byRequest.get(request);
    if (read !== undefined) read.answeredAt = Date.now();
  });
  return reads;
}

export const ISSUE_READ_QUERY = [
  "approval_gate",
  "children",
  "conversation_nodes",
  "open_asks",
  "progress",
  "pull_request",
  "reach",
]
  .map((part) => `include=${part}`)
  .join("&");

export function issueReadPath(issueKey: string): string {
  return `/api/v2/issues/${issueKey}?${ISSUE_READ_QUERY}`;
}

export function detailRead(issueKey: string): (url: URL) => boolean {
  return (url) => `${url.pathname}${url.search}` === issueReadPath(issueKey);
}

export function listRead(param: string, value: string): (url: URL) => boolean {
  return (url) => url.pathname === "/api/v1/issues" && url.searchParams.get(param) === value;
}

export const inboxRead = (url: URL): boolean =>
  url.pathname === "/api/v2/me/inbox" && url.searchParams.get("shape") !== "counts";

export function inboxAnswerAsks(answer: unknown): InboxRow[] {
  return ((answer as MeInbox).items ?? []).flatMap((entry) =>
    entry.kind === "ask" && entry.ask != null ? [entry.ask as unknown as InboxRow] : []
  );
}

export function withInboxAnswerAsks(answer: unknown, edit: (ask: InboxRow) => InboxRow): MeInbox {
  const read = answer as MeInbox;
  return {
    ...read,
    items: (read.items ?? []).map((entry) =>
      entry.kind === "ask" && entry.ask != null
        ? { ...entry, ask: edit(entry.ask as unknown as InboxRow) as unknown as typeof entry.ask }
        : entry
    ),
  };
}

export function readAnsweredSince(reads: readonly LoggedRead[], since: number): boolean {
  return reads.some((read) => read.sentAt >= since && read.answeredAt !== undefined);
}

export function expectReadWhileHeld(
  reads: readonly LoggedRead[],
  held: HeldPatches,
  since: number
): void {
  const inWindow = reads.some(
    (read) =>
      read.sentAt >= since &&
      read.answeredAt !== undefined &&
      held.sent.some(
        (patch) =>
          patch.arrivedAt <= read.sentAt &&
          patch.endedAt !== undefined &&
          read.answeredAt !== undefined &&
          read.answeredAt <= patch.endedAt
      )
  );
  const timeline = {
    reads: reads.map((read) => ({ ...read, answeredAt: read.answeredAt ?? null })),
    saves: held.sent.map((patch) => ({ ...patch, endedAt: patch.endedAt ?? null })),
    since,
  };
  expect(
    inWindow,
    `a read sent after ${since} was sent and answered while a save was held: ${JSON.stringify(timeline)}`
  ).toBe(true);
}

export const ISSUE_PAGE_PICKERS = ':is(main, aside[aria-label="Details"])';

export function pagePicker(page: Page, name: string): Locator {
  return listTrigger(page.locator(ISSUE_PAGE_PICKERS), name);
}

export async function revealPagePicker(page: Page, name: string): Promise<void> {
  const picker = pagePicker(page, name);
  const details = detailsControl(page).or(issueDetailsButton(page));
  const shown = await settledState(`the picker ${name}`, [
    ["picker", picker],
    ["Details", details],
  ]);
  if (shown === "Details") await details.click();
  await expect(picker).toBeVisible();
}

export async function openInboxDrawer(page: Page): Promise<void> {
  const peek = peekTrigger(page);
  const openNavigation = page
    .getByRole("navigation", { name: "App" })
    .getByRole("button", { exact: true, name: "Open navigation" });
  const shown = await settledState("the control that opens the Inbox drawer", [
    ["Peek", peek],
    ["Open navigation", openNavigation],
  ]);
  if (shown === "Open navigation") await openNavigation.click();
  await peek.click();
  await expect(drawer(page)).toBeVisible();
}

export async function closeInboxDrawer(page: Page): Promise<void> {
  await drawer(page).getByRole("button", { exact: true, name: "Close" }).click();
  await expect(drawer(page)).toHaveCount(0);
}

export async function lastEventSeq(issueKey: string): Promise<number> {
  const events = await getIssueEvents(issueKey);
  return Math.max(0, ...events.map((event) => Number(event.seq)));
}

export async function storedValues(
  issueKey: string,
  field: IssueField,
  afterSeq: number
): Promise<unknown[]> {
  const events = await getIssueEvents(issueKey);
  return events.flatMap((event) => {
    if (event.type !== "issue.updated" || Number(event.seq) <= afterSeq) return [];
    const payload: { changed?: string[] } & Partial<Record<IssueField, unknown>> = event.payload;
    return payload.changed?.includes(field) === true ? [payload[field]] : [];
  });
}

export interface Shown {
  readonly values: string[];
}

let watchedNames = 0;

async function exposeShown(page: Page): Promise<{ binding: string; shown: Shown }> {
  const values: string[] = [];
  watchedNames += 1;
  const binding = `__dispatchShown${watchedNames}`;
  await page.exposeBinding(binding, (_source, value: string) => {
    if (values.at(-1) !== value) values.push(value);
  });
  return { binding, shown: { values } };
}

export async function watchShown(page: Page, name: string, within = ":root"): Promise<Shown> {
  const { binding, shown } = await exposeShown(page);
  await page.addInitScript(
    ({ binding, name, within }: { binding: string; name: string; within: string }) => {
      const report = Reflect.get(window, binding) as (value: string) => Promise<void>;
      const selector = `${within} [aria-label="${CSS.escape(name)}"], ${within} [aria-labelledby]`;
      const named = (element: Element): boolean => {
        if (element.getAttribute("aria-label") === name) return true;
        const [label = ""] = (element.getAttribute("aria-labelledby") ?? "").split(" ");
        return label !== "" && document.getElementById(label)?.textContent === name;
      };
      const shownBy = (element: Element): string => {
        if (element instanceof HTMLSelectElement || element instanceof HTMLInputElement) {
          return element.value;
        }
        const words = element.cloneNode(true) as Element;
        for (const hidden of words.querySelectorAll('[aria-hidden="true"]')) hidden.remove();
        return words.textContent ?? "";
      };
      let last: string | undefined;
      const sample = () => {
        const controls = [...document.querySelectorAll(selector)].filter(named);
        const value = controls.length === 0 ? "(none)" : controls.map(shownBy).join("|");
        if (value !== last) {
          last = value;
          void report(value);
        }
        requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
    },
    { binding, name, within }
  );
  return shown;
}

export async function watchText(page: Page, selector: string): Promise<Shown> {
  const { binding, shown } = await exposeShown(page);
  await page.addInitScript(
    ({ binding, selector }: { binding: string; selector: string }) => {
      const report = Reflect.get(window, binding) as (value: string) => Promise<void>;
      let last: string | undefined;
      const sample = () => {
        const elements = [...document.querySelectorAll(selector)];
        const value =
          elements.length === 0
            ? "(none)"
            : elements.map((element) => element.textContent ?? "").join("|");
        if (value !== last) {
          last = value;
          void report(value);
        }
        requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
    },
    { binding, selector }
  );
  return shown;
}

export async function watchCell(page: Page, issueKey: string, column: string): Promise<Shown> {
  const { binding, shown } = await exposeShown(page);
  await page.addInitScript(
    ({ binding, column, issueKey }: { binding: string; column: string; issueKey: string }) => {
      const report = Reflect.get(window, binding) as (value: string) => Promise<void>;
      const selector = `tr[data-issue-row="${CSS.escape(issueKey)}"]`;
      let last: string | undefined;
      const read = (row: HTMLTableRowElement): string => {
        const headers = [...(row.closest("table")?.tHead?.rows[0]?.cells ?? [])];
        const index = headers.findIndex(
          (header) => header.querySelector("button")?.textContent?.trim() === column
        );
        return index < 0 ? "(none)" : (row.cells[index]?.textContent ?? "(none)");
      };
      const sample = () => {
        const rows = [...document.querySelectorAll<HTMLTableRowElement>(selector)];
        const value = rows.length === 0 ? "(none)" : rows.map(read).join("|");
        if (value !== last) {
          last = value;
          void report(value);
        }
        requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
    },
    { binding, column, issueKey }
  );
  return shown;
}
