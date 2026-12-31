/** @stack real
 *  Which threads stand in the reader's Inbox and in an issue's Threads tab, their order by last
 *  activity, and the reply box each thread offers are the server's: its Inbox read, its paged
 *  thread reads of the issue, and the open ask it lists for the issue's assignee. */

import { setTimeout as sleep } from "node:timers/promises";
import { isDeepStrictEqual } from "node:util";

import type { TestInfo } from "@playwright/test";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getIssue, patchIssue } from "./api";
import { recordClipboard } from "./clipboard";
import { nextFrames } from "./frames";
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
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const ISSUE_TITLE = "Mirror catch-up after a restart";

const WORDS = {
  question: "Ship the atomic checkpoint writer for the mirror today?",
  message: "Mirror status: is the ledger copy for the restart test rebuilt?",
  clock: "Mirror clock: should each mirror keep a clock of its own?",
  checkpoint: "Mirror checkpoints: is five hundred entries still the right interval?",
} as const;

type ThreadName = keyof typeof WORDS;

const ORDER: readonly ThreadName[] = ["question", "message", "clock", "checkpoint"];

interface Seeded {
  readonly first: readonly string[];
  readonly ids: Record<ThreadName, string>;
  readonly key: string;
  readonly names: Record<string, string>;
  readonly refs: Record<string, string>;
  readonly rows: Record<ThreadName, string>;
}

const NOTE = "Mirror note: trim the restart log before the next run?";

async function seed({
  more,
  newer = false,
}: {
  readonly more: boolean;
  readonly newer?: boolean;
}): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  await patchIssue(issue.key, { assignee: "alice", priority: 2 });
  if (more) {
    await seedBulkReplyThreads({ count: 48, issueKey: issue.key, olderThan: 10, prefix: "Mirror" });
  }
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
  const bulk = more
    ? (
        await sql(
          `select id || ' ' || substring(body from 'root ([0-9]+)$') from comments where issue_key = ${sqlLiteral(issue.key)} and reply_to is null and body like 'Mirror root %'`
        )
      )
        .split("\n")
        .map((line) => line.trim().split(" "))
        .filter((parts) => parts.length === 2)
        .map(([id, number]) => [replyRowId(id ?? ""), `root ${number}`])
    : [];
  const note = newer
    ? replyRowId(await seedCommentThread(issue.key, NOTE, "Trimmed to the last hour."))
    : undefined;
  const names = Object.fromEntries([
    ...ORDER.map((name) => [rows[name], name]),
    ...bulk,
    ...(note === undefined ? [] : [[note, "note"]]),
  ]);
  const refs = Object.fromEntries([
    [issue.key, "ISSUE"],
    ...ORDER.map((name) => [ids[name], name]),
  ]);
  const first = [...(note === undefined ? [] : [note]), ...ORDER.map((name) => rows[name])];
  return { first, ids, key: issue.key, names, refs, rows };
}

interface Surface {
  readonly back: string;
  readonly list: string;
  readonly more: string;
  readonly name: string;
  readonly pane: string;
  readonly root: string;
}

const INBOX: Surface = {
  back: "Back to the Inbox list",
  list: "[data-testid='inbox-list']",
  more: "[data-inbox-show-more]",
  name: "the Inbox",
  pane: "[data-testid='inbox-reading-view'], [data-testid='inbox-pane']",
  root: "#main-content",
};

const THREADS: Surface = {
  back: "Back to the issue's threads",
  list: "#issue-threads-panel [data-issue-threads-list]",
  more: "#issue-threads-panel [data-issue-threads-more]",
  name: "the Threads tab",
  pane: "#issue-threads-panel [data-testid='inbox-pane']",
  root: "#issue-threads-panel",
};

interface Reading {
  readonly copied: string;
  readonly focus: string;
  readonly inView: boolean;
  readonly picked: string;
  readonly reply: string;
  readonly search: string;
  readonly selected: string;
  readonly shows: string;
}

