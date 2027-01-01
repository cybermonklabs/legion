/** @stack real
 *  Which threads stand in the reader's Inbox and in an issue's Threads tab, their order by last
 *  activity, and the reply box each thread offers are the server's: its Inbox read, its paged
 *  thread reads of the issue, and the open ask it lists for the issue's assignee. */

import { setTimeout as sleep } from "node:timers/promises";
import { isDeepStrictEqual } from "node:util";

import type { TestInfo } from "@playwright/test";

import type { Issue } from "../web/src/api/types";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getIssue, patchIssue } from "./api";
import { recordClipboard } from "./clipboard";
import { nextFrames } from "./frames";
import { drawer, peekTrigger } from "./inbox-drawer";
import { selectRow } from "./inbox-pane";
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

const PRIORITY = 3;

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
  await patchIssue(issue.key, { assignee: "alice", priority: PRIORITY });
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
  readonly priority: Issue["priority"];
  readonly reply: string;
  readonly search: string;
  readonly selected: string;
  readonly shows: string;
}

async function readingOf(page: Page, surface: Surface, seeded: Seeded): Promise<Reading> {
  const [seen, issue] = await Promise.all([
    page.evaluate(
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
          if (active.matches("[data-inbox-next]")) return "next item";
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
          const named =
            active.getAttribute("aria-label") ??
            (active.matches("a, button") ? active.textContent : null);
          return ["elsewhere:", active.tagName.toLowerCase(), (named ?? "").trim().slice(0, 40)]
            .filter(Boolean)
            .join(" ");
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
        const picked = [...document.querySelectorAll("[data-ask-card] input:checked")]
          .filter(
            (choice) => drawn(choice) && choice.matches("[data-ask-option], [data-ask-option-key]")
          )
          .map((choice) => (choice.closest("label")?.textContent ?? "").trim())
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
    ),
    getIssue(seeded.key),
  ]);
  return { ...seen, priority: issue.priority };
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

interface Difference {
  readonly threads: Partial<Reading>;
  readonly why: string;
}

interface Step {
  readonly act: Act;
  readonly check?: (page: Page) => Promise<void>;
  readonly differs?: Difference;
  readonly inbox?: Reading;
  readonly name: string;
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

function tabInto(name: ThreadName): Act {
  return async (page, surface, seeded) => {
    const row = rowIn(page, surface, seeded.rows[name]);
    for (let presses = 0; presses < 40; presses++) {
      await page.keyboard.press("Tab");
      const inside = await row.evaluate(
        (box) => box !== document.activeElement && box.contains(document.activeElement)
      );
      if (inside) return;
    }
    throw new Error(`${surface.name}: Tab never reached a control inside the ${name}'s row`);
  };
}

const clickNext: Act = async (page) => {
  await page.getByRole("button", { exact: true, name: "Next item" }).first().click();
};

const priorityBack: Act = async (_page, _surface, seeded) => {
  await patchIssue(seeded.key, { priority: PRIORITY });
};

function at(selected: ThreadName | "none", focus: string, rest: Partial<Reading> = {}): Reading {
  return {
    copied: "",
    focus,
    inView: true,
    picked: "",
    priority: PRIORITY,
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

const OPENED_BY_DIGIT: Difference = {
  threads: { focus: "open thread", search: "" },
  why: "a digit on a question's row in the single list opens the question, and the tab then holds the focus in the open question and draws no search box over it, where the Inbox has the focus on nothing",
};

const OPENED_BY_O =
  "o opens the question inside the tab, where the Inbox opens the question's own page";

function afterO(focus: string): Difference {
  return {
    threads: { focus, picked: "Hold", priority: PRIORITY, shows: "question" },
    why: `${OPENED_BY_O}, on which 2 sets the issue's priority and picks nothing, and n opens nothing`,
  };
}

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
    inbox: at("message", "row message", { reply: TYPED }),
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
    differs: {
      threads: { focus: "row message" },
      why: "with the focus on nothing j in the tab puts the focus on the row it opens, where the Inbox leaves it on nothing",
    },
    inbox: at("message", "nothing", { reply: TYPED, search: SEARCHED }),
    name: "j with the focus on nothing",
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
    act: press("3"),
    inbox: at("question", "answer box", { picked: "Other", search: SEARCHED }),
    name: "3 on the row of the question, which has two options",
  },
  {
    act: press("Escape"),
    inbox: at("question", "row question", { picked: "Other", search: SEARCHED }),
    name: "Escape from the answer box after Other",
  },
  {
    act: tabInto("message"),
    inbox: at("question", "inside row message", { picked: "Other", search: SEARCHED }),
    name: "Tab into the message's row",
  },
  {
    act: press("Escape"),
    inbox: at("question", "row message", { picked: "Other", search: SEARCHED }),
    name: "Escape onto the message's row, which is not open",
  },
  {
    act: press("1"),
    differs: {
      threads: { picked: "Other", priority: 1 },
      why: "1 on an ordinary row that is not open sets the issue's priority in the tab and keeps the open question's pick, where the Inbox picks option 1 of the open question",
    },
    inbox: at("question", "row message", { picked: "Ship", search: SEARCHED }),
    name: "1 on the message's row with the question open and Other picked",
  },
  { act: priorityBack, name: "the issue's priority set back by its API" },
  { act: showMore, name: "a click on Show more" },
  { act: narrow, name: "the window narrowed to 800 px" },
  {
    act: clickBack,
    inbox: at("none", "row question", { search: SEARCHED }),
    name: "a click on Back to the list",
  },
  {
    act: press("2"),
    differs: OPENED_BY_DIGIT,
    inbox: at("none", "nothing", { picked: "Hold", search: SEARCHED, shows: "question" }),
    name: "2 on the question's row in the single list",
  },
  {
    act: press("1"),
    differs: OPENED_BY_DIGIT,
    inbox: at("none", "nothing", { picked: "Ship", search: SEARCHED, shows: "question" }),
    name: "1 in the question that 2 opened",
  },
  {
    act: clickBack,
    inbox: at("none", "row question", { search: SEARCHED }),
    name: "a click on Back to the list from the question",
  },
  {
    act: press("o"),
    differs: { threads: { focus: "open thread", shows: "question" }, why: OPENED_BY_O },
    inbox: at("none", "elsewhere: main", { picked: "Ship" }),
    name: "o on the question's row in the single list",
  },
  {
    act: press("2"),
    differs: afterO("open thread"),
    inbox: at("none", "elsewhere: main", { picked: "Ship", priority: 2 }),
    name: "2 in the question that o opened",
  },
  {
    act: press("n"),
    differs: afterO("dialog Decline to answer"),
    inbox: at("none", "elsewhere: main", { picked: "Ship", priority: 2 }),
    name: "n in the question that o opened",
  },
  {
    act: press("Escape"),
    differs: afterO("open thread"),
    inbox: at("none", "elsewhere: main", { picked: "Ship", priority: 2 }),
    name: "Escape from Decline to answer",
  },
];

const COPIED = "1: dispatch://ISSUE/ask/question";

const AFTER_MESSAGE = [
  "clock",
  "checkpoint",
  ...Array.from({ length: 12 }, (_, index) => `root ${index + 1}`),
];

const SINGLE: readonly Step[] = [
  { act: press("j"), inbox: at("none", "row note"), name: "j in the single list" },
  { act: press("j"), inbox: at("none", "row question"), name: "j to the question below it" },
  { act: press("j"), inbox: at("none", "row message"), name: "j to the message" },
  { act: press("k"), inbox: at("none", "row question"), name: "k back to the question" },
  {
    act: press("h"),
    inbox: at("none", "snooze", { shows: "question" }),
    name: "h on the question's row",
  },
  { act: press("Escape"), inbox: at("none", "row question"), name: "Escape from the Snooze" },
  {
    act: press("y"),
    differs: {
      threads: { focus: "open thread" },
      why: "y on a question's row in the single list opens the question, and the tab then holds the focus in the open question, where the Inbox has the focus on nothing",
    },
    inbox: at("none", "nothing", { copied: COPIED, shows: "question" }),
    name: "y on the question's row",
  },
  {
    act: press("Enter"),
    inbox: at("none", "answer box", { copied: COPIED, shows: "question" }),
    name: "Enter in the question that y opened",
  },
  {
    act: press("Escape"),
    inbox: at("none", "answer box", { copied: COPIED, shows: "question" }),
    name: "Escape in the answer box",
  },
  {
    act: clickBack,
    inbox: at("none", "row question", { copied: COPIED }),
    name: "a click on Back to the list from the question",
  },
  {
    act: press("j"),
    inbox: at("none", "row message", { copied: COPIED }),
    name: "j to the message again",
  },
  {
    act: press("Enter"),
    inbox: at("none", "open thread", { copied: COPIED, shows: "message" }),
    name: "Enter on the message's row",
  },
  ...AFTER_MESSAGE.map((shows, index) => ({
    act: press("j"),
    inbox: at("none", "open thread", { copied: COPIED, shows }),
    name: `j ${index + 1} in the open thread, to ${shows}`,
  })),
  {
    act: clickNext,
    inbox: at("none", "next item", { copied: COPIED, shows: "root 13" }),
    name: "a click on Next item",
  },
  {
    act: press("j"),
    inbox: at("none", "next item", { copied: COPIED, shows: "root 14" }),
    name: "j with the focus on Next item",
  },
  {
    act: press("Escape"),
    differs: {
      threads: { inView: true },
      why: "Escape from Next item goes back as the back arrow does, and the tab then shows the row it focuses whole in the list, where the Inbox leaves that row out of view",
    },
    inbox: at("none", "row root 14", { copied: COPIED, inView: false }),
    name: "Escape from Next item onto the open thread's row",
  },
  {
    act: press("r"),
    inbox: at("none", "reply box", { copied: COPIED, shows: "root 14" }),
    name: "r on the row",
  },
  {
    act: type(TYPED),
    inbox: at("none", "reply box", { copied: COPIED, reply: TYPED, shows: "root 14" }),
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
  await patchIssue(seeded.key, { priority: PRIORITY });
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
    return seen === undefined ? undefined : { ...seen, ...compared[index]?.differs?.threads };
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
    const why = compared[index]?.differs?.why;
    expect(
      threads.readings[index],
      `${index + 1}. ${seen.step}: the Threads tab beside the Inbox${why === undefined ? "" : `, except that ${why}`} (${threads.stopped ?? "walked"})`
    ).toEqual({ reading: threadsTarget(index), step: seen.step });
  }
  expect(threads.stopped, "the Threads tab's walk stopped").toBeUndefined();
}

// SLOW(>=2s): it seeds 52 threads and walks the Inbox and the Threads tab through 50 presses and clicks each at 1440 px.
test("beside the list the Threads tab answers the Inbox's keys press for press: j, k, the arrows, l, h, n, Escape, r, Enter, f, a search that hides the open thread, a caret in a box that types the letters, 3 picks Other, and in the single list 2 and o open the question, a digit picks and n declines; the differences are j with the focus on nothing, 1 on another row while a question is open, and where a digit or o leaves the focus", async ({
  browser,
}, testInfo) => {
  await compareWalks(browser, testInfo, BESIDE, 1440);
});

// SLOW(>=2s): it seeds 52 threads and walks the Inbox and the Threads tab through 31 presses and clicks each at 800 px.
test("in the single list the Threads tab answers the Inbox's keys press for press: j and k move the focus, h, y opens the question, Enter into its answer box, j through fourteen open threads, j with the focus on Next item keeps it there, Escape onto the row, and r", async ({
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
  await expect(
    threadsRow(page, seeded.rows.question),
    "after the reload the list drew no row for the open question, so j has no row to move from"
  ).toHaveAttribute("data-inbox-selected", "true");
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
  const reply = threadsPane(page).getByRole("textbox", { name: "Reply" });
  const search = page.locator(THREADS.root).locator("[data-control='search-box']");
  await expect(reply).toBeVisible();
  await page.keyboard.press("r");
  await expect(reply, "r put no caret in the clock's reply box").toBeFocused();
  await page.keyboard.type(draft);
  await expect(reply).toHaveValue(draft);
  await clickWords("clock")(page, THREADS, seeded);
  await page.keyboard.press("f");
  await expect(search, "f put no caret in the search box").toBeFocused();
  await page.keyboard.type("checkpoints");
  await expect
    .poll(() => firstRows(page, THREADS, 3), "the search for checkpoints left only the checkpoint")
    .toEqual([seeded.rows.checkpoint]);
  await page.keyboard.press("Escape");
  await expect
    .poll(
      async () => (await readingOf(page, THREADS, seeded)).focus,
      `Escape from a search that hid the open thread, with the rows ${(await firstRows(page, THREADS, 3)).join(", ")} drawn`
    )
    .toBe("row checkpoint");
  await expect(threadsPane(page).getByText(WORDS.clock).first()).toBeVisible();
  const loads: string[] = [];
  page.on("request", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
      loads.push(request.url());
    }
  });
  const origin = await page.evaluate(() => performance.timeOrigin);
  const searched = `${threadsAt(seeded.key, seeded.ids.checkpoint)}&q=checkpoints`;
  await page.keyboard.press("o");
  await expectAt(page, searched);
  await expect(threadsPane(page).getByText(WORDS.checkpoint).first()).toBeVisible();
  await expect(
    threadsRow(page, seeded.rows.checkpoint),
    "o on a row that was not open moved the focus off it"
  ).toBeFocused();
  const steps = await page.evaluate(() => history.length);
  await page.keyboard.press("o");
  await nextFrames(page);
  await sleep(300);
  await expectAt(page, searched);
  expect(await page.evaluate(() => history.length), "o on the open thread navigated").toBe(steps);
  await expect(threadsRow(page, seeded.rows.checkpoint)).toBeFocused();
  expect(loads, "o loaded a page").toEqual([]);
  expect(await page.evaluate(() => performance.timeOrigin), "o reloaded the page").toBe(origin);
  await page.keyboard.press("f");
  await expect(search, "f put no caret in the search box").toBeFocused();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("Backspace");
  await expect
    .poll(() => firstRows(page, THREADS, 4), "the cleared search brought the list back")
    .toEqual(seeded.first);
  await page.keyboard.press("Escape");
  await expect(threadsRow(page, seeded.rows.checkpoint)).toBeFocused();
  await page.keyboard.press("k");
  await expectAt(page, threadsAt(seeded.key, seeded.ids.clock));
  await expect(
    reply,
    "the half-written reply of the clock was lost after o to another thread and back"
  ).toHaveValue(draft);

  await page.keyboard.press("f");
  await expect(search, "f put no caret in the search box").toBeFocused();
  await page.keyboard.type("atomic");
  await expect
    .poll(() => firstRows(page, THREADS, 3), "the search for atomic left only the question")
    .toEqual([seeded.rows.question]);
  await page.keyboard.press("Escape");
  await expect(threadsRow(page, seeded.rows.question)).toBeFocused();
  await expectAt(page, `${threadsAt(seeded.key, seeded.ids.clock)}&q=atomic`);
  await page.keyboard.press("o");
  await expectAt(page, `${threadsAt(seeded.key, seeded.ids.question)}&q=atomic`);
  await expect(threadsPane(page).locator("[data-ask-answer]").first()).toBeVisible();
  await nextFrames(page);
  await expect(
    threadsRow(page, seeded.rows.question),
    "o on a question beside another open thread moved the focus off its row"
  ).toBeFocused();
  await page.keyboard.press("Enter");
  await expect
    .poll(
      async () => (await readingOf(page, THREADS, seeded)).focus,
      "Enter on the question that o opened put no caret in its answer box"
    )
    .toBe("answer box");
  expect(loads, "o or Enter on the question loaded a page").toEqual([]);
  expect(
    await page.evaluate(() => performance.timeOrigin),
    "o or Enter on the question reloaded the page"
  ).toBe(origin);

  const far = (
    await sql(
      `select id from comments where issue_key = ${sqlLiteral(seeded.key)} and body = 'Mirror root 48'`
    )
  ).trim();
  await page.goto(threadsAt(seeded.key, far));
  await expect(threadsPane(page).getByText("Mirror reply 48").first()).toBeVisible();
  await expect(threadsRow(page, replyRowId(far)), "the list draws the far thread").toHaveCount(0);
  await expect(reply).toBeVisible();
  await page.keyboard.press("r");
  await expect(reply, "r put no caret in the reply box of the far thread").toBeFocused();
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
  const origin = await page.evaluate(() => performance.timeOrigin);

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
    if (name !== "question") continue;
    await page.keyboard.press("Enter");
    await expectAt(page, threadsAt(seeded.key, seeded.ids.question));
    await expect
      .poll(
        async () => (await readingOf(page, THREADS, seeded)).focus,
        `Enter on the question's row put no caret in its answer box at ${width} px`
      )
      .toBe("answer box");
    await clickBack(page, THREADS, seeded);
    await expectAt(page, threadsAt(seeded.key));
    await expect(
      threadsRow(page, seeded.rows.question),
      `Back to the list did not land on the question's row at ${width} px`
    ).toBeFocused();
  }
  expect(
    await page.evaluate(() => performance.timeOrigin),
    "o, Enter or Escape reloaded the page"
  ).toBe(origin);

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

// SLOW(>=2s): it seeds four threads, loads the Threads tab twice and presses the issue page's keys on two of its tabs.
test("on the Threads tab y on the question's row with nothing open copies the question's address and opens it, e, s and l away from the list and the open thread keep the issue page's meaning, 1 on a control of the tab's head sets the priority, and on the Conversation tab after the Threads tab j and f leave the address and the hidden tab alone", async ({
  context,
  page,
}) => {
  const seeded = await seed({ more: false });
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(threadsAt(seeded.key));
  await expect.poll(() => firstRows(page, THREADS, seeded.first.length)).toEqual(seeded.first);
  await page.keyboard.press("f");
  await page.keyboard.press("Escape");
  await expect(threadsRow(page, seeded.rows.question)).toBeFocused();
  await expect(threadsPane(page)).toHaveCount(0);
  await page.keyboard.press("y");
  await expectAt(page, threadsAt(seeded.key, seeded.ids.question));
  await expect(threadsPane(page).getByText(WORDS.question).first()).toBeVisible();
  await expect
    .poll(
      () => page.evaluate(() => navigator.clipboard.readText()),
      "y on the question's row did not copy the question's address"
    )
    .toBe(`dispatch://${seeded.key}/ask/${seeded.ids.question}`);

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

  await page.locator(THREADS.root).locator("[data-control='search-box']").click();
  await page.keyboard.press("Tab");
  await expect
    .poll(
      async () => (await readingOf(page, THREADS, seeded)).focus,
      "Tab from the search box did not reach a control outside the list and the open thread"
    )
    .toMatch(/^elsewhere: /);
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
  await expect(panel.locator("[data-inbox-row]")).toHaveCount(seeded.first.length);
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

const ESCAPE_PLACES = ["the Inbox page", "the Inbox drawer", "the Threads tab"] as const;

type EscapePlace = (typeof ESCAPE_PLACES)[number];

type EscapeControl = "the box" | "Send";

interface EscapeReading {
  readonly control: EscapeControl;
  readonly drawer: "open" | "closed";
  readonly focus: string;
  readonly place: EscapePlace;
  readonly thread: "open" | "closed";
  readonly width: number;
  readonly words: string;
}

async function openClockThread(page: Page, place: EscapePlace, seeded: Seeded): Promise<Locator> {
  if (place === "the Inbox page") {
    await page.goto("/");
    await expect(rowIn(page, INBOX, seeded.rows.clock)).toBeVisible();
    await selectRow(page, seeded.rows.clock);
    return page.locator(INBOX.pane).first().getByRole("textbox", { name: "Reply" });
  }
  if (place === "the Inbox drawer") {
    await page.goto("/agents");
    await peekTrigger(page).click();
    return drawer(page)
      .locator(`[data-inbox-row="${seeded.rows.clock}"]`)
      .getByRole("textbox", { name: "Reply" });
  }
  await page.goto(threadsAt(seeded.key, seeded.ids.clock));
  return page.locator(THREADS.pane).getByRole("textbox", { name: "Reply" });
}

async function steadyReading<T>(page: Page, read: () => Promise<T>): Promise<T> {
  const deadline = Date.now() + SETTLE_MS;
  let last = await read();
  while (Date.now() < deadline) {
    await nextFrames(page);
    await sleep(150);
    const again = await read();
    if (isDeepStrictEqual(again, last)) return again;
    last = again;
  }
  return last;
}

async function afterEscape(
  page: Page,
  box: Locator,
  rowId: string,
  at: Pick<EscapeReading, "control" | "place" | "width">
): Promise<EscapeReading> {
  const reading = await steadyReading(page, async () => {
    const focus = await page.evaluate((row) => {
      const active = document.activeElement;
      if (active === null || active === document.body || active === document.documentElement) {
        return "nothing";
      }
      if (active instanceof HTMLTextAreaElement) return "the box";
      if (active.matches("button[type='submit']")) return "Send";
      if (active.getAttribute("data-inbox-row") === row) return "the thread's row";
      const named = active.getAttribute("aria-label") ?? active.textContent ?? "";
      return `${active.tagName.toLowerCase()} ${named.trim().slice(0, 40)}`;
    }, rowId);
    const shown = await box.isVisible();
    return {
      ...at,
      drawer: (await drawer(page).isVisible()) ? ("open" as const) : ("closed" as const),
      focus,
      thread: shown ? ("open" as const) : ("closed" as const),
      words: shown ? await box.inputValue() : "",
    };
  });
  if (reading.thread === "open" || reading.focus !== "the thread's row") return reading;
  await page.keyboard.press("Enter");
  await expect(box, `Enter on the thread's row opened it again in ${at.place}`).toBeVisible();
  return { ...reading, words: await box.inputValue() };
}

function escapeLeaves(
  place: EscapePlace,
  width: number,
  control: EscapeControl,
  words: string
): EscapeReading {
  const single = place !== "the Inbox drawer" && width < 1024;
  return {
    control,
    drawer: place === "the Inbox drawer" ? "open" : "closed",
    focus: single && control === "the box" ? "the box" : "the thread's row",
    place,
    thread: single && control === "Send" ? "closed" : "open",
    width,
    words,
  };
}

// SLOW(>=2s): it seeds four threads and opens one in three places at each of three widths.
test("Escape in the reply box of a thread, and on its Send, takes one step and keeps the words: on the Inbox page and the Threads tab beside the list, and in the Inbox drawer, it goes to the thread's row and the drawer stays open; in the single layout the box keeps the caret and Send goes back to the list @phone", async ({
  isMobile,
  page,
}) => {
  test.setTimeout(180_000);
  const seeded = await seed({ more: false });
  await holdReadMarks(page);
  const widths = isMobile ? [page.viewportSize()?.width ?? 0] : [1440, 800, 390];
  const readings: EscapeReading[] = [];
  const expected: EscapeReading[] = [];
  for (const width of widths) {
    if (!isMobile) await page.setViewportSize({ height: 900, width });
    for (const place of ESCAPE_PLACES) {
      const words = `kept at ${width} in ${place}`;
      const box = await openClockThread(page, place, seeded);
      await expect(box, `the reply box of the thread in ${place} at ${width} px`).toBeVisible();
      await box.click();
      await page.keyboard.press("ControlOrMeta+a");
      await page.keyboard.type(words);
      await page.keyboard.press("Escape");
      readings.push(
        await afterEscape(page, box, seeded.rows.clock, { control: "the box", place, width })
      );
      expected.push(escapeLeaves(place, width, "the box", words));
      await box.locator("xpath=ancestor::form[1]").locator("button[type='submit']").focus();
      await page.keyboard.press("Escape");
      readings.push(
        await afterEscape(page, box, seeded.rows.clock, { control: "Send", place, width })
      );
      expected.push(escapeLeaves(place, width, "Send", words));
    }
  }
  console.log(`where one Escape leaves the reader: ${JSON.stringify(readings, null, 2)}`);
  expect(readings).toEqual(expected);
});
