/** @stack real
 *  A probe of the second j after a reload on the Threads tab and the Inbox: the open thread's
 *  address, the selected row, the focus and the reads answered before and after each press, with
 *  one read held at a time. */

import { setTimeout as sleep } from "node:timers/promises";

import type { TestInfo } from "@playwright/test";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import {
  asSession,
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  seedBulkReplyThreads,
  seedCommentThread,
  seedMessageThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Page, test } from "./test";

const WORDS = {
  question: "Ship the atomic checkpoint writer for the mirror today?",
  message: "Mirror status: is the ledger copy for the restart test rebuilt?",
  clock: "Mirror clock: should each mirror keep a clock of its own?",
  checkpoint: "Mirror checkpoints: is five hundred entries still the right interval?",
} as const;

type ThreadName = keyof typeof WORDS;

interface Seeded {
  readonly ids: Record<ThreadName, string>;
  readonly key: string;
  readonly names: Record<string, string>;
  readonly rows: Record<ThreadName, string>;
}

async function seed(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror catch-up after a restart" });
  await patchIssue(issue.key, { assignee: "alice", priority: 3 });
  await seedBulkReplyThreads({ count: 48, issueKey: issue.key, olderThan: 10, prefix: "Mirror" });
  const checkpoint = await seedCommentThread(
    issue.key,
    WORDS.checkpoint,
    "Keep five hundred until a restart says otherwise.",
    OTHER_SESSION
  );
  const clock = await seedCommentThread(issue.key, WORDS.clock, "A clock of its own, one each.");
  const message = await seedMessageThread(
    issue.key,
    WORDS.message,
    "Rebuilt, and it matches the live digest."
  );
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: WORDS.question },
    asSession()
  );
  const ids: Record<ThreadName, string> = { checkpoint, clock, message, question: ask.id };
  const rows: Record<ThreadName, string> = {
    checkpoint: replyRowId(checkpoint),
    clock: replyRowId(clock),
    message: replyRowId(message),
    question: ask.id,
  };
  const bulk = (
    await sql(
      `select id || ' ' || substring(body from 'root ([0-9]+)$') from comments where issue_key = ${sqlLiteral(issue.key)} and reply_to is null and body like 'Mirror root %'`
    )
  )
    .split("\n")
    .map((line) => line.trim().split(" "))
    .filter((parts) => parts.length === 2)
    .flatMap(([id, number]) => [
      [replyRowId(id ?? ""), `root ${number}`],
      [id ?? "", `root ${number}`],
    ]);
  const names = Object.fromEntries([
    ...(Object.keys(ids) as ThreadName[]).flatMap((name) => [
      [ids[name], name],
      [rows[name], name],
    ]),
    ...bulk,
  ]);
  return { ids, key: issue.key, names, rows };
}

type PageName = "threads" | "inbox";
type Layout = "beside" | "alone";
type Hold = "plain" | "control" | "list" | "asks" | "thread" | "events" | "handoffs" | "marks";

const SURFACES: Record<PageName, { readonly list: string; readonly pane: string }> = {
  inbox: {
    list: "[data-testid='inbox-list']",
    pane: "[data-testid='inbox-reading-view'], [data-testid='inbox-pane']",
  },
  threads: {
    list: "#issue-threads-panel [data-issue-threads-list]",
    pane: "#issue-threads-panel [data-testid='inbox-pane']",
  },
};

interface Snap {
  readonly active: string;
  readonly listSays: string;
  readonly next: string;
  readonly fetching: number | null;
  readonly layout: string | null;
  readonly pane: string;
  readonly rows: number;
  readonly selected: readonly string[];
  readonly url: string;
}

interface Logged {
  after?: Snap | null;
  readonly before?: Snap;
  handled?: boolean | null;
  readonly how?: string;
  readonly id?: number;
  readonly k: "key" | "nav" | "req" | "res" | "state";
  readonly key?: string;
  readonly snap?: Snap;
  readonly status?: number;
  readonly t: number;
  tAfter?: number;
  readonly url?: string;
}