function readingOf(page: Page, surface: Surface, seeded: Seeded): Promise<Reading> {
  return page.evaluate(
    ({ list, names, pane, refs, root, texts }) => {
      const drawn = (element: Element) => element.getClientRects().length > 0;
      const listBox = document.querySelector(list);
      const paneBox = document.querySelector(pane);
      const rootBox = document.querySelector(root) ?? document.body;
      const nameOf = (row: Element) => {
        const id = row.getAttribute("data-inbox-row") ?? "";
        return names[id] ?? id;
      };
      const selected =
        [...(listBox?.querySelectorAll("[data-inbox-row][data-inbox-selected='true']") ?? [])]
          .filter(drawn)
          .map(nameOf)
          .join(" and ") || "none";
      const active = document.activeElement;
      const focus = (() => {
        if (active === null || active === document.body || active === document.documentElement) {
          return "nothing";
        }
        if (active.matches("[data-control='search-box']")) return "search box";
        if (active.closest("[data-inbox-snooze]") !== null) return "snooze";
        const dialog = active.closest("[role='dialog'], [role='alertdialog']");
        if (dialog !== null && (paneBox === null || !dialog.contains(paneBox))) {
          const named = dialog.getAttribute("aria-labelledby");
          const title = named === null ? null : document.getElementById(named);
          return `dialog ${(dialog.getAttribute("aria-label") ?? title?.textContent ?? "").trim()}`;
        }
        if (paneBox?.contains(active) === true) {
          if (active.closest("[data-ask-answer]") !== null) return "answer box";
          if (active.matches("textarea")) return "reply box";
          return "open thread";
        }
        const row = active.closest("[data-inbox-row]");
        if (row !== null && listBox?.contains(row) === true) {
          return row === active ? `row ${nameOf(row)}` : `inside row ${nameOf(row)}`;
        }
        if (listBox?.contains(active) === true) return "the list";
        const label = (active.getAttribute("aria-label") ?? active.textContent ?? "").trim();
        return `elsewhere: ${active.tagName.toLowerCase()} ${label.slice(0, 40)}`;
      })();
      const focusedRow = active?.closest("[data-inbox-row]") ?? null;
      const inView = (() => {
        if (focusedRow === null || listBox?.contains(focusedRow) !== true) return true;
        const box = focusedRow.getBoundingClientRect();
        let top = 0;
        let bottom = window.innerHeight;
        for (let node = focusedRow.parentElement; node !== null; node = node.parentElement) {
          if (/auto|scroll|hidden|clip/.test(getComputedStyle(node).overflowY)) {
            const frame = node.getBoundingClientRect();
            top = Math.max(top, frame.top);
            bottom = Math.min(bottom, frame.bottom);
          }
        }
        return box.top >= top - 1 && box.bottom <= bottom + 1;
      })();
      const paneText = paneBox !== null && drawn(paneBox) ? (paneBox.textContent ?? "") : "";
      const bulk = /Mirror root (\d+)(?!\d)/.exec(paneText)?.[1];
      const shows =
        [
          ...Object.entries(texts)
            .filter(([, words]) => paneText.includes(words))
            .map(([name]) => name),
          ...(bulk === undefined ? [] : [`root ${bulk}`]),
        ].join(" and ") || "nothing";
      const copies = window.__dispatchCopied ?? [];
      const last = Object.entries(refs).reduce(
        (text, [from, to]) => text.split(from).join(to),
        copies.at(-1) ?? ""
      );
      const copied = copies.length === 0 ? "" : `${copies.length}: ${last}`;
      const picked = [
        ...(paneBox?.querySelectorAll(
          "[data-ask-answer] [aria-checked='true'], [data-ask-answer] input:checked"
        ) ?? []),
      ]
        .map((choice) =>
          (
            choice.closest("label")?.textContent ??
            choice.getAttribute("aria-label") ??
            choice.textContent ??
            ""
          ).trim()
        )
        .join(" and ");
      const reply =
        paneBox === null
          ? ""
          : [...paneBox.querySelectorAll("textarea")]
              .filter((box) => box.closest("[data-ask-answer]") === null)
              .map((box) => box.value)
              .join(" | ");
      const search =
        rootBox.querySelector<HTMLInputElement>("[data-control='search-box']")?.value ?? "";
      return { copied, focus, inView, picked, reply, search, selected, shows };
    },
    {
      list: surface.list,
      names: seeded.names,
      pane: surface.pane,
      refs: seeded.refs,
      root: surface.root,
      texts: WORDS,
    }
  );
}

const SETTLE_MS = 3_000;

async function settledReading(
  page: Page,
  surface: Surface,
  seeded: Seeded,
  target: Reading | undefined
): Promise<Reading> {
  const deadline = Date.now() + SETTLE_MS;
  let last = await readingOf(page, surface, seeded);
  while (Date.now() < deadline) {
    if (target === undefined || isDeepStrictEqual(last, target)) {
      await nextFrames(page);
      await sleep(150);
      const again = await readingOf(page, surface, seeded);
      if (isDeepStrictEqual(again, last)) return again;
      last = again;
      continue;
    }
    await sleep(50);
    last = await readingOf(page, surface, seeded);
  }
  return last;
}

type Act = (page: Page, surface: Surface, seeded: Seeded) => Promise<void>;

interface Step {
  readonly act: Act;
  readonly check?: (page: Page) => Promise<void>;
  readonly inbox?: Reading;
  readonly name: string;
  readonly threads?: Partial<Reading>;
}

function press(key: string): Act {
  return async (page) => {
    await page.keyboard.press(key);
  };
}

function type(text: string): Act {
  return async (page) => {
    await page.keyboard.type(text);
  };
}

function rowIn(page: Page, surface: Surface, rowId: string): Locator {
  return page.locator(surface.list).locator(`[data-inbox-row="${rowId}"]`);
}

function clickRow(name: ThreadName): Act {
  return async (page, surface, seeded) => {
    await rowIn(page, surface, seeded.rows[name])
      .locator('time[data-list-part="age"]')
      .first()
      .click();
  };
}

function clickWords(name: ThreadName): Act {
  return async (page, surface) => {
    await page.locator(surface.pane).first().getByText(WORDS[name]).first().click();
  };
}

function retype(text: string): Act {
  return async (page) => {
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.type(text);
  };
}

const clickBack: Act = async (page, surface) => {
  await page.getByRole("button", { exact: true, name: surface.back }).click();
};

const showMore: Act = async (page, surface) => {
  const rows = page.locator(surface.list).locator("[data-inbox-row]");
  const before = await rows.count();
  await page.locator(surface.more).first().click();
  await expect
    .poll(() => rows.count(), `${surface.name}: Show more drew more rows`)
    .toBeGreaterThan(before);
};

const narrow: Act = async (page) => {
  await page.setViewportSize({ height: 900, width: 800 });
};

function at(selected: ThreadName | "none", focus: string, rest: Partial<Reading> = {}): Reading {
  return {
    copied: "",
    focus,
    inView: true,
    picked: "",
    reply: "",
    search: "",
    selected,
    shows: selected === "none" ? "nothing" : selected,
    ...rest,
  };
}

const TYPED = "jkrolfy";

const SEARCHED = "mirror";

const LABELS_CLOSED = async (page: Page) => {
  await expect(
    page.getByRole("combobox", { name: "Search or create label" }),
    "l opened Edit labels"
  ).toHaveCount(0);
};