declare global {
  interface Window {
    __kj?: Logged[];
  }
}

function recorder({
  list,
  pane,
  words,
}: {
  readonly list: string;
  readonly pane: string;
  readonly words: Record<string, string>;
}): void {
  const now = () => performance.timeOrigin + performance.now();
  const log: Logged[] = [];
  window.__kj = log;
  const where = () => location.pathname + location.search;
  const snap = (): Snap => {
    const listBox = document.querySelector(list);
    const paneBox = document.querySelector(pane);
    const rows = listBox === null ? [] : [...listBox.querySelectorAll("[data-inbox-row]")];
    const selected = rows
      .filter((row) => row.getAttribute("data-inbox-selected") === "true")
      .map((row) => row.getAttribute("data-inbox-row") ?? "");
    const active = document.activeElement;
    let focus = "body";
    if (active !== null && active !== document.body && active !== document.documentElement) {
      const row = active.closest("[data-inbox-row]");
      if (row !== null) {
        focus = `${row === active ? "row" : "in row"} ${row.getAttribute("data-inbox-row")}`;
      } else if (paneBox?.contains(active) === true) {
        focus = `pane ${active.getAttribute("data-testid") ?? active.tagName.toLowerCase()}`;
      } else {
        focus = `${active.tagName.toLowerCase()} ${(active.getAttribute("aria-label") ?? active.getAttribute("data-testid") ?? "").slice(0, 30)}`;
      }
    }
    const text =
      paneBox !== null && paneBox.getClientRects().length > 0 ? (paneBox.textContent ?? "") : "";
    const shows = Object.entries(words)
      .filter(([, said]) => text.includes(said))
      .map(([name]) => name)
      .join(" ");
    const activity = window.__dispatchQueryActivity?.();
    const nextControl = document.querySelector("[data-inbox-next]");
    return {
      active: focus,
      listSays: (
        document.querySelector("[data-issue-threads-scroller]")?.textContent ??
        listBox?.textContent ??
        ""
      )
        .trim()
        .slice(0, 24),
      next:
        nextControl === null
          ? "none"
          : nextControl.getAttribute("aria-disabled") === "true"
            ? "disabled"
            : "enabled",
      fetching: activity === undefined ? null : activity.fetching,
      layout:
        document.querySelector("[data-issue-threads]")?.getAttribute("data-issue-threads") ?? null,
      pane: shows,
      rows: rows.length,
      selected,
      url: where(),
    };
  };
  for (const how of ["pushState", "replaceState"] as const) {
    const was = history[how].bind(history);
    history[how] = (data: unknown, unused: string, url?: string | URL | null) => {
      was(data, unused, url);
      log.push({ how, k: "nav", t: now(), url: where() });
    };
  }
  addEventListener("popstate", () => log.push({ how: "pop", k: "nav", t: now(), url: where() }));
  const fetched = window.fetch.bind(window);
  let count = 0;
  const counted = (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    const answer = fetched(input, init);
    if (url.includes("/api/")) {
      count += 1;
      const id = count;
      log.push({ id, k: "req", t: now(), url });
      answer.then(
        (response) => log.push({ id, k: "res", status: response.status, t: now(), url }),
        () => log.push({ id, k: "res", status: -1, t: now(), url })
      );
    }
    return answer;
  };
  window.fetch = Object.assign(counted, window.fetch);
  let last = "";
  let scheduled = false;
  const watch = () => {
    scheduled = false;
    const seen = snap();
    const said = JSON.stringify([
      seen.url,
      seen.rows,
      seen.selected,
      seen.pane,
      seen.active,
      seen.layout,
    ]);
    if (said === last) return;
    last = said;
    log.push({ k: "state", snap: seen, t: now() });
  };
  const schedule = () => {
    if (scheduled) return;
    scheduled = true;
    requestAnimationFrame(watch);
  };
  new MutationObserver(schedule).observe(document, {
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  addEventListener("focusin", schedule, true);
  window.addEventListener(
    "keydown",
    (event) => {
      if (event.key !== "j") return;
      const entry: Logged = {
        after: null,
        before: snap(),
        handled: null,
        k: "key",
        key: event.key,
        t: now(),
      };
      log.push(entry);
      setTimeout(() => {
        entry.handled = event.defaultPrevented;
        entry.after = snap();
        entry.tAfter = now();
      }, 0);
    },
    true
  );
}

type Category = "tablist" | "asks" | "inbox" | "thread" | "events" | "handoffs" | "marks" | "other";

function categoryOf(url: URL, key: string, record: string): Category | undefined {
  const path = url.pathname;
  if (!path.startsWith("/api/")) return undefined;
  const issue = `/api/v1/issues/${key}`;
  if (
    (path === `${issue}/comments` || path === `${issue}/messages`) &&
    url.searchParams.get("person") !== null
  ) {
    return "tablist";
  }
  if (path === `${issue}/asks` && url.searchParams.get("thread") === "1") return "asks";
  if (path === "/api/v2/me/inbox") return "inbox";
  if (
    [
      `/api/v1/asks/${record}`,
      `/api/v1/comments/${record}`,
      `${issue}/messages/${record}`,
      `/api/v1/handoffs/${record}`,
    ].includes(path)
  ) {
    return "thread";
  }
  if (path.startsWith(`${issue}/handoffs`)) return "handoffs";
  if (path === `${issue}/events`) return "events";
  if (path === "/api/v1/me/replies") return "marks";
  return "other";
}

function heldCategories(name: PageName, hold: Hold): readonly Category[] {
  if (hold === "list") return name === "threads" ? ["tablist", "asks"] : ["inbox"];
  if (hold === "plain" || hold === "control") return [];
  return [hold];
}

function recordIn(name: PageName, url: string): string {
  const parsed = new URL(url, "http://probe.invalid");
  if (name === "inbox") return parsed.searchParams.get("item") ?? "";
  const match = /\/threads\/([^/?]+)/.exec(parsed.pathname);
  return match?.[1] ?? "";
}

function named(seeded: Seeded, id: string): string {
  if (id === "") return "none";
  return seeded.names[id] ?? `other:${id.slice(0, 8)}`;
}

function nameSnap(seeded: Seeded, name: PageName, snap: Snap | null | undefined) {
  if (snap === null || snap === undefined) return null;
  const renamed = (text: string) =>
    text.replace(/(reply:)?[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g, (id) =>
      named(seeded, id)
    );
  return {
    active: renamed(snap.active),
    at: named(seeded, recordIn(name, snap.url)),
    fetching: snap.fetching,
    layout: snap.layout,
    listSays: snap.listSays,
    next: snap.next,
    pane: snap.pane,
    rows: snap.rows,
    selected: snap.selected.map((id) => named(seeded, id)),
  };
}

async function arrive(page: Page, name: PageName, layout: Layout, seeded: Seeded): Promise<void> {
  const surface = SURFACES[name];
  const question = page.locator(surface.pane).first().getByText(WORDS.question).first();
  if (name === "threads") {
    await page.goto(`${buildIssuePath({ key: seeded.key, kind: "conversation" })}?threads=1`);
    await page
      .getByRole("tablist", { name: "Issue detail" })
      .getByRole("tab", { name: "Threads" })
      .click();
    await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
      "data-issue-threads",
      layout === "beside" ? "columns" : "single"
    );
    await expect(page.locator(surface.list).locator("[data-inbox-row]")).toHaveCount(20);
    await page.keyboard.press("j");
    if (layout === "alone") {
      await expect(
        page.locator(surface.list).locator(`[data-inbox-row="${seeded.rows.question}"]`)
      ).toBeFocused();
      await page.keyboard.press("o");
    }
  } else {
    await page.goto("/");
    const row = page.locator(surface.list).locator(`[data-inbox-row="${seeded.rows.question}"]`);
    await expect(row).toBeVisible();
    await row.locator('time[data-list-part="age"]').first().click();
  }
  await expect.poll(() => recordIn(name, page.url())).toBe(seeded.ids.question);
  await expect(question).toBeVisible();
}

const PANE_WAIT_MS = 10_000;
const HELD_AFTER_PRESS_MS = 1_000;
const WATCH_AFTER_RELEASE_MS = 2_500;
const LATE_MS = 1_000;

function outcomeOf(
  seeded: Seeded,
  name: PageName,
  key: Logged | undefined,
  navs: readonly Logged[],
  finalAt: string
): { readonly latency: number | null; readonly outcome: string } {
  if (key === undefined) return { latency: null, outcome: "no keydown" };
  const after = navs.filter((nav) => nav.t >= key.t);
  const records = after.map((nav) => named(seeded, recordIn(name, nav.url ?? "")));
  const expected = "message";
  const question = "question";
  const reached = after.find((nav) => named(seeded, recordIn(name, nav.url ?? "")) === expected);
  const latency = reached === undefined ? null : Math.round(reached.t - key.t);
  const left = records.some((record) => record !== question);
  const finalName = named(seeded, finalAt);
  if (finalName === expected) {
    if (records.some((record) => record !== expected && record !== question)) {
      return { latency, outcome: "moved through another row" };
    }
    return { latency, outcome: latency !== null && latency >= LATE_MS ? "address late" : "moved" };
  }
  if (finalName === question) return { latency, outcome: left ? "movement undone" : "no movement" };
  return { latency, outcome: "wrong row" };
}

async function probe(page: Page, testInfo: TestInfo, name: PageName, layout: Layout, hold: Hold) {
  const seeded = await seed();
  const surface = SURFACES[name];
  await page.addInitScript(recorder, { list: surface.list, pane: surface.pane, words: WORDS });
  if (name === "inbox") await holdReadMarks(page);
  await page.setViewportSize({ height: 900, width: layout === "beside" ? 1440 : 800 });
  await arrive(page, name, layout, seeded);

  const held = heldCategories(name, hold);
  const gate = Promise.withResolvers<void>();
  const caught: { category: Category; path: string; t: number }[] = [];
  const matches = (url: URL) => {
    const category = categoryOf(url, seeded.key, seeded.ids.question);
    return category !== undefined && held.includes(category);
  };
  if (held.length > 0) {
    await page.route(matches, async (route) => {
      const url = new URL(route.request().url());
      caught.push({
        category: categoryOf(url, seeded.key, seeded.ids.question) ?? "other",
        path: url.pathname + url.search,
        t: Date.now(),
      });
      await gate.promise;
      await route.fallback();
    });
  }

  const reloadAt = Date.now();
  await page.reload();
  const paneShown = await page
    .waitForFunction(
      ({ pane, said }) => {
        const box = document.querySelector(pane);
        return (
          box !== null && box.getClientRects().length > 0 && (box.textContent ?? "").includes(said)
        );
      },
      { pane: surface.pane, said: WORDS.question },
      { polling: "raf", timeout: PANE_WAIT_MS }
    )
    .then(
      () => true,
      () => false
    );
  const paneAt = Date.now();
  if (hold === "control") {
    await page.waitForFunction(
      ({ list, question, single }) => {
        const activity = window.__dispatchQueryActivity?.();
        if (activity === undefined || activity.fetching > 0) return false;
        if (single) return true;
        return (
          document
            .querySelector(list)
            ?.querySelector(`[data-inbox-row="${question}"][data-inbox-selected="true"]`) != null
        );
      },
      {
        list: surface.list,
        question: seeded.rows.question,
        single: layout === "alone" && name === "threads",
      },
      { polling: 100, timeout: 20_000 }
    );
    await sleep(500);
  }
  const pressAt = Date.now();
  const clock = new Date(pressAt).toISOString();
  await page.keyboard.press("j");
  await sleep(HELD_AFTER_PRESS_MS);
  const releaseAt = Date.now();
  gate.resolve();
  await sleep(WATCH_AFTER_RELEASE_MS);
  const log = await page.evaluate(() => window.__kj ?? []);
  const keys = log.filter((entry) => entry.k === "key");
  const key = keys.at(-1);
  const navs = log.filter((entry) => entry.k === "nav");
  const finalAt = recordIn(name, page.url());
  const { latency, outcome } = outcomeOf(seeded, name, key, navs, finalAt);
  const requests = new Map<number, { cat: Category; path: string; t0: number; t1?: number }>();
  for (const entry of log) {
    if (entry.k !== "req" && entry.k !== "res") continue;
    const url = new URL(entry.url ?? "", "http://probe.invalid");
    if (entry.k === "req") {
      requests.set(entry.id ?? 0, {
        cat: categoryOf(url, seeded.key, seeded.ids.question) ?? "other",
        path: url.pathname,
        t0: entry.t,
      });
    } else {
      const seen = requests.get(entry.id ?? 0);
      if (seen !== undefined) seen.t1 = entry.t;
    }
  }
  const atKey = key?.t ?? pressAt;
  const reads: Record<string, { asked: number; answered: number }> = {};
  for (const request of requests.values()) {
    if (request.t0 > atKey) continue;
    const tally = reads[request.cat] ?? { answered: 0, asked: 0 };
    tally.asked += 1;
    if (request.t1 !== undefined && request.t1 <= atKey) tally.answered += 1;
    reads[request.cat] = tally;
  }
  const states = log
    .filter((entry) => entry.k === "state" && entry.t >= reloadAt - 50)
    .map((entry) => ({ dt: Math.round(entry.t - atKey), ...nameSnap(seeded, name, entry.snap) }));
  const row = {
    after: nameSnap(seeded, name, key?.after),
    afterDt: key?.tAfter === undefined || key === undefined ? null : Math.round(key.tAfter - key.t),
    before: nameSnap(seeded, name, key?.before),
    clock,
    final: named(seeded, finalAt),
    handled: key?.handled ?? null,
    held: caught.map((each) => ({
      cat: each.category,
      dt: each.t - pressAt,
      path: each.path.replace(seeded.ids.question, "<question>"),
    })),
    hold,
    keyFromPaneMs: Math.round(atKey - paneAt),
    keys: keys.length,
    latency,
    layout,
    navs: navs
      .filter((nav) => nav.t >= reloadAt - 50)
      .map((nav) => ({
        at: named(seeded, recordIn(name, nav.url ?? "")),
        dt: Math.round(nav.t - atKey),
        how: nav.how,
      })),
    outcome,
    page: name,
    paneFromReloadMs: paneAt - reloadAt,
    paneShown,
    probe: "kj-second-key",
    reads,
    releaseFromKeyMs: Math.round(releaseAt - atKey),
    repeat: testInfo.repeatEachIndex,
    requests:
      hold === "plain" && testInfo.repeatEachIndex < 2
        ? [...requests.values()]
            .filter((request) => request.t0 >= reloadAt - 50)
            .map((request) => ({
              cat: request.cat,
              end: request.t1 === undefined ? null : Math.round(request.t1 - atKey),
              path: request.path.replace(seeded.ids.question, "<question>"),
              start: Math.round(request.t0 - atKey),
            }))
        : undefined,
    states: outcome === "moved" && testInfo.repeatEachIndex > 1 ? undefined : states,
  };
  console.log(`KJROW ${JSON.stringify(row)}`);
  await testInfo.attach("kj-row", { body: JSON.stringify(row), contentType: "application/json" });
}

const PAGES: readonly PageName[] = ["threads", "inbox"];
const LAYOUTS: readonly Layout[] = ["beside", "alone"];
const HOLDS: readonly Hold[] = [
  "plain",
  "control",
  "list",
  "asks",
  "thread",
  "events",
  "handoffs",
  "marks",
];

for (const name of PAGES) {
  for (const layout of LAYOUTS) {
    for (const hold of HOLDS) {
      // SLOW(>=2s): it seeds 52 threads, opens the question, reloads and watches one j for 3.5 seconds.
      test(`kj probe ${name} ${layout} ${hold}`, async ({ page }, testInfo) => {
        await probe(page, testInfo, name, layout, hold);
      });
    }
  }
}