const BESIDE: readonly Step[] = [
  {
    act: clickRow("question"),
    inbox: at("question", "row question"),
    name: "a click on the question's row",
  },
  { act: press("j"), inbox: at("message", "row message"), name: "j" },
  { act: press("j"), inbox: at("clock", "row clock"), name: "j again" },
  { act: press("k"), inbox: at("message", "row message"), name: "k" },
  { act: press("ArrowDown"), inbox: at("clock", "row clock"), name: "ArrowDown" },
  { act: press("ArrowUp"), inbox: at("message", "row message"), name: "ArrowUp" },
  { act: press("l"), inbox: at("message", "open thread"), name: "l" },
  {
    act: press("Escape"),
    inbox: at("message", "row message"),
    name: "Escape from the open thread",
  },
  { act: press("r"), inbox: at("message", "reply box"), name: "r" },
  {
    act: type(TYPED),
    inbox: at("message", "reply box", { reply: TYPED }),
    name: `typing ${TYPED} in the reply box`,
  },
  {
    act: press("Escape"),
    inbox: at("message", "reply box", { reply: TYPED }),
    name: "Escape in the reply box",
  },
  {
    act: clickWords("message"),
    inbox: at("message", "open thread", { reply: TYPED }),
    name: "a click on the open thread's words",
  },
  { act: press("j"), inbox: at("clock", "row clock"), name: "j from the open thread" },
  { act: press("f"), inbox: at("clock", "search box"), name: "f" },
  {
    act: type(SEARCHED),
    inbox: at("clock", "search box", { search: SEARCHED }),
    name: `typing ${SEARCHED} in the search box`,
  },
  {
    act: press("Escape"),
    inbox: at("clock", "row clock", { search: SEARCHED }),
    name: "Escape from the search box",
  },
  {
    act: press("k"),
    inbox: at("message", "row message", { reply: TYPED, search: SEARCHED }),
    name: "k back to the thread with the typed reply",
  },
  {
    act: press("k"),
    inbox: at("question", "row question", { search: SEARCHED }),
    name: "k to the question",
  },
  {
    act: press("Enter"),
    inbox: at("question", "answer box", { search: SEARCHED }),
    name: "Enter on the question's row",
  },
  {
    act: press("Escape"),
    inbox: at("question", "row question", { search: SEARCHED }),
    name: "Escape from the answer box",
  },
  {
    act: press("h"),
    inbox: at("question", "snooze", { search: SEARCHED }),
    name: "h on the question",
  },
  {
    act: press("Escape"),
    inbox: at("question", "row question", { search: SEARCHED }),
    name: "Escape from the Snooze",
  },
  {
    act: press("n"),
    inbox: at("question", "dialog Decline to answer", { search: SEARCHED }),
    name: "n on the open question's row",
  },
  {
    act: press("Escape"),
    inbox: at("question", "row question", { search: SEARCHED }),
    name: "Escape from Decline to answer",
  },
  {
    act: press("Escape"),
    inbox: at("question", "nothing", { search: SEARCHED }),
    name: "Escape from the row",
  },
  {
    act: press("j"),
    inbox: at("message", "nothing", { reply: TYPED, search: SEARCHED }),
    name: "j with the focus on nothing",
    threads: { focus: "row message" },
  },
  {
    act: press("l"),
    check: LABELS_CLOSED,
    inbox: at("message", "open thread", { reply: TYPED, search: SEARCHED }),
    name: "l after j with the focus on nothing",
  },
  {
    act: press("f"),
    inbox: at("message", "search box", { reply: TYPED, search: SEARCHED }),
    name: "f with the message open",
  },
  {
    act: retype("clock"),
    inbox: at("none", "search box", { reply: TYPED, search: "clock", shows: "message" }),
    name: "a search for clock that hides the open thread",
  },
  {
    act: press("Escape"),
    inbox: at("none", "row clock", { reply: TYPED, search: "clock", shows: "message" }),
    name: "Escape from the search that hid the open thread",
  },
  {
    act: press("f"),
    inbox: at("none", "search box", { reply: TYPED, search: "clock", shows: "message" }),
    name: "f again",
  },
  {
    act: retype(SEARCHED),
    inbox: at("message", "search box", { reply: TYPED, search: SEARCHED }),
    name: `the search back to ${SEARCHED}`,
  },
  {
    act: press("Escape"),
    inbox: at("message", "row message", { reply: TYPED, search: SEARCHED }),
    name: "Escape from the search box again",
  },
  {
    act: press("k"),
    inbox: at("question", "row question", { search: SEARCHED }),
    name: "k to the question again",
  },
  {
    act: press("1"),
    inbox: at("question", "row question", { picked: "Ship", search: SEARCHED }),
    name: "1 on the open question's row",
  },
  { act: showMore, name: "a click on Show more" },
  { act: narrow, name: "the window narrowed to 800 px" },
  {
    act: clickBack,
    inbox: at("none", "row question", { search: SEARCHED }),
    name: "a click on Back to the list",
  },
  {
    act: press("2"),
    inbox: at("none", "answer box", { picked: "Hold", search: SEARCHED, shows: "question" }),
    name: "2 on the question's row in the single list",
  },
];

const widen: Act = async (page) => {
  await page.setViewportSize({ height: 900, width: 1440 });
};

const COPIED = "1: dispatch://ISSUE/ask/question";

const COPIED_AGAIN = "2: dispatch://ISSUE/ask/question";

const AFTER_MESSAGE = [
  "clock",
  "checkpoint",
  ...Array.from({ length: 12 }, (_, index) => `root ${index + 1}`),
];

const SINGLE: readonly Step[] = [
  { act: press("j"), inbox: at("none", "row note"), name: "j in the single list" },
  { act: press("j"), inbox: at("none", "row question"), name: "j to the question below it" },
  { act: widen, name: "the window widened to 1440 px" },
  {
    act: press("y"),
    inbox: at("none", "row question", { copied: COPIED }),
    name: "y beside the list on the question's row with nothing open",
  },
  { act: narrow, name: "the window narrowed to 800 px again" },
  {
    act: press("j"),
    inbox: at("none", "row message", { copied: COPIED }),
    name: "j again in the single list",
  },
  {
    act: press("k"),
    inbox: at("none", "row question", { copied: COPIED }),
    name: "k in the single list",
  },
  {
    act: press("h"),
    inbox: at("none", "snooze", { copied: COPIED, shows: "question" }),
    name: "h on the question's row",
  },
  {
    act: press("Escape"),
    inbox: at("none", "row question", { copied: COPIED }),
    name: "Escape from the Snooze",
  },
  {
    act: press("y"),
    inbox: at("none", "row question", { copied: COPIED_AGAIN }),
    name: "y on the question's row",
  },
  {
    act: press("Enter"),
    inbox: at("none", "answer box", { copied: COPIED_AGAIN, shows: "question" }),
    name: "Enter on the question's row",
  },
  {
    act: press("Escape"),
    inbox: at("none", "answer box", { copied: COPIED_AGAIN, shows: "question" }),
    name: "Escape in the answer box",
  },
  {
    act: clickBack,
    inbox: at("none", "row question", { copied: COPIED_AGAIN }),
    name: "a click on Back to the list from the question",
  },
  {
    act: press("j"),
    inbox: at("none", "row message", { copied: COPIED_AGAIN }),
    name: "j to the message",
  },
  {
    act: press("Enter"),
    inbox: at("none", "open thread", { copied: COPIED_AGAIN, shows: "message" }),
    name: "Enter on the message's row",
  },
  ...AFTER_MESSAGE.map((shows, index) => ({
    act: press("j"),
    inbox: at("none", "open thread", { copied: COPIED_AGAIN, shows }),
    name: `j ${index + 1} in the open thread, to ${shows}`,
  })),
  {
    act: press("Escape"),
    inbox: at("none", "row root 12", { copied: COPIED_AGAIN }),
    name: "Escape from the open thread onto its row",
  },
  {
    act: press("r"),
    inbox: at("none", "reply box", { copied: COPIED_AGAIN, shows: "root 12" }),
    name: "r on the row",
  },
  {
    act: type(TYPED),
    inbox: at("none", "reply box", { copied: COPIED_AGAIN, reply: TYPED, shows: "root 12" }),
    name: `typing ${TYPED} in the reply box`,
  },
];

interface Walked {
  readonly observed: readonly { readonly reading: Reading; readonly step: string }[];
  readonly readings: readonly { readonly reading: Reading; readonly step: string }[];
  readonly stopped?: string;
}

async function walk(
  page: Page,
  route: Route,
  targetOf: (index: number) => Reading | undefined,
  stopAtMiss: boolean
): Promise<Walked> {
  const { seeded, surface } = route;
  const readings: { reading: Reading; step: string }[] = [];
  const observed: { reading: Reading; step: string }[] = [];
  for (const step of route.steps) {
    try {
      await step.act(page, surface, seeded);
    } catch (error) {
      return { observed, readings, stopped: `${step.name}: ${String(error)}` };
    }
    if (step.inbox === undefined) {
      observed.push({
        reading: await settledReading(page, surface, seeded, undefined),
        step: step.name,
      });
      continue;
    }
    const target = targetOf(readings.length);
    const reading = await settledReading(page, surface, seeded, target);
    readings.push({ reading, step: step.name });
    if (stopAtMiss && !isDeepStrictEqual(reading, target)) {
      return { observed, readings, stopped: `${step.name}: missed` };
    }
    try {
      await step.check?.(page);
    } catch (error) {
      return { observed, readings, stopped: `${step.name}: ${String(error)}` };
    }
  }
  return { observed, readings };
}

async function firstRows(page: Page, surface: Surface, count: number): Promise<string[]> {
  const ids = await page
    .locator(surface.list)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-inbox-row") ?? ""));
  return ids.slice(0, count);
}

interface Route {
  readonly address: string;
  readonly seeded: Seeded;
  readonly steps: readonly Step[];
  readonly surface: Surface;
  readonly width: number;
}

async function walkOn(
  browser: Browser,
  route: Route,
  targetOf: (index: number) => Reading | undefined,
  stopAtMiss: boolean
): Promise<Walked> {
  const { seeded, surface } = route;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: route.width });
    await holdReadMarks(page);
    await recordClipboard(page);
    await page.goto(route.address);
    await expect
      .poll(
        () => firstRows(page, surface, seeded.first.length),
        `${surface.name} draws the threads by activity`
      )
      .toEqual(seeded.first);
    return await walk(page, route, targetOf, stopAtMiss);
  } finally {
    await alice.close();
  }
}

function threadsAt(key: string, record?: string): string {
  return `${buildIssuePath({ key, kind: "threads", record })}?threads=1`;
}

async function compareWalks(
  browser: Browser,
  testInfo: TestInfo,
  steps: readonly Step[],
  width: number
): Promise<void> {
  const seeded = await seed({ more: true, newer: true });
  const compared = steps.filter((step) => step.inbox !== undefined);
  const inbox = await walkOn(
    browser,
    { address: "/", seeded, steps, surface: INBOX, width },
    (index) => compared[index]?.inbox,
    false
  );
  const threadsTarget = (index: number): Reading | undefined => {
    const seen = inbox.readings[index]?.reading;
    return seen === undefined ? undefined : { ...seen, ...compared[index]?.threads };
  };
  const threads = await walkOn(
    browser,
    { address: threadsAt(seeded.key), seeded, steps, surface: THREADS, width },
    threadsTarget,
    true
  );
  const record = JSON.stringify({ inbox, threads }, null, 2);
  console.log(`the readings of both pages at ${width} px: ${record}`);
  await testInfo.attach("readings", { body: record, contentType: "application/json" });
  expect.soft(inbox.stopped, "the Inbox's walk stopped").toBeUndefined();
  expect
    .soft(inbox.readings, "the Inbox, press for press")
    .toEqual(compared.map((step) => ({ reading: step.inbox, step: step.name })));
  for (const [index, seen] of inbox.readings.entries()) {
    const meant = compared[index]?.threads === undefined ? "" : " with the difference it means";
    expect(
      threads.readings[index],
      `${index + 1}. ${seen.step}: the Threads tab beside the Inbox${meant} (${threads.stopped ?? "walked"})`
    ).toEqual({ reading: threadsTarget(index), step: seen.step });
  }
  expect(threads.stopped, "the Threads tab's walk stopped").toBeUndefined();
}

// SLOW(>=2s): it seeds 52 threads and walks the Inbox and the Threads tab through 36 presses and clicks each at 1440 px.
test("beside the list the Threads tab answers the Inbox's keys press for press: j, k, the arrows, l, h, n, Escape, r, Enter, f, a search that hides the open thread and a caret in a box that types the letters, and j with the focus on nothing puts it on the row so that l reaches the open thread", async ({
  browser,
}, testInfo) => {
  await compareWalks(browser, testInfo, BESIDE, 1440);
});

// SLOW(>=2s): it seeds 52 threads and walks the Inbox and the Threads tab through 30 presses and clicks each at 800 px.
test("in the single list the Threads tab answers the Inbox's keys press for press: j and k move the focus, h, y on the question, Enter into its answer box, j through fourteen open threads, Escape onto a row still in view, and r", async ({
  browser,
}, testInfo) => {
  await compareWalks(browser, testInfo, SINGLE, 800);
});

function threadsRow(page: Page, rowId: string): Locator {
  return rowIn(page, THREADS, rowId);
}

function threadsPane(page: Page): Locator {
  return page.locator(THREADS.pane);
}

async function expectAt(page: Page, path: string): Promise<void> {
  await expect.poll(() => new URL(page.url()).pathname + new URL(page.url()).search).toBe(path);
}

// SLOW(>=2s): it seeds 52 threads, loads the issue three times and steps Back and Forward.
test("arriving on the Threads tab by a click with nothing open, j opens the first thread with the focus on its row, after a reload j moves on from the open thread without a step in the history, and r puts the caret in the reply box of a thread opened by its address that the list has not loaded", async ({
  page,
}) => {
  const seeded = await seed({ more: true });
  const conversation = `${buildIssuePath({ key: seeded.key, kind: "conversation" })}?threads=1`;
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(conversation);
  await page
    .getByRole("tablist", { name: "Issue detail" })
    .getByRole("tab", { name: "Threads" })
    .click();
  await expectAt(page, threadsAt(seeded.key));
  await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
    "data-issue-threads",
    "columns"
  );
  await expect(threadsRow(page, seeded.rows.checkpoint)).toBeVisible();
  await expect(page.locator(THREADS.list).locator("[data-inbox-row]")).toHaveCount(20);
  await expect(threadsPane(page)).toHaveCount(0);

  await page.keyboard.press("j");
  await expectAt(page, threadsAt(seeded.key, seeded.ids.question));
  await expect(threadsPane(page).getByText(WORDS.question).first()).toBeVisible();
  await expect(threadsRow(page, seeded.rows.question)).toHaveAttribute(
    "data-inbox-selected",
    "true"
  );
  await expect(
    threadsRow(page, seeded.rows.question),
    "j put the focus on the first thread's row"
  ).toBeFocused();

  await page.reload();
  await expect(threadsPane(page).getByText(WORDS.question).first()).toBeVisible();
  await page.keyboard.press("j");
  await expectAt(page, threadsAt(seeded.key, seeded.ids.message));
  await expect(threadsPane(page).getByText(WORDS.message).first()).toBeVisible();

  await page.goBack();
  await expectAt(page, conversation);
  await page.goForward();
  await expectAt(page, threadsAt(seeded.key, seeded.ids.message));
  await expect(threadsPane(page).getByText(WORDS.message).first()).toBeVisible();
  await page.keyboard.press("j");
  await expectAt(page, threadsAt(seeded.key, seeded.ids.clock));
  await expect(threadsPane(page).getByText(WORDS.clock).first()).toBeVisible();

  const draft = "half a reply";
  await page.keyboard.press("r");
  await page.keyboard.type(draft);
  await clickWords("clock")(page, THREADS, seeded);
  await page.keyboard.press("f");
  await page.keyboard.type("interval");
  await page.keyboard.press("Escape");
  await expect(
    threadsRow(page, seeded.rows.checkpoint),
    "Escape from a search that hid the open thread left the focus off the row left"
  ).toBeFocused();
  await expect(threadsPane(page).getByText(WORDS.clock).first()).toBeVisible();
  const loads: string[] = [];
  page.on("request", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
      loads.push(request.url());
    }
  });
  await page.evaluate(() => {
    document.documentElement.dataset.keysProbe = "kept";
  });
  await page.keyboard.press("o");
  await expectAt(page, threadsAt(seeded.key, seeded.ids.checkpoint));
  await expect(threadsPane(page).getByText(WORDS.checkpoint).first()).toBeVisible();
  await expect(
    threadsRow(page, seeded.rows.checkpoint),
    "o on a row that was not open moved the focus off it"
  ).toBeFocused();
  const steps = await page.evaluate(() => history.length);
  await page.keyboard.press("o");
  await nextFrames(page);
  await sleep(300);
  await expectAt(page, threadsAt(seeded.key, seeded.ids.checkpoint));
  expect(await page.evaluate(() => history.length), "o on the open thread navigated").toBe(steps);
  await expect(threadsRow(page, seeded.rows.checkpoint)).toBeFocused();
  expect(loads, "o loaded a page").toEqual([]);
  expect(
    await page.evaluate(() => document.documentElement.dataset.keysProbe),
    "o reloaded the page"
  ).toBe("kept");
  await page.keyboard.press("f");
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("Backspace");
  await page.keyboard.press("Escape");
  await expect(threadsRow(page, seeded.rows.checkpoint)).toBeFocused();
  await page.keyboard.press("k");
  await expectAt(page, threadsAt(seeded.key, seeded.ids.clock));
  await expect(
    threadsPane(page).getByRole("textbox", { name: "Reply" }),
    "the half-written reply of the clock was lost after o to another thread and back"
  ).toHaveValue(draft);

  const far = (
    await sql(
      `select id from comments where issue_key = ${sqlLiteral(seeded.key)} and body = 'Mirror root 48'`
    )
  ).trim();
  await page.goto(threadsAt(seeded.key, far));
  await expect(threadsPane(page).getByText("Mirror reply 48").first()).toBeVisible();
  await expect(threadsRow(page, replyRowId(far)), "the list draws the far thread").toHaveCount(0);
  await page.keyboard.press("r");
  await expect(
    threadsPane(page).getByRole("textbox", { name: "Reply" }),
    "r put no caret in the reply box of the far thread"
  ).toBeFocused();
});

// SLOW(>=2s): it seeds four threads and opens three of them from the keyboard.
test("in the single layout of the Threads tab j moves the focus only, Enter opens the row, j opens the next thread, Escape closes it onto its row, j moves on from there, and r opens a row with the caret in its reply box @phone", async ({
  page,
}) => {
  const seeded = await seed({ more: false });
  if ((page.viewportSize()?.width ?? 0) >= 768) {
    await page.setViewportSize({ height: 900, width: 800 });
  }
  const width = page.viewportSize()?.width ?? 0;
  await page.goto(threadsAt(seeded.key));
  await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
    "data-issue-threads",
    "single"
  );
  await expect(threadsRow(page, seeded.rows.checkpoint)).toBeVisible();

  for (const name of ["question", "message"] as const) {
    await page.keyboard.press("j");
    await expect(
      threadsRow(page, seeded.rows[name]),
      `j put the focus on the row of the ${name} at ${width} px`
    ).toBeFocused();
    await expectAt(page, threadsAt(seeded.key));
    await expect(threadsPane(page)).toHaveCount(0);
    await page.keyboard.press("o");
    await expectAt(page, threadsAt(seeded.key, seeded.ids[name]));
    await expect(threadsPane(page).getByText(WORDS[name]).first()).toBeVisible();
    await expect(
      threadsPane(page).getByTestId("inbox-pane-scroller"),
      `o did not open the ${name} at the pane's scroller at ${width} px`
    ).toBeFocused();
    await page.keyboard.press("Escape");
    await expectAt(page, threadsAt(seeded.key));
    await expect(
      threadsRow(page, seeded.rows[name]),
      `Escape did not close the ${name} onto its row at ${width} px`
    ).toBeFocused();
  }

  await page.keyboard.press("Enter");
  await expectAt(page, threadsAt(seeded.key, seeded.ids.message));
  await expect(threadsPane(page).getByText(WORDS.message).first()).toBeVisible();

  await page.keyboard.press("j");
  await expectAt(page, threadsAt(seeded.key, seeded.ids.clock));
  await expect(threadsPane(page).getByText(WORDS.clock).first()).toBeVisible();

  await page.keyboard.press("Escape");
  await expectAt(page, threadsAt(seeded.key));
  await expect(
    threadsRow(page, seeded.rows.clock),
    `Escape closed the thread onto its row at ${width} px`
  ).toBeFocused();

  await page.keyboard.press("j");
  await expect(threadsRow(page, seeded.rows.checkpoint)).toBeFocused();
  await expectAt(page, threadsAt(seeded.key));

  await page.keyboard.press("r");
  await expectAt(page, threadsAt(seeded.key, seeded.ids.checkpoint));
  await expect(
    threadsPane(page).getByRole("textbox", { name: "Reply" }),
    `r put the caret in the reply box at ${width} px`
  ).toBeFocused();
});

// SLOW(>=2s): it seeds four threads and presses the issue page's keys on two of its tabs.
test("on the Threads tab e, s and l away from the list and the open thread keep the issue page's meaning, and on the Conversation tab after the Threads tab j and f leave the address and the hidden tab alone", async ({
  page,
}) => {
  const seeded = await seed({ more: false });
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(threadsAt(seeded.key, seeded.ids.message));
  await expect(threadsPane(page).getByText(WORDS.message).first()).toBeVisible();
  const header = page.getByTestId("issue-header");
  const scroller = threadsPane(page).getByTestId("inbox-pane-scroller");

  await page.keyboard.press("e");
  await expect(
    page.getByRole("textbox", { name: "Issue title" }),
    "e did not put the caret in the title"
  ).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(header.getByRole("heading", { level: 1 })).toHaveText(ISSUE_TITLE);

  await page.keyboard.press("s");
  await expect
    .poll(
      () => page.evaluate(() => document.activeElement?.matches("[data-issue-status]") === true),
      "s did not put the focus on the status"
    )
    .toBe(true);
  await page.keyboard.press("Escape");

  await page.keyboard.press("l");
  await expect(
    page.getByRole("combobox", { name: "Search or create label" }),
    "l did not open Edit labels"
  ).toBeVisible();
  await expect(scroller).not.toBeFocused();
  await page.keyboard.press("Escape");
  await expectAt(page, threadsAt(seeded.key, seeded.ids.message));

  for (const [second, kind] of [
    ["o", "collaborators"],
    ["k", "verification"],
  ] as const) {
    await clickRow("message")(page, THREADS, seeded);
    await expect(threadsRow(page, seeded.rows.message)).toBeFocused();
    await page.keyboard.press("t");
    await page.keyboard.press(second);
    await expect
      .poll(
        () => new URL(page.url()).pathname,
        `t ${second} with the focus in the list did not open the ${kind}`
      )
      .toBe(buildIssuePath({ key: seeded.key, kind }));
    await page.goBack();
    await expectAt(page, threadsAt(seeded.key, seeded.ids.message));
  }

  await clickRow("message")(page, THREADS, seeded);
  await page.keyboard.press("Escape");
  await expect.poll(() => page.evaluate(() => document.activeElement === document.body)).toBe(true);
  await page.keyboard.press("1");
  await expect
    .poll(
      async () => (await getIssue(seeded.key)).priority,
      "1 with the focus outside the list did not set the issue's priority"
    )
    .toBe(1);

  await page
    .getByRole("tablist", { name: "Issue detail" })
    .getByRole("tab", { name: "Conversation" })
    .click();
  const panel = page.locator("#issue-threads-panel");
  await expect(panel).toBeAttached();
  await expect(panel).toBeHidden();
  await expect(panel.locator("[data-inbox-row]")).toHaveCount(ORDER.length);
  const address = new URL(page.url()).pathname + new URL(page.url()).search;
  const hiddenTab = () =>
    panel.evaluate((box) => ({
      focusInside: box.contains(document.activeElement),
      search: box.querySelector<HTMLInputElement>("[data-control='search-box']")?.value ?? "",
      selected: [...box.querySelectorAll("[data-inbox-row][data-inbox-selected='true']")].map(
        (row) => row.getAttribute("data-inbox-row")
      ),
    }));
  const before = await hiddenTab();
  for (const key of ["j", "f"]) {
    await page.keyboard.press(key);
    await nextFrames(page);
    await expectAt(page, address);
    expect(
      await hiddenTab(),
      `${key} on the Conversation tab moved the hidden Threads tab`
    ).toEqual(before);
  }
});
