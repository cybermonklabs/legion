/** @stack real
 *  Scratch probe (INFRA-9221): is the Inbox and an issue's Threads one list with one reading pane?
 *  Every row measures one point in one caller and writes what it saw as a line of JSON. */

import { appendFileSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";

import type { Browser, BrowserContext, Page, WebSocketRoute } from "@playwright/test";

import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createNamedVersion,
  createProject,
  editArtifact,
  editAsk,
  getArtifact,
  getAsk,
  getInbox,
  listComments,
  listIssueMessages,
  markThreadRead,
  patchIssue,
} from "./api";
import { setDefaultFont } from "./default-font";
import { asSession, OTHER_SESSION, THREAD_SESSION } from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import { isLiveSocketUrl } from "./live-socket-watch";
import { resetDatabase } from "./reset";
import { navigateInApp } from "./sends";
import { expect, test } from "./test";
import { asUser, signIn } from "./users";

const OUTPUTS = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
const OUT =
  process.env.LISTPANE_OUT ?? (OUTPUTS === undefined ? undefined : `${OUTPUTS}/listpane.jsonl`);
const HEAD = "914b36d809b1";
const FAULT = "";
const PICK = "P12 o font 20 .*Threads";
const WIDE = { height: 900, width: 1440 } as const;
const NARROW = { height: 900, width: 800 } as const;

const WORDS = {
  decision1: "Which mirror restarts first after the outage?",
  decision2: "Who closes the second replay window?",
  text1: "Is ninety seconds long enough for the drain?",
  text2: "Should the snapshot wait for the auditor?",
  specDecision: "Which team owns the rollout calendar?",
  specText: "Does the calendar count public holidays?",
  question: "Ship the atomic checkpoint writer today?",
  message: "Is the ledger copy for the restart test rebuilt?",
  comment: "Should each mirror keep a clock of its own?",
  second: "Who signs the rollout of the second mirror?",
} as const;
type Name = keyof typeof WORDS;
const NAMES = Object.keys(WORDS) as Name[];

const QUOTE = {
  text1: "drains for ninety seconds before it stops",
  text2: "hands the snapshot to the auditor at noon",
  specText: "publishes the calendar every quarter",
} as const;

const PLACE: Record<string, string> = {
  decision1: WORDS.decision1,
  decision2: WORDS.decision2,
  text1: QUOTE.text1,
  text2: QUOTE.text2,
  specDecision: WORDS.specDecision,
  specText: QUOTE.specText,
};

const notes = (from: number, count: number, what: string) =>
  Array.from({ length: count }, (_, index) => [
    `${what} note ${from + index}: the ledger and the mirror each keep a clock of their own.`,
    "",
  ]).flat();

const decision = (id: string, question: string, options: readonly string[]) => [
  `:::ask{#${id} urgency="med" multiple="false" state="open"}`,
  question,
  "",
  ...options.map((option) => `- ${option}`),
  ":::",
  "",
];

const FIRST_EDITION = "This is the first edition of the plan.";
const SECOND_EDITION = "This is the second edition of the plan.";

const PLAN = [
  "# Replay plan",
  "",
  FIRST_EDITION,
  "",
  ...notes(1, 25, "Plan"),
  ...decision("plan-first", WORDS.decision1, ["The ledger mirror", "The audit mirror"]),
  ...notes(26, 25, "Plan"),
  `The mirror ${QUOTE.text1}.`,
  "",
  ...notes(51, 25, "Plan"),
  ...decision("plan-second", WORDS.decision2, ["The day shift", "The night shift"]),
  ...notes(76, 25, "Plan"),
  `The operator ${QUOTE.text2}.`,
  "",
  ...notes(101, 25, "Plan"),
].join("\n");

const SPEC = [
  "# Rollout spec",
  "",
  ...notes(1, 25, "Spec"),
  ...decision("spec-first", WORDS.specDecision, ["Team north", "Team south"]),
  ...notes(26, 25, "Spec"),
  `The office ${QUOTE.specText}.`,
  "",
  ...notes(51, 25, "Spec"),
].join("\n");

interface Seeded {
  readonly ids: Record<Name, string>;
  readonly key: string;
  readonly names: Record<string, string>;
  readonly planId: string;
  readonly planSlug: string;
}

const seconds = (limit: number, what: string) => ({
  intervals: [100, 200, 300, 500],
  message: what,
  timeout: limit * 1000,
});

async function seed({
  asks = true,
  fillers = 0,
  second = false,
}: {
  asks?: boolean;
  fillers?: number;
  second?: boolean;
} = {}): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Mirror catch-up after a restart",
    ...(asks ? { spec: SPEC } : {}),
  });
  await patchIssue(issue.key, { assignee: "alice", priority: 3 });
  const ids = {} as Record<Name, string>;
  const names: Record<string, string> = {};
  const note = (name: string, id: string) => {
    names[id] = name;
    if (NAMES.includes(name as Name)) ids[name as Name] = id;
  };
  const thread = async (
    name: string,
    root: string,
    reply: string,
    anchor?: { artifact: string; quote: string }
  ) => {
    const head = await createComment(issue.key, {
      body: root,
      ...(anchor === undefined ? {} : { anchor }),
    });
    await createComment(issue.key, { body: reply, reply_to: head.id }, asSession());
    note(name, head.id);
  };
  let planId = "";
  let planSlug = "";
  if (asks) {
    const { artifact } = await createIssueArtifact(issue.key, { content: PLAN, name: "plan.md" });
    planId = artifact.id;
    planSlug = artifact.slug;
    const blocks: Record<string, Name> = {
      "plan-first": "decision1",
      "plan-second": "decision2",
      "spec-first": "specDecision",
    };
    await expect
      .poll(async () => {
        for (const row of (await getInbox({ login: "alice" })) as readonly {
          block_id?: string | null;
          id: string;
          question?: string;
        }[]) {
          const byWords = NAMES.find((name) => row.question === WORDS[name]);
          const name = blocks[row.block_id ?? ""] ?? byWords;
          if (name !== undefined) note(name, row.id);
        }
        return Object.values(blocks).filter((name) => ids[name] === undefined);
      }, seconds(40, "the server lists the three decisions"))
      .toEqual([]);
    await thread("specText", WORDS.specText, "It counts them.", {
      artifact: "spec",
      quote: QUOTE.specText,
    });
    await thread("text1", WORDS.text1, "Yes, the drain took forty.", {
      artifact: planSlug,
      quote: QUOTE.text1,
    });
    await thread("text2", WORDS.text2, "No, the auditor reads a copy.", {
      artifact: planSlug,
      quote: QUOTE.text2,
    });
  }
  await thread("comment", WORDS.comment, "A clock of its own, one each.");
  const head = await createMessage(issue.key, { body: WORDS.message });
  await createMessage(
    issue.key,
    { body: "Rebuilt, and it matches the live digest.", in_reply_to: head.id },
    asSession()
  );
  note("message", head.id);
  for (let index = 1; index <= fillers; index += 1) {
    await thread(
      `filler${index}`,
      `Filler thread number ${index} of the mirror log?`,
      `Filler answer number ${index}.`
    );
  }
  if (asks) {
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: WORDS.question },
      asSession()
    );
    note("question", ask.id);
  }
  if (second) {
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Anna" }, { label: "Bert" }], question: WORDS.second },
      asSession()
    );
    note("second", ask.id);
  }
  return { ids, key: issue.key, names, planId, planSlug };
}

interface Caller {
  readonly address: (seeded: Seeded, name?: string) => string;
  readonly label: string;
  readonly newPage: boolean;
  /** The reader stores no choice of the Conversation, as in production; else "today" is stored. */
  readonly production?: boolean;
  /** What each address of the issue carries, so the reader stays in one kind of issue page. */
  readonly query?: string;
}

const ASKS: readonly string[] = ["decision1", "decision2", "specDecision", "question", "second"];

const idOf = (seeded: Seeded, name: string) =>
  Object.entries(seeded.names).find(([, each]) => each === name)?.[0] ?? "";

const threadsAddress = (seeded: Seeded, name?: string) =>
  name === undefined
    ? `/issues/${seeded.key}/threads?threads=1`
    : `/issues/${seeded.key}/threads/${idOf(seeded, name)}?threads=1`;

const ONE_PAGE = "conversation=tree&issue_page=new";

/** An address of the issue as this caller opens it. */
const within = (caller: Caller, path: string) =>
  caller.query === undefined ? path : `${path}${path.includes("?") ? "&" : "?"}${caller.query}`;

const CALLERS: Record<string, Caller> = {
  inbox: {
    address: (seeded, name) =>
      name === undefined
        ? "/?assignee=everyone"
        : `/?item=${encodeURIComponent(`${ASKS.includes(name) ? "" : "reply:"}${idOf(seeded, name)}`)}&assignee=everyone`,
    label: "Inbox",
    newPage: true,
  },
  inboxold: {
    address: (seeded, name) => CALLERS.inbox?.address(seeded, name) ?? "/",
    label: "Inbox, today's issue page",
    newPage: false,
  },
  new: { address: threadsAddress, label: "Threads, new page", newPage: true },
  old: { address: threadsAddress, label: "Threads, today's page", newPage: false },
  /** What a person gets who stored nothing and wrote nothing into the address. */
  inboxplain: {
    address: (seeded, name) => CALLERS.inbox?.address(seeded, name) ?? "/",
    label: "Inbox, nothing chosen",
    newPage: false,
    production: true,
  },
  plain: {
    address: (seeded, name) => threadsAddress(seeded, name).replace(/\?threads=1$/, ""),
    label: "Threads, nothing chosen",
    newPage: false,
    production: true,
  },
  /** The address itself asks for the page here; no choice is stored. */
  one: {
    address: (seeded, name) => `${threadsAddress(seeded, name)}&${ONE_PAGE}`,
    label: "Threads, one page",
    newPage: false,
    query: ONE_PAGE,
  },
};

/** The old view of the new issue page has no j, k or o: its rows of part C would say nothing. */
const NEW_PAGE_HAS_KEYS = ("no") === "yes";

const chosen = ("plain,inboxplain").split(",").map((name) => {
  const caller = CALLERS[name];
  if (caller === undefined) throw new Error(`no caller ${name}`);
  return caller;
});

/** The callers that stand on an issue's page. */
const pages = chosen.filter((each) => !each.label.startsWith("Inbox"));

interface Row {
  readonly bottom: number;
  readonly focused: boolean;
  readonly name: string;
  readonly selected: boolean;
  readonly top: number;
}

interface Spot {
  readonly bottom: number;
  readonly covered: boolean;
  readonly inWindow: boolean;
  readonly top: number;
}

interface Look {
  readonly at: string;
  readonly document: string;
  readonly documentPlaces: Record<string, Spot>;
  readonly focus: string;
  /** Names of the questions and comments whose words stand in the window outside list and pane. */
  readonly outline: readonly string[];
  readonly listDrawn: boolean;
  readonly listTop: number;
  readonly pane: boolean;
  readonly rows: readonly Row[];
  readonly selected: string;
  readonly shown: string;
  readonly typed: string;
}

function look(page: Page, seeded: Seeded): Promise<Look> {
  return page.evaluate(
    ({ names, place, words }) => {
      const drawn = (element: Element) =>
        element.getClientRects().length > 0 &&
        getComputedStyle(element).visibility !== "hidden" &&
        element.closest("[inert]") === null;
      const bare = (id: string) => id.replace(/^(reply|agent):/, "");
      const named = (id: string) => names[bare(id)] ?? bare(id);
      const rowBoxes = [
        ...document.querySelectorAll("main [data-inbox-row], main [data-thread-row]"),
      ].filter(
        (row) => drawn(row) && row.parentElement?.closest("[data-inbox-row],[data-thread-row]") == null
      );
      const active = document.activeElement;
      const isPane = (element: Element) => drawn(element);
      const panes = [
        ...document.querySelectorAll(
          "[data-testid='inbox-reading-view'], [data-testid='inbox-pane'], [data-issue-threads-pane], [data-thread-main]"
        ),
      ].filter(isPane);
      const pane = panes.find((each) => !panes.some((other) => other !== each && other.contains(each)));
      const rows = rowBoxes.map((row) => {
        const id = row.getAttribute("data-inbox-row") ?? row.getAttribute("data-thread-row") ?? "";
        return {
          focused: active !== null && row.contains(active),
          name: named(id),
          selected:
            row.getAttribute("data-inbox-selected") === "true" ||
            row.querySelector("[aria-current='true'],[aria-current='page']") !== null,
          bottom: Math.round(row.getBoundingClientRect().bottom),
          top: Math.round(row.getBoundingClientRect().top),
        };
      });
      const selected =
        rows
          .filter((row) => row.selected)
          .map((row) => row.name)
          .join(" and ") || "none";
      const first = rowBoxes[0];
      let scroller = first?.parentElement ?? null;
      while (scroller !== null) {
        const overflow = getComputedStyle(scroller).overflowY;
        if (/auto|scroll/.test(overflow) && scroller.scrollHeight > scroller.clientHeight + 1) break;
        scroller = scroller.parentElement;
      }
      const listTop = Math.round(scroller?.scrollTop ?? window.scrollY);
      const paneText = pane?.textContent ?? "";
      const marked = (() => {
        if (pane === undefined) return undefined;
        const scope = pane.parentElement ?? pane;
        const record = pane.querySelector("[data-thread-record]");
        if (record !== null) return named(record.getAttribute("data-thread-record") ?? "");
        const reading =
          pane.closest("[data-inbox-reading-row]") ?? scope.querySelector("[data-inbox-reading-row]");
        if (reading !== null && drawn(reading)) {
          return named(reading.getAttribute("data-inbox-reading-row") ?? "");
        }
        const card = pane.querySelector("article[data-inbox-thread-card]");
        const thread = card?.getAttribute("data-inbox-thread-card") ?? "";
        if (thread !== "") return named(thread);
        return undefined;
      })();
      const byWords = Object.entries({
        ...words,
        ...Object.fromEntries(
          Object.values(names)
            .filter((name) => name.startsWith("filler"))
            .map((name) => [name, `Filler thread number ${name.slice(6)} of the mirror log?`])
        ),
      })
        .filter(([, text]) => paneText.includes(text))
        .map(([name]) => name);
      const shown =
        pane === undefined
          ? "none"
          : (marked ??
            (byWords.length === 1
              ? byWords[0]
              : byWords.includes(selected)
                ? selected
                : byWords.join(" and ")) ??
            "") || "a pane with no thread";
      const roots = [...document.querySelectorAll(".ProseMirror")].filter(
        (root) =>
          drawn(root) &&
          !panes.some((each) => each.contains(root)) &&
          /(Plan|Spec) note \d+:/.test(root.textContent ?? "")
      );
      const places: Record<
        string,
        { bottom: number; covered: boolean; inWindow: boolean; top: number }
      > = {};
      for (const [name, text] of Object.entries(place)) {
        for (const root of roots) {
          const boxes = [...root.querySelectorAll("*")].filter((each) =>
            (each.textContent ?? "").includes(text)
          );
          const box = boxes.at(-1);
          if (box === undefined) continue;
          const walker = document.createTreeWalker(box, NodeFilter.SHOW_TEXT);
          const texts: Text[] = [];
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            texts.push(node as Text);
          }
          const from = texts.map((node) => node.data).join("").indexOf(text);
          const range = document.createRange();
          let seen = 0;
          for (const node of texts) {
            const end = seen + node.data.length;
            if (from >= seen && from < end) range.setStart(node, from - seen);
            if (from + text.length > seen && from + text.length <= end) {
              range.setEnd(node, from + text.length - seen);
            }
            seen = end;
          }
          const rect = range.getBoundingClientRect();
          const hit = document.elementFromPoint(rect.left + 4, rect.top + Math.min(8, rect.height / 2));
          const inWindow = rect.height > 0 && rect.top >= 0 && rect.bottom <= innerHeight;
          places[name] = {
            bottom: Math.round(rect.bottom),
            covered: inWindow && (hit === null || !(root.contains(hit) || hit.contains(root))),
            inWindow,
            top: Math.round(rect.top),
          };
          break;
        }
      }
      const focus = (() => {
        if (active === null || active === document.body || active === document.documentElement) {
          return "nothing";
        }
        const row = active.closest("[data-inbox-row],[data-thread-row]");
        if (row !== null && rowBoxes.includes(row)) {
          const id = row.getAttribute("data-inbox-row") ?? row.getAttribute("data-thread-row") ?? "";
          return `row ${named(id)}`;
        }
        if (pane?.contains(active)) {
          if (active.matches("[data-ask-answer]")) return "answer box";
          if (active.matches("textarea")) return "reply box";
          if (active.matches("input[type='radio'],input[type='checkbox']")) return "an option";
          return "open thread";
        }
        if (active.closest(".ProseMirror") !== null) return "document";
        const label = active.getAttribute("aria-label") ?? active.textContent ?? "";
        return `elsewhere: ${active.tagName.toLowerCase()} ${label.trim().slice(0, 40)}`;
      })();
      const typed = [...(pane?.querySelectorAll("textarea") ?? [])]
        .map((box) => box.value)
        .filter((value) => value !== "")
        .join(" | ");
      return {
        at: `${location.pathname}${location.search}${location.hash}`,
        document: roots
          .map((root) => (/(Plan|Spec) note/.exec(root.textContent ?? "")?.[1] ?? "") + " document")
          .join(" and "),
        documentPlaces: places,
        focus,
        listDrawn: rowBoxes.length > 0,
        listTop,
        outline: Object.entries(words)
          .filter(([, text]) =>
            [...document.querySelectorAll("main *")].some((each) => {
              if (!(each.textContent ?? "").includes(text)) return false;
              if ([...each.children].some((child) => (child.textContent ?? "").includes(text))) {
                return false;
              }
              if (rowBoxes.some((row) => row.contains(each)) || pane?.contains(each)) return false;
              const rect = each.getBoundingClientRect();
              return drawn(each) && rect.height > 0 && rect.top >= 0 && rect.bottom <= innerHeight;
            })
          )
          .map(([name]) => name),
        pane: pane !== undefined,
        rows,
        selected,
        shown,
        typed,
      };
    },
    { names: seeded.names, place: PLACE, words: WORDS as Record<string, string> }
  );
}

/** Reads until the page has looked the same for 700 ms, at most `limit` ms. */
async function settled(page: Page, seeded: Seeded, limit = 12_000): Promise<Look> {
  const end = Date.now() + limit;
  let last = await look(page, seeded).catch(() => undefined);
  let since = Date.now();
  while (Date.now() < end) {
    await sleep(150);
    const next = await look(page, seeded).catch(() => undefined);
    if (next === undefined || JSON.stringify(next) !== JSON.stringify(last)) {
      last = next;
      since = Date.now();
      continue;
    }
    const something = next.listDrawn || next.pane || next.document !== "";
    if (something && Date.now() - since >= 700) return next;
  }
  if (last === undefined) throw new Error("the page could not be read");
  return last;
}

async function until(
  page: Page,
  seeded: Seeded,
  limit: number,
  holds: (seen: Look) => boolean
): Promise<Look> {
  const end = Date.now() + limit;
  let seen = await settled(page, seeded, 2_000);
  while (!holds(seen) && Date.now() < end) {
    await sleep(150);
    seen = await look(page, seeded).catch(() => seen);
  }
  return holds(seen) ? settled(page, seeded, 3_000) : seen;
}

type Verdict = boolean | "UNKNOWN";

function report(line: {
  readonly caller: string;
  readonly holds: Verdict;
  readonly note?: string;
  readonly part: string;
  readonly point: number;
  readonly seen: unknown;
  readonly width: number | string;
}): void {
  const text = JSON.stringify({ head: HEAD, ...(FAULT === "" ? {} : { fault: FAULT }), ...line });
  if (OUT !== undefined) appendFileSync(OUT, `${text}\n`);
  console.log(`[listpane] ${text}`);
  expect
    .soft(line.holds, `point ${line.point}, ${line.part}, ${line.caller}, ${line.width} px`)
    .toBe(true);
}

const brief = (seen: Look) => ({
  at: seen.at,
  document: seen.document,
  first: seen.rows[0]?.name ?? "no row",
  focus: seen.focus,
  list: seen.listDrawn,
  selected: seen.selected,
  shown: seen.shown,
});

async function reader(
  browser: Browser,
  caller: Caller,
  size: { height: number; width: number },
  prepare?: (context: BrowserContext, page: Page) => Promise<void>
): Promise<{ context: BrowserContext; page: Page }> {
  const context =
    caller.production === true ? await browser.newContext() : await asUser(browser, "alice");
  if (caller.production === true) await signIn(context, "alice", { conversation: "rule" });
  if (caller.newPage) await withIssuePage(context, "alice");
  if (FAULT !== "") {
    await context.addInitScript((fault) => {
      try {
        localStorage.setItem("listpane.fault", fault);
      } catch {}
    }, FAULT);
  }
  const page = await context.newPage();
  await page.setViewportSize(size);
  await prepare?.(context, page);
  return { context, page };
}

const WIDTHS = [
  { name: "wide", size: WIDE },
  { name: "narrow", size: NARROW },
] as const;

const rowAt = (page: Page, seeded: Seeded, name: string) => {
  const id = idOf(seeded, name);
  return page
    .locator(
      `main [data-inbox-row="${id}"], main [data-inbox-row="reply:${id}"], main [data-thread-row="${id}"]`
    )
    .first();
};

async function clickRow(page: Page, seeded: Seeded, name: string): Promise<void> {
  await rowAt(page, seeded, name).locator("time").first().click({ timeout: 8_000 });
}

/** Brings the reader to a row as a person does: with `j`, from the row before it. Falls back to a
 *  click, and says so, where `j` does not move. */
async function goTo(
  page: Page,
  seeded: Seeded,
  name: string,
  wide: boolean
): Promise<{ by: string; seen: Look }> {
  let seen = await settled(page, seeded);
  const at = seen.rows.findIndex((row) => row.name === name);
  if (at === -1) return { by: "the row is not in the list", seen };
  const reached = (now: Look) =>
    wide ? now.selected === name || now.shown === name : now.focus === `row ${name}`;
  if (wide) {
    const before = seen.rows[at - 1]?.name;
    if (before !== undefined && seen.selected !== before) {
      await clickRow(page, seeded, before);
      await settled(page, seeded, 3_000);
    }
    if (!reached(await look(page, seeded))) await page.keyboard.press("j");
    seen = await until(page, seeded, 3_000, reached);
  } else {
    for (let press = 0; press <= at + 1; press += 1) {
      seen = await look(page, seeded);
      if (reached(seen)) break;
      const focus = seen.focus;
      await page.keyboard.press("j");
      await sleep(60);
      if (press > 1 && (await look(page, seeded)).focus === focus) break;
    }
    seen = await settled(page, seeded, 3_000);
  }
  if (reached(seen)) return { by: "j", seen };
  if (!wide) {
    await rowAt(page, seeded, name)
      .locator("a, [tabindex]")
      .or(rowAt(page, seeded, name))
      .first()
      .focus()
      .catch(() => undefined);
    return { by: "focus set by the probe, j did not move", seen: await settled(page, seeded, 3_000) };
  }
  await clickRow(page, seeded, name);
  return { by: "click, j did not move", seen: await until(page, seeded, 3_000, reached) };
}

const inPlace = (seen: Look, name: string) => {
  const spot = seen.documentPlaces[name];
  return spot?.inWindow === true && !spot.covered;
};

const placesIn = (seen: Look) =>
  Object.fromEntries(
    Object.entries(seen.documentPlaces).map(([name, spot]) => [
      name,
      `${spot.top}..${spot.bottom}${spot.inWindow ? " in the window" : ""}${spot.covered ? ", covered" : ""}`,
    ])
  );

interface LateDocuments {
  readonly held: () => number;
  readonly on: () => void;
}

async function lateDocuments(page: Page): Promise<LateDocuments> {
  let late = false;
  let held = 0;
  await page.route(/\/api\/v[12]\/artifacts\//, async (route) => {
    if (late && route.request().method() === "GET") {
      held += 1;
      await sleep(2_000);
    }
    await route.continue().catch(() => undefined);
  });
  await page.routeWebSocket(/\/ws\/doc\//, (socket) => {
    const server = socket.connectToServer();
    if (!late) return;
    held += 1;
    const open = sleep(2_000);
    server.onMessage(async (message) => {
      await open;
      try {
        socket.send(message);
      } catch {}
    });
  });
  return { held: () => held, on: () => (late = true) };
}

test.setTimeout(240_000);
test.describe.configure({ mode: "parallel", retries: 0 });

/** One row of the probe. LISTPANE_PICK, a pattern over the titles, leaves the others out. */
function row(title: string, body: (fixtures: { browser: Browser }) => Promise<void>): void {
  if (new RegExp(PICK).test(title)) test(title, async ({ browser }) => body({ browser }));
}

for (const caller of chosen) {
  // ---------------------------------------------------------------- 1: the first item
  row(`P1 wide ${caller.label}`, async ({ browser }) => {
    const seeded = await seed();
    const { context, page } = await reader(browser, caller, WIDE);
    const say = (part: string, holds: Verdict, seen: unknown) =>
      report({ caller: caller.label, holds, part, point: 1, seen, width: WIDE.width });
    try {
      await page.goto(caller.address(seeded));
      const arrived = await settled(page, seeded);
      const first = arrived.rows[0]?.name;
      say(
        "first row shown at once",
        first === undefined ? "UNKNOWN" : arrived.shown === first && arrived.selected === first,
        brief(arrived)
      );

      const conversation = `/issues/${seeded.key}/conversation`;
      await page.goto(within(caller, conversation));
      await page.waitForTimeout(1_500);
      await navigateInApp(page, caller.address(seeded));
      await settled(page, seeded);
      await page.goBack();
      await page.waitForTimeout(1_500);
      const left = await page.evaluate(() => location.pathname);
      say("Back leaves the page in one step", left === conversation, { after_back: left });

      await page.goto(caller.address(seeded, "comment"));
      const linked = await until(page, seeded, 8_000, (seen) => seen.shown === "comment");
      say("a link to a thread goes before the first row", linked.shown === "comment", brief(linked));

      await clickRow(page, seeded, "message");
      const clicked = await until(page, seeded, 5_000, (seen) => seen.shown === "message");
      await navigateInApp(page, within(caller, conversation));
      await page.waitForTimeout(1_500);
      await page.goBack();
      const back = await until(page, seeded, 8_000, (seen) => seen.shown === "message");
      say(
        "Back shows the thread that was open",
        clicked.shown !== "message" ? "UNKNOWN" : back.shown === "message",
        brief(back)
      );
    } finally {
      await context.close();
    }
  });

  row(`P1 narrow ${caller.label}`, async ({ browser }) => {
    const seeded = await seed();
    const { context, page } = await reader(browser, caller, NARROW);
    const say = (part: string, holds: Verdict, seen: unknown) =>
      report({ caller: caller.label, holds, part, point: 1, seen, width: NARROW.width });
    try {
      await page.goto(caller.address(seeded));
      const arrived = await settled(page, seeded);
      say(
        "the list stands alone",
        !arrived.listDrawn ? "UNKNOWN" : arrived.shown === "none",
        brief(arrived)
      );
      await page.setViewportSize(WIDE);
      const wide = await settled(page, seeded);
      say(
        "made wide: the first row is shown",
        wide.rows[0] === undefined ? "UNKNOWN" : wide.shown === wide.rows[0].name,
        brief(wide)
      );
      await page.setViewportSize(NARROW);
      const again = await settled(page, seeded);
      say(
        "made narrow again: the list stands alone",
        again.listDrawn && again.shown === "none",
        brief(again)
      );
      await page.goto(caller.address(seeded, "comment"));
      const linked = await until(page, seeded, 8_000, (seen) => seen.shown === "comment");
      say(
        "a link to a thread shows the thread in place of the list",
        linked.shown === "comment" && !linked.listDrawn,
        brief(linked)
      );
    } finally {
      await context.close();
    }
  });

  // ---------------------------------------------------------------- 2: o
  for (const { name: width, size } of WIDTHS) {
    const wide = width === "wide";
    for (const late of [false, true]) {
      row(`P2 ${width}${late ? " late" : ""} ${caller.label}`, async ({ browser }) => {
        // Threads draws 20 rows at first; 9 and 10 make 19, so each target has a row.
        const seeded = await seed({ fillers: 10 });
        const targets: readonly Name[] = late
          ? ["decision2", "text2"]
          : ["decision1", "decision2", "text1", "text2", "specDecision", "specText"];
        for (const target of targets) {
          let hold: LateDocuments | undefined;
          const { context, page } = await reader(browser, caller, size, async (_, each) => {
            if (late) hold = await lateDocuments(each);
          });
          const say = (part: string, holds: Verdict, seen: unknown) =>
            report({
              caller: caller.label,
              holds,
              part: `${part}: ${target}${late ? ", document 2 s late" : ""}`,
              point: 2,
              seen,
              width: size.width,
            });
          try {
            await page.goto(caller.address(seeded));
            const { by, seen: before } = await goTo(page, seeded, target, wide);
            const ready = wide ? before.shown === target : before.focus === `row ${target}`;
            if (!ready) {
              say("o opens the document at the place", "UNKNOWN", {
                by,
                ...brief(before),
                rows: before.rows.map((each) => each.name),
              });
              continue;
            }
            hold?.on();
            const pressed = Date.now();
            await page.keyboard.press("o");
            const landed = await until(page, seeded, late ? 12_000 : 8_000, (seen) =>
              inPlace(seen, target)
            );
            const took = Date.now() - pressed;
            await sleep(1_500);
            const later = await look(page, seeded);
            const others = Object.keys(later.documentPlaces).filter(
              (name) => name !== target && inPlace(later, name)
            );
            say("o opens the document at the place", inPlace(landed, target) && inPlace(later, target), {
              at: later.at,
              by,
              document: later.document || "no document drawn",
              focus: later.focus,
              held: hold?.held(),
              list: later.listDrawn,
              ms: took,
              on_the_page_without_document:
                later.document === "" ? { focus: later.focus, in_window: later.outline } : undefined,
              others_in_window: others,
              places: placesIn(later),
              shown: later.shown,
            });
            if (later.at === before.at) {
              say("Back: same thread, same place", "UNKNOWN", { why: "o left the page where it was" });
              continue;
            }
            await page.goBack();
            const back = await until(page, seeded, 8_000, (seen) =>
              wide ? seen.shown === target : seen.focus === `row ${target}`
            );
            const spot = (seen: Look) => seen.rows.find((row) => row.name === target);
            const top = (seen: Look) => spot(seen)?.top;
            const moved = Math.abs((top(back) ?? 9_999) - (top(before) ?? -9_999));
            // A row that stood partly outside the window may come back whole.
            const whole = (seen: Look) =>
              (spot(seen)?.top ?? -1) >= 0 && (spot(seen)?.bottom ?? 9_999) <= size.height;
            const inItsPlace = moved <= 2 || (!whole(before) && whole(back));
            say(
              "Back: same thread, same place",
              (wide ? back.shown === target : back.shown === "none" && back.listDrawn) && inItsPlace,
              {
                ...brief(back),
                list_top: [before.listTop, back.listTop],
                row_top: [top(before), top(back)],
                row_whole: [whole(before), whole(back)],
                thread_as_before: wide ? back.shown === target : back.shown === "none",
                focus: [before.focus, back.focus],
              }
            );
            say(
              "Back: the focus is on the row it was on",
              before.focus.startsWith("row ") ? back.focus === before.focus : "UNKNOWN",
              { focus: [before.focus, back.focus] }
            );
          } finally {
            await context.close();
          }
        }
      });
    }

    row(`P2 ${width} no document ${caller.label}`, async ({ browser }) => {
      const seeded = await seed();
      for (const target of ["question", "message", "comment"] as const) {
        const { context, page } = await reader(browser, caller, size);
        try {
          await page.goto(caller.address(seeded));
          const { by, seen: before } = await goTo(page, seeded, target, wide);
          const ready = wide ? before.shown === target : before.focus === `row ${target}`;
          await page.keyboard.press("o");
          await sleep(2_500);
          const after = await look(page, seeded);
          const stays =
            after.at === before.at &&
            after.shown === before.shown &&
            after.listDrawn === before.listDrawn &&
            after.focus === before.focus;
          const inInbox = caller.label.startsWith("Inbox");
          const leaves = after.at.startsWith(`/issues/${seeded.key}`);
          report({
            caller: caller.label,
            holds: !ready ? "UNKNOWN" : stays || (inInbox && leaves),
            part: `o on an item in no document: ${target}`,
            point: 2,
            seen: {
              by,
              after: brief(after),
              before: brief(before),
              does: stays ? "nothing" : leaves && inInbox ? "opens the item's issue" : "something",
            },
            width: size.width,
          });
        } finally {
          await context.close();
        }
      }
    });
  }

  // ---------------------------------------------------------------- 3: Enter and Escape
  for (const { name: width, size } of WIDTHS) {
    const wide = width === "wide";
    row(`P3 ${width} ${caller.label}`, async ({ browser }) => {
      const seeded = await seed();
      const { context, page } = await reader(browser, caller, size);
      const say = (part: string, holds: Verdict, seen: unknown) =>
        report({ caller: caller.label, holds, part, point: 3, seen, width: size.width });
      try {
        await page.goto(caller.address(seeded));
        const { by, seen: before } = await goTo(page, seeded, "question", wide);
        await page.keyboard.press("Enter");
        const entered = await until(page, seeded, 5_000, (seen) => seen.focus === "answer box");
        say(
          "Enter on an open question puts the cursor in the answer box",
          entered.shown === "question" && entered.focus === "answer box",
          { by, before: brief(before), ...brief(entered) }
        );
        if (wide) return;
        say(
          "the thread stands in place of the list",
          entered.shown === "question" && !entered.listDrawn,
          brief(entered)
        );
        await page.goto(caller.address(seeded));
        const message = await goTo(page, seeded, "message", false);
        await page.keyboard.press("Enter");
        const open = await until(page, seeded, 5_000, (seen) => seen.shown === "message");
        say(
          "Enter shows a thread in place of the list",
          open.shown === "message" && !open.listDrawn,
          { by: message.by, ...brief(open) }
        );
        await page.keyboard.press("Escape");
        const closed = await until(
          page,
          seeded,
          5_000,
          (seen) => seen.listDrawn && seen.focus === "row message"
        );
        say(
          "Escape brings the list back, focus on the row",
          open.shown !== "message"
            ? "UNKNOWN"
            : closed.listDrawn && closed.shown === "none" && closed.focus === "row message",
          brief(closed)
        );
      } finally {
        await context.close();
      }
    });
  }

  // ---------------------------------------------------------------- 5: a row that changes
  for (const { name: width, size } of WIDTHS) {
    const wide = width === "wide";
    row(`P5 ${width} ${caller.label}`, async ({ browser }) => {
      for (const where of ["on the row", "typing in the answer box"] as const) {
        if (!wide && where === "on the row") continue;
        await test.step(where, async () => {
          await resetDatabase();
          const seeded = await seed();
          const { context, page } = await reader(browser, caller, size);
          try {
            await page.goto(caller.address(seeded));
            await goTo(page, seeded, "question", wide);
            if (where !== "on the row") {
              await page.keyboard.press("Enter");
              await until(page, seeded, 4_000, (seen) => seen.focus === "answer box");
              const box = page.locator("[data-ask-answer]").first();
              if ((await look(page, seeded)).focus !== "answer box") {
                await box.click({ timeout: 4_000 }).catch(() => undefined);
              }
              await page.keyboard.type("half an answer");
            }
            const before = await settled(page, seeded, 3_000);
            await answerAsk(
              seeded.ids.question,
              { expected_edited_at: null, selected: ["Hold"] },
              { login: "bob" }
            );
            await sleep(4_000);
            const after = await settled(page, seeded, 4_000);
            const typing = where !== "on the row";
            const neighbour = before.rows[before.rows.findIndex((row) => row.name === "question") + 1];
            const place = after.focus !== "nothing" || before.focus === "nothing";
            report({
              caller: caller.label,
              holds:
                before.shown !== "question" || (typing && before.typed === "")
                  ? "UNKNOWN"
                  : (after.shown === "question" ||
                      (!typing && after.shown === (neighbour?.name ?? "none"))) &&
                    place,
              part: `answered by another reader, focus ${where}`,
              point: 5,
              seen: {
                after: { ...brief(after), typed: after.typed },
                before: { ...brief(before), typed: before.typed },
                row_still_listed: after.rows.some((row) => row.name === "question"),
              },
              width: size.width,
            });
            if (typing) {
              // The card replaces the answer box with the words that were not sent, so the whole
              // open page is read: on the page now, after a reload, and where the page shows them.
              const kept = () =>
                page.evaluate((text) => {
                  const fields = [...document.querySelectorAll("textarea, input")].filter((each) =>
                    (each as HTMLInputElement).value.includes(text)
                  );
                  if (fields.length > 0) return "in a field";
                  const drawn = [...document.querySelectorAll("main *")].filter(
                    (each) =>
                      (each.textContent ?? "").includes(text) &&
                      ![...each.children].some((child) => (child.textContent ?? "").includes(text)) &&
                      each.getClientRects().length > 0
                  );
                  const first = drawn[0];
                  if (first === undefined) return "nowhere";
                  return `as text: ${(first.parentElement?.textContent ?? "").slice(0, 160)}`;
                }, "half an answer");
              const now = await kept();
              await page.goto(
                `/issues/CORE-1/threads/${seeded.ids.question}?threads=1`
              );
              const shownAgain = await until(
                page,
                seeded,
                8_000,
                (seen) => seen.shown === "question"
              );
              const later = await kept();
              const sayWords = (part: string, where: string, ready = true) =>
                report({
                  caller: caller.label,
                  holds: before.typed === "" || !ready ? "UNKNOWN" : where !== "nowhere",
                  part: `answered by another reader while I type: my words ${part}`,
                  point: 5,
                  seen: { shown: after.shown, where },
                  width: size.width,
                });
              sayWords("are still on the page", now);
              sayWords(
                "are there after a fresh load of the thread",
                later,
                shownAgain.shown === "question"
              );
            }
          } finally {
            await context.close();
          }
        });
      }
      if (!wide) return;
      await test.step("read elsewhere", async () => {
        await resetDatabase();
        const seeded = await seed();
        const { context, page } = await reader(browser, caller, size, async (_, each) => {
          await each.route(/\/api\/v1\/me\/(threads\/[^/]+|inbox)\/read$/, () => undefined);
        });
        try {
          await page.goto(caller.address(seeded));
          await goTo(page, seeded, "message", wide);
          const before = await settled(page, seeded, 3_000);
          await markThreadRead(seeded.ids.message, new Date().toISOString(), { login: "alice" });
          await sleep(4_000);
          const after = await settled(page, seeded, 4_000);
          await page.keyboard.press("j");
          const next = await settled(page, seeded, 3_000);
          const following = before.rows[before.rows.findIndex((row) => row.name === "message") + 1];
          report({
            caller: caller.label,
            holds:
              before.shown !== "message"
                ? "UNKNOWN"
                : after.shown === "message" &&
                  after.focus === before.focus &&
                  (following === undefined || next.shown === following.name),
            part: "read elsewhere, then j",
            point: 5,
            seen: {
              after: brief(after),
              before: brief(before),
              expected_next: following?.name,
              next: brief(next),
              row_still_listed: after.rows.some((row) => row.name === "message"),
            },
            width: size.width,
          });
        } finally {
          await context.close();
        }
      });
    });
  }

  // ---------------------------------------------------------------- 6: drafts
  for (const { name: width, size } of WIDTHS) {
    const wide = width === "wide";
    row(`P6 ${width} ${caller.label}`, async ({ browser }) => {
      const seeded = await seed();
      const { context, page } = await reader(browser, caller, size);
      const DRAFT = "a half written reply";
      const say = (part: string, seen: Look, ready = true) =>
        report({
          caller: caller.label,
          holds: !ready ? "UNKNOWN" : seen.typed.includes(DRAFT),
          part: `the typed reply is kept after ${part}`,
          point: 6,
          seen: { ...brief(seen), ...(part === "j and k" ? { j_before_typing: moves } : {}), typed: seen.typed },
          width: size.width,
        });
      let moves = "not tried";
      const reopen = async (name: Name) => {
        const now = await look(page, seeded);
        if (now.shown !== name) {
          if (!now.listDrawn) await page.keyboard.press("Escape");
          await settled(page, seeded, 3_000);
          await clickRow(page, seeded, name).catch(() => undefined);
        }
        return until(page, seeded, 5_000, (seen) => seen.shown === name && seen.typed !== "");
      };
      try {
        await page.goto(caller.address(seeded, "text2"));
        await until(page, seeded, 8_000, (seen) => seen.shown === "text2");
        const panes =
          "[data-testid='inbox-reading-view'], [data-testid='inbox-pane'], [data-issue-threads-pane], [data-thread-main]";
        if (wide) {
          await page.keyboard.press("j");
          const moved = await settled(page, seeded, 3_000);
          moves = `${moved.shown}, focus on ${moved.focus}`;
          if (moved.shown !== "text2") {
            await page.keyboard.press("k");
            await until(page, seeded, 3_000, (seen) => seen.shown === "text2");
          }
        }
        const box = page.locator(panes).locator("textarea:not([data-ask-answer]):visible").first();
        await box.click({ timeout: 8_000 });
        await page.keyboard.type(DRAFT);
        const typed = await settled(page, seeded, 3_000);
        const ready = typed.typed.includes(DRAFT);
        if (!ready) return say("typing (the probe could not type)", typed, false);
        await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());

        if (wide) {
          await page.keyboard.press("j");
          const j = await settled(page, seeded, 3_000);
          await page.keyboard.press("k");
          const k = await until(page, seeded, 4_000, (seen) => seen.typed !== "");
          if (j.shown === "text2") {
            // j moves nothing while the words stand in the box: then a click is the way to leave.
            say("j and k", j, j.typed.includes(DRAFT));
            await clickRow(page, seeded, "message");
            await settled(page, seeded, 3_000);
            say("a click on another row and back", await reopen("text2"));
          } else say("j and k", k);
        } else {
          await page.keyboard.press("j");
          await settled(page, seeded, 3_000);
          say("j, and the thread opened again", await reopen("text2"));
        }

        await reopen("text2");
        await page.setViewportSize(wide ? NARROW : WIDE);
        say("a change of width", await until(page, seeded, 4_000, (seen) => seen.typed !== ""));
        await page.setViewportSize(size);
        say("the width changed back", await until(page, seeded, 4_000, (seen) => seen.typed !== ""));

        await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
        const before = await reopen("text2");
        await page.keyboard.press("o");
        await sleep(2_500);
        const away = await look(page, seeded);
        if (away.at !== before.at) {
          await page.goBack();
          await until(page, seeded, 8_000, (seen) => seen.shown === "text2");
          say("o and Back", await reopen("text2"));
        } else {
          say("o and Back (o did not leave)", away, false);
        }

        await navigateInApp(page, `/issues/${seeded.key}/conversation`);
        await page.waitForTimeout(1_500);
        await page.goBack();
        say("another page and Back", await until(page, seeded, 8_000, (seen) => seen.typed !== ""));
      } finally {
        await context.close();
      }
    });
  }

  // ---------------------------------------------------------------- 7: read state
  for (const { name: width, size } of WIDTHS) {
    const wide = width === "wide";
    row(`P7 ${width} ${caller.label}`, async ({ browser }) => {
      const seeded = await seed({ asks: false, fillers: 4 });
      const { context, page } = await reader(browser, caller, size);
      const marks: string[] = [];
      let issueMarks = 0;
      page.on("request", (request) => {
        if (request.method() === "GET") return;
        const path = new URL(request.url()).pathname;
        const one = /\/me\/threads\/([^/]+)\/read$/.exec(path)?.[1];
        if (one !== undefined) marks.push(seeded.names[decodeURIComponent(one)] ?? one);
        else if (/\/me\/issues\/[^/]+\/state$/.test(path)) issueMarks += 1;
      });
      const since = () => marks.splice(0);
      try {
        await page.goto(caller.address(seeded));
        const arrived = await settled(page, seeded);
        await sleep(4_000);
        const byArrival = since();
        await page.keyboard.press("j");
        await settled(page, seeded, 3_000);
        await sleep(3_000);
        const afterJ = await look(page, seeded);
        const byJ = since();
        await page.keyboard.press("o");
        await sleep(3_500);
        const afterO = await look(page, seeded);
        const byO = since();
        report({
          caller: caller.label,
          holds: wide
            ? JSON.stringify(byArrival) === JSON.stringify([arrived.rows[0]?.name])
            : byArrival.length === 0 && byJ.length === 0,
          part: wide
            ? "the first showing marks the first thread and no other"
            : "the list alone and j mark nothing",
          point: 7,
          seen: {
            issue_marks: issueMarks,
            marked_by_arrival: byArrival,
            marked_by_j: byJ,
            marked_by_o: byO,
            shown_on_arrival: arrived.shown,
            shown_after_j: afterJ.shown,
            shown_after_o: afterO.shown,
          },
          width: size.width,
        });
      } finally {
        await context.close();
      }
    });
  }

  // ---------------------------------------------------------------- 8: one component
  row(`P8 ${caller.label}`, async ({ browser }) => {
    const seeded = await seed();
    const { context, page } = await reader(browser, caller, WIDE);
    try {
      await page.goto(caller.address(seeded, "comment"));
      await until(page, seeded, 8_000, (seen) => seen.shown === "comment");
      const parts = await page.evaluate(() => {
        const count = (selector: string) =>
          [...document.querySelectorAll(selector)].filter((each) => each.getClientRects().length > 0)
            .length;
        return {
          divider: count("[data-testid='inbox-pane-divider']"),
          other_pane: count("[data-thread-main]"),
          other_rows: count("[data-thread-row]"),
          pane: count("[data-testid='inbox-pane']"),
          rows: count("main [data-inbox-row]"),
        };
      });
      report({
        caller: caller.label,
        holds:
          parts.rows > 0 &&
          parts.pane === 1 &&
          parts.divider === 1 &&
          parts.other_rows === 0 &&
          parts.other_pane === 0,
        part: "the page draws the shared rows, pane and divider, and no second kind",
        point: 8,
        seen: parts,
        width: WIDE.width,
      });
    } finally {
      await context.close();
    }
  });
}

// ------------------------------------------------------------------ 8: no second copy on the page
interface Copies {
  readonly at: string;
  readonly lists: readonly string[];
  readonly panes: readonly string[];
  readonly rows_twice: readonly string[];
  readonly trees: readonly string[];
}

/** Every outline, list of threads and reading pane in the page, each with whether it is drawn. */
function copies(page: Page): Promise<Copies> {
  return page.evaluate(() => {
    const drawn = (element: Element) =>
      element.getClientRects().length > 0 && getComputedStyle(element).visibility !== "hidden";
    const outer = (selector: string) =>
      [...document.querySelectorAll(selector)].filter(
        (each) => each.parentElement?.closest(selector) == null
      );
    const line = (kind: string, each: Element) =>
      `${drawn(each) ? "drawn" : "hidden"} ${kind} "${each.getAttribute("aria-label") ?? ""}"`;
    const rows = outer("[data-inbox-row], [data-thread-row]");
    const ids = rows
      .filter(drawn)
      .map((each) => each.getAttribute("data-inbox-row") ?? each.getAttribute("data-thread-row") ?? "");
    // Two rows are of one list when the same row parent, or that parent's list, holds both.
    const holders = new Set(
      rows.map(
        (each) =>
          each.parentElement?.closest("[role='list'],[role='listbox'],[role='grid'],[role='feed'],[data-testid]") ??
          each.parentElement ??
          each
      )
    );
    return {
      at: `${location.pathname}${location.search}`,
      lists: [...holders].map(
        (each) =>
          `${line(each.getAttribute("data-testid") ?? each.getAttribute("role") ?? each.tagName.toLowerCase(), each)} ${each.querySelectorAll("[data-inbox-row]").length} shared rows, ${each.querySelectorAll("[data-thread-row]").length} other rows`
      ),
      panes: [
        ...outer("[data-testid='inbox-pane'], [data-testid='inbox-reading-view']").map((each) =>
          line("shared pane", each)
        ),
        ...outer("[data-thread-main]").map((each) => line("other pane", each)),
      ],
      rows_twice: ids.filter((id, index) => ids.indexOf(id) !== index),
      trees: outer("[role='tree'], [data-conversation-tree]").map((each) =>
        line(
          each.matches("[data-tree-view]")
            ? `tree view ${each.getAttribute("data-tree-view")}`
            : each.matches("[data-conversation-tree]")
              ? "conversation tree"
              : "other tree",
          each
        )
      ),
    };
  });
}

for (const caller of pages) {
  for (const { name: width, size } of WIDTHS) {
    row(`P8 second copies ${width} ${caller.label}`, async ({ browser }) => {
      const seeded = await seed();
      const { context, page } = await reader(browser, caller, size);
      const shown = (list: readonly string[]) => list.filter((each) => each.startsWith("drawn"));
      try {
        const base = `/issues/${seeded.key}`;
        const views = [
          within(caller, `${base}/conversation`),
          within(caller, `${base}/spec`),
          within(caller, `${base}/plan`),
          within(caller, `${base}/decisions`),
          within(caller, `${base}/verification`),
          caller.address(seeded),
          caller.address(seeded, "comment"),
          within(caller, `${base}/artifacts`),
          within(caller, `${base}/artifacts/${seeded.planSlug}`),
          within(caller, `${base}/conversation`),
        ];
        let first = true;
        for (const view of views) {
          // One page load, then moves inside it: a panel left mounted stays in the count.
          if (first) await page.goto(view);
          else await navigateInApp(page, view);
          first = false;
          await page.waitForTimeout(3_500);
          const seen = await copies(page);
          const threads = view.includes("/threads");
          const open = view.includes(`/threads/`);
          const most =
            shown(seen.trees).length <= 1 &&
            shown(seen.lists).length <= 1 &&
            shown(seen.panes).length <= 1 &&
            seen.rows_twice.length === 0;
          const least =
            !threads ||
            (width === "wide"
              ? shown(seen.lists).length === 1 && shown(seen.panes).length === 1
              : shown(open ? seen.panes : seen.lists).length === 1);
          report({
            caller: caller.label,
            holds: !least ? "UNKNOWN" : most,
            part: `at most one outline, one list and one pane: ${view.replace(base, "").split("?")[0]?.replace(seeded.ids.comment ?? "-", "<comment>")}`,
            point: 8,
            seen,
            width: size.width,
          });
        }
        // The count can say two: a copy put into the page is counted.
        await page.evaluate(() => {
          const tree = [...document.querySelectorAll("[role='tree'], [data-conversation-tree]")].find(
            (each) => each.getClientRects().length > 0
          );
          tree?.after(tree.cloneNode(true));
        });
        const doubled = await copies(page);
        report({
          caller: caller.label,
          holds: shown(doubled.trees).length === 0 ? "UNKNOWN" : shown(doubled.trees).length === 2,
          part: "control: an outline copied into the page is counted",
          point: 8,
          seen: doubled.trees,
          width: size.width,
        });
      } finally {
        await context.close();
      }
    });
  }
}

// ------------------------------------------------------------------ 10: what each view offers
interface Offer {
  readonly at: string;
  readonly controls: readonly string[];
  readonly focus: string;
  readonly items: readonly string[];
}

/** The seeded items whose words the view draws, and every control in it, Details left out. */
function offer(page: Page, seeded: Seeded): Promise<Offer> {
  return page.evaluate(
    ({ names, words }) => {
      const root = document.querySelector("main") ?? document.body;
      const inDetails = (each: Element) =>
        each.closest("aside, [data-testid='issue-margin'], [aria-label='Details']") !== null;
      const drawn = (each: Element) =>
        each.getClientRects().length > 0 &&
        getComputedStyle(each).visibility !== "hidden" &&
        each.closest("[inert]") === null &&
        !inDetails(each);
      const known = [...Object.values(words)].sort((one, two) => two.length - one.length);
      const named = (each: Element) => {
        let name =
          each.getAttribute("aria-label") ??
          each.getAttribute("placeholder") ??
          each.getAttribute("title") ??
          (each as HTMLElement).innerText ??
          "";
        for (const word of known) name = name.split(word).join("<item>");
        return name
          .replace(/\s+/g, " ")
          .replace(/\b\d+\b/g, "N")
          .trim()
          .slice(0, 70);
      };
      const controls = new Map<string, number>();
      for (const each of document.querySelectorAll(
        "button, a[href], textarea, input, select, [role='button'], [role='switch'], [role='tab'], [role='menuitem'], [role='treeitem'], [role='option'], [contenteditable='true']"
      )) {
        if (!root.contains(each) && each.closest("[role='dialog'],[role='menu']") === null) continue;
        if (!drawn(each)) continue;
        const role = each.getAttribute("role") ?? each.tagName.toLowerCase();
        const line = `${role} "${role === "treeitem" ? "<row>" : named(each)}"`;
        controls.set(line, (controls.get(line) ?? 0) + 1);
      }
      const active = document.activeElement;
      return {
        at: `${location.pathname}${location.search}${location.hash}`,
        controls: [...controls].map(([line, count]) => (count > 1 ? `${line} x${count}` : line)).sort(),
        focus:
          active === null || active === document.body
            ? "nothing"
            : `${active.getAttribute("role") ?? active.tagName.toLowerCase()} "${named(active)}"`,
        items: Object.entries(words)
          .filter(([, text]) =>
            [...root.querySelectorAll("*")].some(
              (each) =>
                drawn(each) &&
                [...each.childNodes].some(
                  (node) => node.nodeType === Node.TEXT_NODE && (node as Text).data.includes(text)
                )
            )
          )
          .map(([name]) => name)
          .filter((name) => Object.values(names).includes(name)),
      };
    },
    { names: seeded.names, words: WORDS as Record<string, string> }
  );
}

for (const caller of pages) {
  for (const { name: width, size } of WIDTHS) {
    row(`P10 offers ${width} ${caller.label}`, async ({ browser }) => {
      const seeded = await seed();
      const { context, page } = await reader(browser, caller, size);
      const base = `/issues/${seeded.key}`;
      const slug = caller.label.replace(/\W+/g, "-");
      const shoot = (name: string) =>
        page
          .screenshot({ path: test.info().outputPath(`${slug}-${width}-${name}.png`) })
          .catch(() => undefined);
      const say = (part: string, seen: Offer) =>
        report({
          caller: caller.label,
          holds: seen.controls.length === 0 ? "UNKNOWN" : true,
          part,
          point: 10,
          seen,
          width: size.width,
        });
      try {
        const views: Record<string, string> = {
          conversation: `${base}/conversation`,
          spec: `${base}/spec`,
          plan: `${base}/plan`,
          decisions: `${base}/decisions`,
          verification: `${base}/verification`,
          "the address of a question": `${base}/asks/${seeded.ids.question}`,
          "the address of a comment": `${base}/comments/${seeded.ids.comment}`,
          "the address of a comment on text": `${base}/comments/${seeded.ids.text1}`,
          "the address of a message": `${base}/messages/${seeded.ids.message}`,
        };
        for (const [name, path] of Object.entries(views)) {
          await page.goto(within(caller, path));
          await page.waitForTimeout(4_000);
          say(`offers: ${name}`, await offer(page, seeded));
          await shoot(name.replaceAll(" ", "-"));
        }
        // The row of the question chosen in the Conversation: what it offers there.
        await page.goto(within(caller, `${base}/conversation`));
        await page.waitForTimeout(3_000);
        const words = page.locator("main").getByText(WORDS.question, { exact: false }).first();
        await words.click({ timeout: 5_000 }).catch(() => undefined);
        await page.waitForTimeout(1_000);
        say("offers: conversation, the question pressed", await offer(page, seeded));
        await shoot("question-pressed");
        await page.keyboard.press("Escape");
        // The page's own list of its keys.
        await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
        await page.keyboard.press("?");
        await page.waitForTimeout(1_000);
        const keys = await page.evaluate(() =>
          [...document.querySelectorAll("[role='dialog']")]
            .filter((each) => each.getClientRects().length > 0)
            .map((each) => (each as HTMLElement).innerText.replace(/\n+/g, " | "))
            .join(" || ")
        );
        await shoot("keys");
        report({
          caller: caller.label,
          holds: keys === "" ? "UNKNOWN" : true,
          part: "offers: the list of keys on ?",
          point: 10,
          seen: { keys: keys.slice(0, 6_000) },
          width: size.width,
        });
      } finally {
        await context.close();
      }
    });
  }
}

// ------------------------------------------------------------------ 12: o in a large browser font
interface Landed {
  readonly block: readonly [number, number];
  readonly block_hidden_points: number;
  readonly block_points: number;
  readonly covered_by: readonly string[];
  readonly free_from: number;
  readonly words: readonly [number, number];
  readonly words_hidden_points: number;
  readonly words_points: number;
}

/** Where the words of a place stand in the drawn document, and the whole block that holds them (the
 *  question with its options, or the paragraph of the quote). A point is hidden when it lies outside the
 *  window or another element is drawn over it. `free_from` is the lowest edge of what covers the block
 *  from above, such as the page's head. */
function landedAt(page: Page, words: string): Promise<Landed | undefined> {
  return page.evaluate((text) => {
    const drawn = (each: Element) => each.getClientRects().length > 0 && each.closest("[inert]") === null;
    const root = [...document.querySelectorAll(".ProseMirror")].find(
      (each) =>
        drawn(each) &&
        /(Plan|Spec) note \d+:/.test(each.textContent ?? "") &&
        each.closest(
          "[data-testid='inbox-reading-view'], [data-testid='inbox-pane'], [data-issue-threads-pane], [data-thread-main]"
        ) === null
    );
    if (root === undefined) return undefined;
    const holder = [...root.querySelectorAll("*")]
      .filter((each) => (each.textContent ?? "").includes(text))
      .at(-1);
    if (holder === undefined) return undefined;
    let block: Element = holder;
    while (block.parentElement !== null && block.parentElement !== root) block = block.parentElement;
    const walker = document.createTreeWalker(holder, NodeFilter.SHOW_TEXT);
    const nodes: Text[] = [];
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) nodes.push(node as Text);
    const from = nodes.map((node) => node.data).join("").indexOf(text);
    const range = document.createRange();
    let seen = 0;
    for (const node of nodes) {
      const end = seen + node.data.length;
      if (from >= seen && from < end) range.setStart(node, from - seen);
      if (from + text.length > seen && from + text.length <= end) range.setEnd(node, from + text.length - seen);
      seen = end;
    }
    const by = new Map<string, number>();
    let free = 0;
    const hiddenAt = (x: number, y: number) => {
      if (y < 0 || y > innerHeight || x < 0 || x > innerWidth) return true;
      const hit = document.elementFromPoint(x, y);
      if (hit !== null && (root.contains(hit) || hit.contains(root))) return false;
      const named = hit?.closest("[data-testid],[aria-label],[role]");
      const name =
        named?.getAttribute("data-testid") ??
        named?.getAttribute("aria-label") ??
        named?.getAttribute("role") ??
        hit?.tagName ??
        "nothing";
      by.set(name, (by.get(name) ?? 0) + 1);
      return true;
    };
    const lines = [...range.getClientRects()].filter((each) => each.width > 2 && each.height > 2);
    let wordsHidden = 0;
    let wordsPoints = 0;
    for (const line of lines) {
      for (const share of [0.1, 0.5, 0.9]) {
        for (const y of [line.top + 2, line.bottom - 2]) {
          wordsPoints += 1;
          if (hiddenAt(line.left + line.width * share, y)) wordsHidden += 1;
        }
      }
    }
    const box = block.getBoundingClientRect();
    let blockHidden = 0;
    let blockPoints = 0;
    const steps = 24;
    for (let step = 0; step <= steps; step += 1) {
      const y = box.top + 2 + ((box.height - 4) * step) / steps;
      for (const share of [0.15, 0.5, 0.85]) {
        blockPoints += 1;
        if (hiddenAt(box.left + box.width * share, y)) blockHidden += 1;
      }
    }
    // The first height under the top of the window where the document itself is drawn.
    const middle = Math.min(innerWidth - 4, Math.max(4, root.getBoundingClientRect().left + 40));
    for (let y = 1; y < innerHeight; y += 2) {
      const hit = document.elementFromPoint(middle, y);
      if (hit !== null && root.contains(hit)) {
        free = y;
        break;
      }
    }
    const rect = range.getBoundingClientRect();
    return {
      block: [Math.round(box.top), Math.round(box.bottom)] as const,
      block_hidden_points: blockHidden,
      block_points: blockPoints,
      covered_by: [...by].map(([name, count]) => `${name} x${count}`),
      free_from: free,
      words: [Math.round(rect.top), Math.round(rect.bottom)] as const,
      words_hidden_points: wordsHidden,
      words_points: wordsPoints,
    };
  }, words);
}

/** Whether the row of a name is drawn whole in the window with nothing over it. */
function rowInSight(page: Page, id: string) {
  return page.evaluate((wanted) => {
    const row = [
      ...document.querySelectorAll(
        `main [data-inbox-row="${wanted}"], main [data-inbox-row="reply:${wanted}"], main [data-thread-row="${wanted}"]`
      ),
    ].find((each) => each.getClientRects().length > 0);
    if (row === undefined) return { in_sight: false, top: undefined, bottom: undefined, why: "no row drawn" };
    const box = row.getBoundingClientRect();
    const inWindow = box.top >= 0 && box.bottom <= innerHeight;
    const clear = [0.1, 0.5, 0.9].every((share) =>
      [box.top + 3, box.bottom - 3].every((y) => {
        const hit = document.elementFromPoint(box.left + box.width * share, y);
        return hit !== null && (row.contains(hit) || hit.contains(row));
      })
    );
    return {
      bottom: Math.round(box.bottom),
      in_sight: inWindow && clear,
      top: Math.round(box.top),
      why: inWindow ? (clear ? "" : "something is drawn over it") : "outside the window",
    };
  }, id);
}

const PHONE = { height: 844, width: 390 } as const;

for (const caller of chosen) {
  for (const font of [16, 20, 32] as const) {
    for (const size of [WIDE, NARROW, PHONE]) {
      row(`P12 o font ${font} ${size.width} ${caller.label}`, async ({ browser }) => {
        test.setTimeout(900_000);
        const seeded = await seed({ fillers: 10 });
        const slug = `P12-${caller.label.replace(/\W+/g, "-")}-${font}-${size.width}`;
        const open = async () => {
          const opened = await reader(browser, caller, size);
          await opened.page.goto(caller.address(seeded));
          await setDefaultFont(opened.page, font);
          await opened.page.reload();
          await settled(opened.page, seeded);
          return opened;
        };
        // A large font can take the pane away at a width that has one at 16 px, so the page says it.
        const first = await open();
        await clickRow(first.page, seeded, "comment").catch(() => undefined);
        const trial = await until(first.page, seeded, 6_000, (seen) => seen.shown === "comment");
        const beside = trial.listDrawn && trial.pane;
        await first.context.close();
        for (const target of ["decision1", "decision2", "text1", "text2", "specDecision", "specText"] as const) {
          const { context, page } = await open();
          const say = (part: string, holds: Verdict, seen: object) =>
            report({
              caller: caller.label,
              holds,
              part: `font ${font}, ${part}: ${target}`,
              point: 12,
              seen: { layout: beside ? "list and pane" : "one at a time", ...seen },
              width: size.width,
            });
          const shoot = (name: string) =>
            page.screenshot({ path: test.info().outputPath(`${slug}-${target}-${name}.png`) }).catch(() => undefined);
          try {
            const { by, seen: before } = await goTo(page, seeded, target, beside);
            const ready = beside ? before.shown === target : before.focus === `row ${target}`;
            const rowBefore = await rowInSight(page, idOf(seeded, target));
            if (!ready) {
              say("o shows the place whole under the head", "UNKNOWN", { by, ...brief(before) });
              await shoot("not-ready");
              continue;
            }
            await page.keyboard.press("o");
            const end = Date.now() + 12_000;
            let landed = await landedAt(page, PLACE[target] ?? "");
            while (Date.now() < end && (landed === undefined || landed.words_hidden_points > 0)) {
              await sleep(200);
              landed = await landedAt(page, PLACE[target] ?? "").catch(() => undefined);
            }
            await sleep(1_500);
            landed = await landedAt(page, PLACE[target] ?? "");
            const there = await look(page, seeded);
            await shoot("landed");
            const words = landed !== undefined && landed.words_hidden_points === 0;
            const room = size.height - (landed?.free_from ?? 0);
            const tall = landed !== undefined && landed.block[1] - landed.block[0] > room;
            say("o opens the document with the words in sight", landed === undefined ? false : words, {
              at: there.at.replace(seeded.ids[target], "<id>"),
              by,
              focus: there.focus,
              ...landed,
            });
            say(
              "the whole block is in sight under the head",
              landed === undefined
                ? false
                : tall
                  ? words && landed.block[0] >= landed.free_from - 4
                  : landed.block_hidden_points === 0,
              { room, taller_than_the_room: tall, ...landed }
            );
            if (there.at === before.at) {
              say("Back", "UNKNOWN", { why: "o left the page where it was" });
              continue;
            }
            await page.goBack();
            const back = await until(page, seeded, 8_000, (seen) =>
              beside ? seen.shown === target : seen.focus === `row ${target}`
            );
            await sleep(700);
            const rowAfter = await rowInSight(page, idOf(seeded, target));
            await shoot("back");
            const now = await look(page, seeded);
            say(
              "Back shows the list with the row in sight",
              now.listDrawn && rowAfter.in_sight && (!beside || back.shown === target),
              { at: now.at.replace(seeded.ids[target], "<id>"), row_after: rowAfter, row_before: rowBefore, shown: now.shown }
            );
            say("Back gives the focus to the row", now.focus === `row ${target}`, {
              focus: [before.focus, now.focus],
            });
          } finally {
            await context.close();
          }
        }
        // The check can fail: the same document, scrolled so that the head stands over the words.
        const { context, page } = await open();
        try {
          await page.goto(within(caller, `/issues/${seeded.key}/artifacts/${seeded.planSlug}`));
          const text = page.locator(".ProseMirror").getByText(QUOTE.text1, { exact: false }).first();
          await text.scrollIntoViewIfNeeded({ timeout: 20_000 });
          await sleep(800);
          const seenWhole = await landedAt(page, QUOTE.text1);
          const down = (seenWhole?.words[0] ?? 0) - 6;
          await page.mouse.move(size.width / 2, size.height * 0.7);
          await page.mouse.wheel(0, down);
          await sleep(1_000);
          const under = await landedAt(page, QUOTE.text1);
          report({
            caller: caller.label,
            holds: seenWhole === undefined || under === undefined ? "UNKNOWN" : under.words_hidden_points > 0,
            part: `font ${font}, control: words scrolled to the top edge of the window count as hidden`,
            point: 12,
            seen: { before: seenWhole, under },
            width: size.width,
          });
          await page.screenshot({ path: test.info().outputPath(`${slug}-control.png`) }).catch(() => undefined);
        } finally {
          await context.close();
        }
      });
    }
  }
}

// ------------------------------------------------------------------ 11: what stands in Threads alone
const EXTRA = {
  "alice's comment, no reply": "The operator notes the restart time in the ledger.",
  "alice's message, no reply": "The ledger copy moves to the new room on Monday.",
  "an agent's comment, no reply": "The replay window closed without a gap.",
  "an agent's message, no reply": "The mirror caught up after eleven minutes.",
  "bob's comment, no reply": "The auditor asked for the same numbers again.",
} as const;

async function seedAlone(): Promise<Seeded> {
  const seeded = await seed();
  const session = asSession();
  const made: Record<keyof typeof EXTRA, { id: string }> = {
    "alice's comment, no reply": await createComment(seeded.key, {
      body: EXTRA["alice's comment, no reply"],
    }),
    "alice's message, no reply": await createMessage(seeded.key, {
      body: EXTRA["alice's message, no reply"],
    }),
    "an agent's comment, no reply": await createComment(
      seeded.key,
      { body: EXTRA["an agent's comment, no reply"] },
      session
    ),
    "an agent's message, no reply": await createMessage(
      seeded.key,
      { body: EXTRA["an agent's message, no reply"] },
      session
    ),
    "bob's comment, no reply": await createComment(
      seeded.key,
      { body: EXTRA["bob's comment, no reply"] },
      { login: "bob" }
    ),
  };
  for (const [name, { id }] of Object.entries(made)) seeded.names[id] = name;
  return seeded;
}

const QUESTIONS = ["decision1", "decision2", "specDecision", "question"] as const;
const POSTS = ["comment", "message", "text1", "text2", "specText", ...Object.keys(EXTRA)];

for (const caller of pages) {
  for (const { name: width, size } of WIDTHS) {
    row(`P11 threads ${width} ${caller.label}`, async ({ browser }) => {
      test.setTimeout(900_000);
      const seeded = await seedAlone();
      const { context, page } = await reader(browser, caller, size);
      const base = `/issues/${seeded.key}`;
      const asked = caller.label === "Threads, nothing chosen" ? "" : "threads=1";
      const at = (query = "") => {
        const all = [asked, query].filter((each) => each !== "").join("&");
        return within(caller, `${base}/threads${all === "" ? "" : `?${all}`}`);
      };
      const shoot = (name: string) =>
        page
          .screenshot({
            path: test.info().outputPath(`P11-${caller.label.replace(/\W+/g, "-")}-${width}-${name}.png`),
          })
          .catch(() => undefined);
      const say = (part: string, holds: Verdict, seen: unknown) =>
        report({ caller: caller.label, holds, part, point: 11, seen, width: size.width });
      const main = page.locator("main");
      const counts = () =>
        page.evaluate(() => {
          const drawn = (each: Element) => each.getClientRects().length > 0;
          const words = (each: Element) => (each.textContent ?? "").replace(/\s+/g, " ").trim();
          return {
            tab: [...document.querySelectorAll("[role='tab']")]
              .filter((each) => drawn(each) && words(each).startsWith("Threads"))
              .map(words),
            waiting_in_header: [...document.querySelectorAll("main button, main a, header button, header a")]
              .filter((each) => drawn(each) && /^Waiting on you/.test(words(each)))
              .map(words),
          };
        });
      const listOf = async (query: string) => {
        await page.goto(at(query));
        const seen = await settled(page, seeded);
        return { ...(await counts()), rows: seen.rows.map((each) => each.name) };
      };
      const openItem = async (name: string) => {
        await page.goto(at());
        await settled(page, seeded);
        const clicked = await clickRow(page, seeded, name).then(
          () => true,
          () => false
        );
        const seen = await until(page, seeded, 6_000, (now) => now.shown === name);
        return { clicked, shown: seen.shown };
      };
      const controls = () =>
        page.evaluate(() => {
          const panes = [
            ...document.querySelectorAll(
              "[data-testid='inbox-reading-view'], [data-testid='inbox-pane'], [data-issue-threads-pane], [data-thread-main]"
            ),
          ].filter((each) => each.getClientRects().length > 0);
          const pane = panes.find(
            (each) => !panes.some((other) => other !== each && other.contains(each))
          );
          return [
            ...(pane?.querySelectorAll("button, textarea, input, [role='radio']") ?? []),
          ]
            .filter((each) => each.getClientRects().length > 0)
            .map((each) => {
              const name =
                each.getAttribute("aria-label") ??
                each.getAttribute("placeholder") ??
                (each.closest("label") ?? each).textContent ??
                "";
              return `${each.tagName.toLowerCase()} "${name.replace(/\s+/g, " ").trim().slice(0, 50)}"`;
            });
        });
      const stored = async (name: string) => {
        const whole = (await getAsk(idOf(seeded, name), { login: "alice" })) as {
          ask?: { answer?: unknown; state?: string };
          answer?: unknown;
          state?: string;
        };
        const one = whole.ask ?? whole;
        return { answer: one.answer ?? null, state: one.state ?? "unknown" };
      };
      /** The thread that holds a post of these words at the server: its root by name, or "none". */
      const threadHolding = async (words: string) => {
        // Messages come wrapped with their delivery, so every object with an id and a body counts.
        const posts: Record<string, string | null | undefined>[] = [];
        const walk = (each: unknown): void => {
          if (typeof each !== "object" || each === null) return;
          const one = each as Record<string, unknown>;
          if (typeof one.id === "string" && typeof one.body === "string") {
            posts.push(one as Record<string, string | null | undefined>);
          }
          for (const inner of Object.values(one)) walk(inner);
        };
        walk(await listComments(seeded.key, undefined, { login: "alice" }));
        walk(await listIssueMessages(seeded.key, { login: "alice" }));
        const above = (post: Record<string, string | null | undefined> | undefined) =>
          post?.answers ?? post?.reply_to ?? post?.ask_id ?? post?.in_reply_to ?? undefined;
        const post = posts.find((each) => (each.body ?? "").includes(words));
        if (post === undefined) return "none";
        let id = post.id ?? "";
        for (let up = above(post); up !== undefined; up = above(posts.find((each) => each.id === id))) {
          id = up;
        }
        return seeded.names[id] ?? id;
      };
      const sees = async (holds: () => Promise<boolean>) => {
        for (const end = Date.now() + 15_000; Date.now() < end; ) {
          if (await holds()) return true;
          await sleep(400);
        }
        return false;
      };
      // A question of a document stands in its pane with the document around it, and a neighbour
      // question's card there has a box of its own. The box of the open thread is the last one.
      const box = () => main.locator("[data-ask-answer]:visible").last();
      const send = () => main.locator("[data-ask-action]:visible").last();
      try {
        // The lists and the number on the tab, before anything is opened by the reader.
        const all = await listOf("");
        await shoot("all");
        const sections: Record<string, readonly string[]> = { all: all.rows };
        const onMe = await listOf("section=waiting");
        sections.waiting = onMe.rows;
        for (const section of ["mine", "agents"]) {
          sections[section] = (await listOf(`section=${section}`)).rows;
        }
        const searched = (await listOf("q=atomic")).rows;
        say(
          "control: a search for a word of one question leaves that question alone",
          all.rows.length === 0 ? "UNKNOWN" : searched.join() === "question",
          { rows: searched }
        );
        const missing = (names: readonly string[], rows: readonly string[]) =>
          names.filter((name) => !rows.includes(name));
        say(
          "Threads lists all four open questions",
          all.rows.length === 0 ? "UNKNOWN" : missing(QUESTIONS, all.rows).length === 0,
          { ...all, missing: missing(QUESTIONS, all.rows) }
        );
        const everywhere = Object.values(sections).flat();
        say(
          "every comment and message stands in a list of Threads",
          all.rows.length === 0 ? "UNKNOWN" : missing(POSTS, everywhere).length === 0,
          { missing_from_all: missing(POSTS, all.rows), missing_from_every_list: missing(POSTS, everywhere), sections }
        );
        const number = Number(/\d+/.exec(onMe.tab.join(" "))?.[0] ?? "0");
        say(
          "the number on the tab is the number of rows under Waiting on me",
          onMe.tab.length === 0 ? "UNKNOWN" : number === onMe.rows.length,
          { in_all: all.rows.length, tab: all.tab, tab_there: onMe.tab, waiting: sections.waiting, waiting_in_header: all.waiting_in_header }
        );
        // Where else the items that no list of Threads holds are drawn.
        const lost = missing(POSTS, everywhere);
        const elsewhere: Record<string, string[]> = {};
        for (const view of ["conversation", "activity"]) {
          await page.goto(within(caller, `${base}/${view}`));
          await page.waitForTimeout(5_000);
          const text = await page.evaluate(() => document.body.innerText);
          elsewhere[view] = POSTS.filter((name) => {
            const words = EXTRA[name as keyof typeof EXTRA] ?? WORDS[name as Name];
            return text.includes(words);
          });
          await shoot(view);
        }
        await page.goto(within(caller, `${base}/conversation`));
        await settled(page, seeded, 4_000);
        await page.getByRole("button", { exact: true, name: "Details" }).first().click({ timeout: 5_000 }).catch(() => undefined);
        await page.waitForTimeout(5_000);
        const beside = await page.evaluate(() => document.body.innerText);
        elsewhere["Conversation with Details open"] = POSTS.filter((name) =>
          beside.includes(EXTRA[name as keyof typeof EXTRA] ?? WORDS[name as Name])
        );
        await shoot("details");
        const agent = "an agent's comment, no reply";
        await page.goto(within(caller, `${base}/comments/${idOf(seeded, agent)}`));
        await page.waitForTimeout(4_000);
        const own = {
          at: page.url().replace(/^https?:\/\/[^/]+/, ""),
          drawn: (await page.evaluate(() => document.body.innerText)).includes(EXTRA[agent]),
        };
        await shoot("agents-comment");
        say("an agent's comment that no person is in is drawn at its own address", own.drawn, own);
        say("where the items stand outside Threads", true, { elsewhere, lost });

        // Each question, answered or asked back from its thread.
        const acts: Record<(typeof QUESTIONS)[number], { how: string; words: string }> = {
          decision1: { how: "own words", words: "The audit mirror, once the drain is over." },
          decision2: { how: "ask back", words: "Which of the two windows do you mean?" },
          question: { how: "option", words: "Ship" },
          specDecision: { how: "option", words: "Team north" },
        };
        for (const name of QUESTIONS) {
          const { how, words } = acts[name];
          const opened = await openItem(name);
          const offered = await controls();
          const before = await stored(name);
          let failure = "";
          try {
            if (how === "option") {
              await main.getByRole("radio", { name: words }).locator("visible=true").first().check({ timeout: 8_000 });
              await send().click({ timeout: 8_000 });
            } else {
              // Words alone are a question back; "Other" makes them the answer.
              if (how === "own words") {
                await main.getByRole("radio", { name: "Other" }).locator("visible=true").first().check({ timeout: 8_000 });
              }
              await box().fill(words, { timeout: 8_000 });
              if (how === "own words") await send().click({ timeout: 8_000 });
              else if (((await send().textContent()) ?? "").trim() === "Ask back") await send().click();
              else {
                await main.locator("[data-ask-menu-button]:visible").last().click({ timeout: 8_000 });
                await page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]').click({ timeout: 8_000 });
              }
            }
          } catch (error) {
            failure = String(error).slice(0, 300);
          }
          const done = await sees(async () => {
            const now = await stored(name);
            return how === "ask back"
              ? now.state === "open" && (await threadHolding(words)) === name
              : now.state === "answered" && JSON.stringify(now.answer).includes(words);
          });
          await page.waitForTimeout(1_000);
          await shoot(`${name}-sent`);
          say(
            how === "ask back"
              ? "an open question takes a reply that leaves it open (Ask back)"
              : `an open question is answered in Threads (${how}): ${name}`,
            !opened.clicked || before.state !== "open" ? "UNKNOWN" : done,
            {
              ...opened,
              before,
              boxes_in_the_pane: await main.locator("[data-ask-answer]:visible").count(),
              failure,
              offered,
              stored: await stored(name),
              words_in_the_thread_of: await threadHolding(words),
            }
          );
        }
        // A reply on a question that is answered, and on each post that has a row.
        for (const name of ["question", ...POSTS.filter((each) => everywhere.includes(each))]) {
          const words = `A reply of the reader to ${name.replace(/\W+/g, " ")}.`;
          const opened = all.rows.includes(name)
            ? await openItem(name)
            : await (async () => {
                await page.goto(at("section=agents"));
                await settled(page, seeded);
                const clicked = await clickRow(page, seeded, name).then(
                  () => true,
                  () => false
                );
                const seen = await until(page, seeded, 6_000, (now) => now.shown === name);
                return { clicked, shown: seen.shown };
              })();
          const offered = await controls();
          const before = (await threadHolding(words)) !== "none";
          let failure = "";
          try {
            const field = main.locator("textarea:visible").last();
            if (!(await field.isVisible())) {
              await main
                .getByRole("button", { exact: true, name: "Reply" })
                .locator("visible=true")
                .first()
                .click({ timeout: 5_000 });
            }
            await main.locator("textarea:visible").last().fill(words, { timeout: 8_000 });
            await page.keyboard.press("Control+Enter");
          } catch (error) {
            failure = String(error).slice(0, 300);
          }
          const done = await sees(async () => (await threadHolding(words)) === name);
          say(
            `a reply is sent from the thread: ${name}${name === "question" ? ", once answered" : ""}`,
            !opened.clicked || before ? "UNKNOWN" : done,
            { ...opened, failure, offered, words_in_the_thread_of: await threadHolding(words) }
          );
        }
        const after = await listOf("");
        const waiting = (await listOf("section=waiting")).rows;
        await shoot("after");
        say(
          "after the answers the questions still stand in Threads, and the number follows",
          after.rows.length === 0
            ? "UNKNOWN"
            : missing(QUESTIONS, after.rows).length === 0 &&
                Number(/\d+/.exec(after.tab.join(" "))?.[0] ?? "0") === waiting.length,
          { rows: after.rows, tab: after.tab, waiting, waiting_in_header: after.waiting_in_header }
        );
      } finally {
        await context.close();
      }
    });
  }
}

// ------------------------------------------------------------------ 7: when a thread is marked read
const NEWEST = { short: "Newest short answer", tall: "Newest tall answer" } as const;
type Length = keyof typeof NEWEST;

async function seedReads(): Promise<Seeded> {
  const seeded = await seed({ asks: false });
  const names = { ...seeded.names };
  const lines = (count: number, what: string) =>
    Array.from({ length: count }, (_, index) => `${what}, line ${index + 1}.`).join("\n\n");
  for (const [length, count] of [
    ["tall", 90],
    ["short", 7],
  ] as const) {
    const head = await createComment(seeded.key, { body: `Long thread with a ${length} answer?` });
    for (let index = 1; index <= 4; index += 1) {
      await createComment(
        seeded.key,
        { body: lines(8, `Earlier answer ${index}`), reply_to: head.id },
        index % 2 === 0 ? asSession() : { login: "alice" }
      );
    }
    await createComment(
      seeded.key,
      { body: lines(count, NEWEST[length]), reply_to: head.id },
      asSession()
    );
    names[head.id] = length;
  }
  return { ...seeded, names };
}

/** Holds the element the app's dwell watches at a set share in view, in every frame. The element is
 *  the one the app itself gives to its IntersectionObserver, so the share is of the right box. */
function installHold(): void {
  const watched = new Set<Element>();
  const observe = IntersectionObserver.prototype.observe;
  const unobserve = IntersectionObserver.prototype.unobserve;
  const calls: string[] = [];
  const beside = new WeakSet<Element>();
  IntersectionObserver.prototype.observe = function (element) {
    if (this.thresholds.length === 21) {
      watched.add(element);
      // A second observer with the same steps writes down when the browser calls and with what.
      if (!beside.has(element)) {
        beside.add(element);
        const shadow = new IntersectionObserver(
          (entries) => {
            for (const each of entries) {
              if (hold.words === "" || !(each.target.textContent ?? "").includes(hold.words)) continue;
              calls.push(
                `${Math.round(each.intersectionRect.height)} of ${Math.round(each.boundingClientRect.height)} px`
              );
            }
          },
          { threshold: [...this.thresholds] }
        );
        observe.call(shadow, element);
      }
    }
    observe.call(this, element);
  };
  IntersectionObserver.prototype.unobserve = function (element) {
    watched.delete(element);
    unobserve.call(this, element);
  };
  const hold = {
    measured: { height: 0, room: 0, shareOfBox: 0, shareOfRoom: 0, visible: 0 },
    share: undefined as number | undefined,
    words: "",
  };
  Object.assign(window, { listpaneCalls: calls, listpaneHold: hold });
  const frame = () => {
    requestAnimationFrame(frame);
    if (hold.words === "") return;
    const element = [...watched].find(
      (each) => each.isConnected && (each.textContent ?? "").includes(hold.words)
    );
    if (element === undefined) {
      hold.measured = { height: 0, room: 0, shareOfBox: 0, shareOfRoom: 0, visible: 0 };
      return;
    }
    const scrollers: Element[] = [];
    for (let each = element.parentElement; each !== null; each = each.parentElement) {
      if (/auto|scroll|hidden/.test(getComputedStyle(each).overflowY)) scrollers.push(each);
    }
    const scroller =
      scrollers.find(
        (each) =>
          /auto|scroll/.test(getComputedStyle(each).overflowY) &&
          each.scrollHeight > each.clientHeight + 1
      ) ??
      document.scrollingElement ??
      document.documentElement;
    const room = Math.min(scroller.clientHeight, innerHeight);
    const visible = () => {
      const box = element.getBoundingClientRect();
      let top = Math.max(0, box.top);
      let bottom = Math.min(innerHeight, box.bottom);
      for (const each of scrollers) {
        const own = each.getBoundingClientRect();
        top = Math.max(top, own.top);
        bottom = Math.min(bottom, own.bottom);
      }
      return Math.max(0, bottom - top);
    };
    const height = element.getBoundingClientRect().height;
    if (hold.share !== undefined) {
      const wanted = hold.share * Math.min(height, room);
      // Its first lines at the lower edge, or its last lines at the upper one where there is no way.
      const off = visible() - wanted;
      if (Math.abs(off) > 1) {
        const view = scroller.getBoundingClientRect();
        const box = element.getBoundingClientRect();
        const bottom = Math.min(innerHeight, view.top + scroller.clientHeight);
        const lower = scroller.scrollTop + box.top + wanted - bottom;
        scroller.scrollTop = lower;
      }
    }
    const now = visible();
    hold.measured = {
      height: Math.round(height),
      room: Math.round(room),
      shareOfBox: Math.round((100 * now) / height) / 100,
      shareOfRoom: Math.round((100 * now) / room) / 100,
      visible: Math.round(now),
    };
  };
  requestAnimationFrame(frame);
}

interface Hold {
  measured: { height: number; room: number; shareOfBox: number; shareOfRoom: number; visible: number };
  share: number | undefined;
  words: string;
}

/** The marks the page sends, each with the moment the browser sent it. */
function readMarks(page: Page, seeded: Seeded) {
  const threads: { at: number; name: string }[] = [];
  const issues: { at: number }[] = [];
  page.on("request", (request) => {
    if (request.method() === "GET") return;
    const { pathname } = new URL(request.url());
    const one = /\/me\/threads\/([^/]+)\/read$/.exec(pathname)?.[1];
    if (one !== undefined) {
      threads.push({ at: Date.now(), name: seeded.names[decodeURIComponent(one)] ?? one });
    } else if (/\/me\/issues\/[^/]+\/state$/.test(pathname)) issues.push({ at: Date.now() });
  });
  return { issues, threads };
}

/** Sets the share and answers with the moment before it took hold. */
const holdAt = (page: Page, words: string, share: number | undefined) =>
  page.evaluate(
    ([text, part]) => {
      const hold = (window as unknown as { listpaneHold: Hold }).listpaneHold;
      hold.words = text;
      hold.share = part ?? undefined;
      return Date.now();
    },
    [words, share ?? null] as const
  );
const measured = (page: Page) =>
  page.evaluate(() => (window as unknown as { listpaneHold: Hold }).listpaneHold.measured);

async function openHeld(
  browser: Browser,
  caller: Caller,
  size: { height: number; width: number },
  length: Length,
  share: number
) {
  const seeded = await seedReads();
  const { context, page } = await reader(browser, caller, size, async (made) => {
    await made.addInitScript(installHold);
    await made.addInitScript(
      ([words, part]) => {
        const hold = (window as unknown as { listpaneHold: Hold }).listpaneHold;
        hold.words = words;
        hold.share = part;
      },
      [NEWEST[length], share] as const
    );
  });
  const marks = readMarks(page, seeded);
  await page.goto(caller.address(seeded, length));
  await until(page, seeded, 10_000, (seen) => seen.shown === length);
  await page
    .waitForFunction(
      () => (window as unknown as { listpaneHold: Hold }).listpaneHold.measured.height > 0,
      undefined,
      { timeout: 8_000 }
    )
    .catch(() => undefined);
  return { context, marks, page, seeded };
}

for (const caller of chosen) {
  for (const { name: width, size } of WIDTHS) {
    for (const length of ["short", "tall"] as const) {
      row(`P7 share ${length} ${width} ${caller.label}`, async ({ browser }) => {
        const { context, marks, page } = await openHeld(browser, caller, size, length, 0.7);
        try {
          await page.waitForTimeout(3_000);
          const below = await measured(page);
          const own = () => marks.threads.filter((each) => each.name === length);
          const early = own().length;
          let above = below;
          let late: { at: number; name: string }[] = [];
          let since = 0;
          // A tall answer is tried higher and higher, to find where it is marked.
          const tried: string[] = [];
          for (const share of length === "short" ? [0.82] : [0.82, 0.9, 0.97]) {
            since = await holdAt(page, NEWEST[length], share);
            await page.waitForTimeout(400);
            const now = await measured(page);
            if (tried.length === 0) above = now;
            await page.waitForTimeout(3_000);
            late = own().slice(early);
            tried.push(
              `${share}: ${now.visible} of ${now.room} px, ${late.length === 0 ? "no mark" : `marked after ${(late[0]?.at ?? 0) - since} ms`}`
            );
            if (late.length > 0) break;
          }
          const shareOf = (each: Hold["measured"]) =>
            length === "short" ? each.shareOfBox : each.shareOfRoom;
          const held =
            below.height > 0 &&
            Math.abs(shareOf(below) - 0.7) < 0.03 &&
            Math.abs(shareOf(above) - 0.82) < 0.03 &&
            (length === "short" ? above.height < above.room : above.height > above.room);
          report({
            caller: caller.label,
            holds: !held
              ? "UNKNOWN"
              : early === 0 &&
                tried.length === 1 &&
                late.length === 1 &&
                (late[0]?.at ?? 0) - since >= 1_000,
            part: `newest answer ${length === "short" ? "shorter" : "taller"} than the pane: none below 75 % in view, one after a whole second above it`,
            point: 7,
            seen: {
              above,
              below,
              issue_marks: marks.issues.length,
              marked_after_ms: late.map((each) => each.at - since),
              marks_below: early,
              tried,
              other_threads: marks.threads.filter((each) => each.name !== length).map((each) => each.name),
            },
            width: size.width,
          });
        } finally {
          await context.close();
        }
      });
    }
  }

  row(`P7 background tab ${caller.label}`, async ({ browser }) => {
    const { context, marks, page } = await openHeld(browser, caller, WIDE, "short", 0.5);
    const turn = (state: "hidden" | "visible") =>
      page.evaluate((next) => {
        Object.defineProperty(document, "visibilityState", { configurable: true, value: next });
        Object.defineProperty(document, "hidden", { configurable: true, value: next === "hidden" });
        document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
        return Date.now();
      }, state);
    try {
      await page.waitForTimeout(1_500);
      const start = marks.threads.length;
      const issuesAtStart = marks.issues.length;
      const shown = await holdAt(page, NEWEST.short, 0.9);
      await page.waitForTimeout(400);
      const share = await measured(page);
      const hidden = await turn("hidden");
      await page.waitForTimeout(3_000);
      const whileHidden = marks.threads.slice(start);
      const issuesHidden = marks.issues.slice(issuesAtStart);
      const back = await turn("visible");
      await page.waitForTimeout(3_000);
      const afterwards = marks.threads.slice(start + whileHidden.length);
      report({
        caller: caller.label,
        holds:
          share.shareOfBox < 0.85 || start > 0 || hidden - shown >= 1_000
            ? "UNKNOWN"
            : whileHidden.length === 0 &&
              afterwards.length === 1 &&
              (afterwards[0]?.at ?? 0) - back >= 1_000,
        note: "the hidden state is set by the probe: no way of hiding a tab makes this browser report it",
        part: "tab put in the background within the second: no mark while hidden, one a whole second after the return",
        point: 7,
        seen: {
          hidden_after_ms: hidden - shown,
          issue_marks_after: marks.issues.length - issuesAtStart - issuesHidden.length,
          issue_marks_while_hidden: issuesHidden.map((each) => each.at - shown),
          marked_after_return_ms: afterwards.map((each) => each.at - back),
          marked_while_hidden_ms_after_showing: whileHidden.map((each) => each.at - shown),
          share,
        },
        width: WIDE.width,
      });
    } finally {
      await context.close();
    }
  });

  row(`P7 change of thread ${caller.label}`, async ({ browser }) => {
    const { context, marks, page, seeded } = await openHeld(browser, caller, WIDE, "short", 0.5);
    try {
      await page.waitForTimeout(1_500);
      const start = marks.threads.length;
      const shown = await holdAt(page, NEWEST.short, 0.9);
      await page.waitForTimeout(500);
      const share = await measured(page);
      await clickRow(page, seeded, "comment");
      const moved = Date.now();
      const seen = await until(page, seeded, 3_000, (each) => each.shown === "comment");
      await page.waitForTimeout(3_000);
      const sent = marks.threads.slice(start);
      report({
        caller: caller.label,
        holds:
          share.shareOfBox < 0.85 || moved - shown >= 1_000 || seen.shown !== "comment"
            ? "UNKNOWN"
            : sent.every((each) => each.name !== "short") &&
              sent.filter((each) => each.name === "comment").length === 1,
        part: "another thread opened within the second: the first is not marked, the second once",
        point: 7,
        seen: {
          issue_marks: marks.issues.length,
          marks: sent.map((each) => `${each.name} ${each.at - moved} ms after the change`),
          moved_after_ms: moved - shown,
          share,
          shown: seen.shown,
        },
        width: WIDE.width,
      });
    } finally {
      await context.close();
    }
  });
}

// ------------------------------------------------------------------ 7: where a tall answer is judged
const TALL_STEPS = [
  { from: 0, name: "from out of sight at once to 82 %", to: 0.82 },
  { from: 0.7, name: "from 70 % to 82 %, no 5 % step of the answer between", to: 0.82 },
  { from: 0.7, name: "from 70 % to 92.5 %, over a 5 % step of the answer", to: 0.925 },
  { from: 0.7, name: "from 70 % to 90 %, no 5 % step of the answer between", to: 0.9 },
] as const;

for (const caller of chosen.filter((each) => each.label !== "Threads, new page")) {
  row(`P7 tall threshold ${caller.label}`, async ({ browser }) => {
    for (const step of TALL_STEPS) {
      await test.step(step.name, async () => {
        await resetDatabase();
        const { context, marks, page } = await openHeld(browser, caller, NARROW, "tall", step.from);
        try {
          await page.waitForTimeout(2_000);
          const before = await measured(page);
          const calls = () =>
            page.evaluate(() => (window as unknown as { listpaneCalls: string[] }).listpaneCalls.slice());
          const early = marks.threads.filter((each) => each.name === "tall").length;
          const callsBefore = (await calls()).length;
          const since = await holdAt(page, NEWEST.tall, step.to);
          await page.waitForTimeout(400);
          const now = await measured(page);
          await page.waitForTimeout(3_000);
          const late = marks.threads.filter((each) => each.name === "tall").slice(early);
          const sound =
            now.height > 0 && early === 0 && Math.abs(now.shareOfRoom - step.to) < 0.02;
          report({
            caller: caller.label,
            holds: !sound ? "UNKNOWN" : late.length === 1,
            part: `a tall answer above 75 % of the readable height is marked: ${step.name}`,
            point: 7,
            seen: {
              browser_called_with: (await calls()).slice(callsBefore),
              height: now.height,
              marked_after_ms: late.map((each) => each.at - since),
              marks_before: early,
              next_steps_px: [0.15, 0.2, 0.25].map((each) => Math.round(each * now.height)),
              room: now.room,
              visible: [before.visible, now.visible],
              wanted_by_75_percent: Math.round(0.75 * now.room),
            },
            width: NARROW.width,
          });
        } finally {
          await context.close();
        }
      });
    }
  });
}

// ------------------------------------------------------------------ C: keys and repeats
/** Holds the answers of the reads a list and its threads need, while it is on. */
async function lateReads(page: Page, which: RegExp, ms: number) {
  let on = false;
  const held: string[] = [];
  await page.route(/\/api\/v[12]\//, async (route) => {
    const request = route.request();
    const { pathname } = new URL(request.url());
    if (on && request.method() === "GET" && which.test(pathname)) {
      held.push(pathname);
      await sleep(ms);
    }
    await route.fallback().catch(() => undefined);
  });
  return { held, turn: (next: boolean) => (on = next) };
}

const LIST_READS = /\/(inbox|replies|comments|messages|asks|threads|handoffs|conversation)(\/|$)/;

for (const caller of chosen.filter((each) => each.label !== "Threads, new page" || NEW_PAGE_HAS_KEYS)) {
  row(`C early j ${caller.label}`, async ({ browser }) => {
    const seeded = await seed();
    const { context, page } = await reader(browser, caller, WIDE);
    const late = await lateReads(page, LIST_READS, 2_500);
    const at = (seen: Look) => seen.rows.findIndex((each) => each.name === seen.shown);
    try {
      late.turn(true);
      await page.goto(caller.address(seeded));
      await page.locator("main").waitFor();
      await page.waitForTimeout(700);
      const pressedAt = await look(page, seeded);
      await page.keyboard.press("j");
      const early = await until(page, seeded, 12_000, (seen) => seen.rows.length > 2);
      await page.waitForTimeout(1_500);
      const settledEarly = await look(page, seeded);
      late.turn(false);
      await page.keyboard.press("j");
      const fresh = await settled(page, seeded, 4_000);
      await page.reload();
      const reloaded = await until(page, seeded, 12_000, (seen) => seen.rows.length > 2);
      await page.waitForTimeout(1_500);
      await page.keyboard.press("j");
      const after = await settled(page, seeded, 4_000);
      report({
        caller: caller.label,
        holds:
          pressedAt.rows.length > 0 || late.held.length === 0 || early.rows.length < 3
            ? "UNKNOWN"
            : at(settledEarly) <= 0 &&
              at(fresh) === at(settledEarly) + 1 &&
              reloaded.shown === fresh.shown &&
              at(after) === at(fresh) + 1,
        part: "j before the list is there moves past no row; j later and j after a reload move one row",
        point: 9,
        seen: {
          early_j: settledEarly.shown,
          fresh_j: fresh.shown,
          held_reads: late.held.length,
          j_after_reload: after.shown,
          reload_shows: reloaded.shown,
          rows: early.rows.slice(0, 4).map((each) => each.name),
          rows_at_early_press: pressedAt.rows.length,
        },
        width: WIDE.width,
      });
    } finally {
      await context.close();
    }
  });

  for (const key of ["Enter", "r"] as const) {
    row(`C held question ${key} ${caller.label}`, async ({ browser }) => {
      const ends: Record<string, unknown> = {};
      for (const hold of [false, true]) {
        await resetDatabase();
        const seeded = await seed();
        const { context, page } = await reader(browser, caller, WIDE);
        const late = await lateReads(
          page,
          new RegExp(`${seeded.ids.question}|/threads?/`),
          2_500
        );
        const writes: string[] = [];
        page.on("request", (request) => {
          if (!["POST", "PUT", "PATCH", "DELETE"].includes(request.method())) return;
          const { pathname } = new URL(request.url());
          if (!/\/(asks|comments|messages)\//.test(pathname)) return;
          writes.push(
            `${request.method()} ${Object.entries(seeded.names).reduce((path, [id, name]) => path.replaceAll(id, name), pathname)}`
          );
        });
        try {
          await page.goto(caller.address(seeded, "message"));
          await until(page, seeded, 8_000, (seen) => seen.shown === "message");
          late.turn(hold);
          await clickRow(page, seeded, "question");
          await page.waitForTimeout(400);
          const pressed = await look(page, seeded);
          await page.keyboard.press(key);
          await page.waitForTimeout(600);
          const soon = await look(page, seeded);
          await page.waitForTimeout(4_500);
          const end = await settled(page, seeded, 3_000);
          ends[hold ? "held" : "free"] = {
            at_press: `${pressed.shown}, focus on ${pressed.focus}`,
            end: `${end.shown}, focus on ${end.focus}`,
            held_reads: late.held.length,
            soon: `${soon.shown}, focus on ${soon.focus}`,
            writes: [...writes],
          };
        } finally {
          await context.close();
        }
      }
      const free = ends.free as { end: string; writes: string[] };
      const held = ends.held as { end: string; held_reads: number; writes: string[] };
      // `r` on an open question asks for a rewrite and moves no focus.
      const acts = free.writes.length > 0 || !free.end.endsWith("row question");
      report({
        caller: caller.label,
        holds:
          held.held_reads === 0 || !acts
            ? "UNKNOWN"
            : free.end === held.end && free.writes.join() === held.writes.join(),
        part: `${key} on a question whose read is held 2.5 s ends where it ends without the hold`,
        point: 9,
        seen: ends,
        width: WIDE.width,
      });
    });
  }

  row(`C reconnect ${caller.label}`, async ({ browser }) => {
    const seeded = await seed();
    const { context, page } = await reader(browser, caller, WIDE);
    let refuse = false;
    let opened = 0;
    const open = new Set<WebSocketRoute>();
    await page.routeWebSocket(isLiveSocketUrl, (socket) => {
      if (refuse) {
        void socket.close({ code: 1011, reason: "cut by the probe" });
        return;
      }
      opened += 1;
      open.add(socket);
      socket.connectToServer();
    });
    const reads: string[] = [];
    let reading = false;
    page.on("request", (request) => {
      if (!reading || request.method() !== "GET") return;
      const { pathname } = new URL(request.url());
      if (!pathname.startsWith("/api/")) return;
      reads.push(
        Object.entries(seeded.names).reduce((path, [id, name]) => path.replaceAll(id, name), pathname)
      );
    });
    try {
      await page.goto(caller.address(seeded, "message"));
      await until(page, seeded, 8_000, (seen) => seen.shown === "message");
      await page.waitForTimeout(3_000);
      const before = opened;
      refuse = true;
      for (const socket of open) await socket.close({ code: 1011, reason: "cut by the probe" });
      open.clear();
      await page.waitForTimeout(1_000);
      await createMessage(
        seeded.key,
        { body: "Written while the page was cut off.", in_reply_to: seeded.ids.message },
        asSession()
      );
      await page.waitForTimeout(1_500);
      reading = true;
      refuse = false;
      const caught = await page
        .getByText("Written while the page was cut off.")
        .first()
        .waitFor({ timeout: 40_000 })
        .then(
          () => true,
          () => false
        );
      await page.waitForTimeout(4_000);
      const cards = new Set<string>();
      for (const path of reads) {
        for (const name of Object.values(seeded.names)) {
          if (path.split("/").includes(name)) cards.add(name);
        }
      }
      report({
        caller: caller.label,
        holds: !caught || opened === before ? "UNKNOWN" : [...cards].every((each) => each === "message"),
        part: "after a reconnect only the open thread's card is read, and it shows what was written meanwhile",
        point: 9,
        seen: {
          cards_read: [...cards],
          caught_up: caught,
          connections: [before, opened],
          reads: [...new Set(reads)].slice(0, 20),
          reads_in_all: reads.length,
        },
        width: WIDE.width,
      });
    } finally {
      await context.close();
    }
  });

  // An answer that Dispatch does not confirm: after 30 s the card offers Stop trying, and after that
  // Retry and Discard. The reader looks at the next question in between, which holds a choice too.
  for (const way of ["Discard", "Retry", "Retry after an edit"] as const) {
    row(`C stopped ${way} ${caller.label}`, async ({ browser }) => {
      const seeded = await seed({ second: true });
      const { context, page } = await reader(browser, caller, WIDE);
      const sent: { body: unknown; key: string; passed: boolean; target: string }[] = [];
      let down = true;
      await page.route(/\/api\/v[12]\/asks\/[^/]+\/answer$/, async (route) => {
        const request = route.request();
        if (request.method() !== "POST") return route.fallback();
        const id = new URL(request.url()).pathname.split("/").at(-2) ?? "";
        sent.push({
          body: request.postDataJSON(),
          key: request.headers()["idempotency-key"] ?? "none",
          passed: !down,
          target: seeded.names[id] ?? id,
        });
        if (!down) return route.fallback();
        return route.fulfill({
          json: { code: "UNAVAILABLE", error: "The probe plays a server that is down." },
          status: 500,
        });
      });
      const button = (name: string) =>
        page.locator("main").getByRole("button", { exact: true, name }).first();
      const pick = async (name: Name, label: string) => {
        await clickRow(page, seeded, name);
        await until(page, seeded, 5_000, (seen) => seen.shown === name);
        await page.getByRole("radio", { name: label }).first().check({ timeout: 8_000 });
      };
      const stored = async (name: Name) => {
        const ask = (await getAsk(seeded.ids[name], { login: "alice" })) as {
          answer?: unknown;
          ask?: { answer?: unknown; state?: string };
          state?: string;
        };
        const one = ask.ask ?? ask;
        return { answer: one.answer ?? null, state: one.state ?? "unknown" };
      };
      try {
        await page.goto(caller.address(seeded));
        await settled(page, seeded);
        await pick("question", "Hold");
        await pick("second", "Anna");
        await page.getByRole("radio", { name: "Anna" }).first().focus();
        await page.keyboard.press("Control+Enter");
        const stop = button("Stop trying");
        const stoppable = await stop.waitFor({ timeout: 75_000 }).then(
          () => true,
          () => false
        );
        if (stoppable) await stop.click();
        await page.waitForTimeout(1_500);
        const tries = sent.length;
        const offered = {
          discard: await button("Discard").isVisible(),
          retry: await button("Retry").isVisible(),
        };
        await clickRow(page, seeded, "question");
        await until(page, seeded, 5_000, (seen) => seen.shown === "question");
        const onTheOther = {
          discard: await button("Discard").isVisible(),
          retry: await button("Retry").isVisible(),
        };
        if (way === "Retry after an edit") {
          await editAsk(
            seeded.ids.second,
            { question: "Who signs the rollout of the second mirror, and when?" },
            asSession()
          );
        }
        await clickRow(page, seeded, "second");
        await page.waitForTimeout(2_500);
        const control = button(way === "Discard" ? "Discard" : "Retry");
        const ready = stoppable && (await control.isVisible());
        down = false;
        if (ready) await control.click();
        await page.waitForTimeout(8_000);
        const after = sent.slice(tries);
        const server = { question: await stored("question"), second: await stored("second") };
        const first = sent[0];
        const same = after.every(
          (each) =>
            each.target === "second" && JSON.stringify(each.body) === JSON.stringify(first?.body)
        );
        const untouched =
          server.question.state === "open" && !onTheOther.retry && !onTheOther.discard;
        report({
          caller: caller.label,
          holds: !ready
            ? "UNKNOWN"
            : untouched &&
              (way === "Discard"
                ? after.length === 0 && server.second.state === "open"
                : way === "Retry"
                  ? after.length === 1 && same && server.second.state === "answered"
                  : same && server.second.state === "open"),
          part: {
            Discard: "a send stopped, then Discard: nothing more is sent, the question stays open",
            Retry: "a send stopped, then Retry: the same target, words and version, stored once",
            "Retry after an edit":
              "a send stopped, the question edited by its asker, then Retry: no answer is stored on the new words",
          }[way],
          point: 9,
          seen: {
            after_the_press: after,
            first_sent: first,
            keys: new Set(sent.map((each) => each.key)).size,
            offered,
            offered_on_the_next_question: onTheOther,
            server,
            tries_before_stop: tries,
          },
          width: WIDE.width,
        });
      } finally {
        await context.close();
      }
    });
  }

  for (const what of ["rapid presses", "Retry"] as const) {
    row(`C ${what} ${caller.label}`, async ({ browser }) => {
      const seeded = await seed({ second: true });
      const { context, page } = await reader(browser, caller, WIDE);
      const sent: Record<string, unknown>[] = [];
      let refuse = what !== "rapid presses";
      await page.route(/\/api\/v[12]\/asks\/[^/]+\/answer$/, async (route) => {
        const request = route.request();
        if (request.method() !== "POST") return route.fallback();
        const id = new URL(request.url()).pathname.split("/").at(-2) ?? "";
        const body = request.postDataJSON() as Record<string, unknown>;
        sent.push({
          body,
          key: request.headers()["idempotency-key"]?.slice(0, 8) ?? "none",
          refused: refuse,
          target: seeded.names[id] ?? id,
        });
        if (refuse) {
          return route.fulfill({
            json: { code: "ASK_INPUT", error: "The probe refuses this answer." },
            status: 422,
          });
        }
        await sleep(1_500);
        await route.fallback().catch(() => undefined);
      });
      const stored = async (name: Name) => {
        const ask = (await getAsk(seeded.ids[name], { login: "alice" })) as {
          ask?: { answer?: unknown; state?: string };
          answer?: unknown;
          state?: string;
        };
        const one = ask.ask ?? ask;
        return { answer: one.answer ?? null, state: one.state ?? "unknown" };
      };
      const pick = async (name: Name, label: string) => {
        await clickRow(page, seeded, name);
        await until(page, seeded, 5_000, (seen) => seen.shown === name);
        await page.getByRole("radio", { name: label }).first().check({ timeout: 8_000 });
      };
      try {
        await page.goto(caller.address(seeded));
        await settled(page, seeded);
        // The next question holds a choice of its own, which a press too many would send.
        await pick("question", "Hold");
        await pick("second", "Anna");
        await page.getByRole("radio", { name: "Anna" }).first().focus();
        const presses = what === "rapid presses" ? 4 : 1;
        for (let press = 0; press < presses; press += 1) {
          await page.keyboard.press("Control+Enter");
          await sleep(90);
        }
        await page.waitForTimeout(5_000);
        const button = page
          .getByRole("button", { exact: true, name: "Retry" })
          .first();
        const offered = await button.isVisible();
        const words = offered ? await button.textContent() : null;
        if (what !== "rapid presses" && offered) {
          refuse = false;
          await button.click();
          await page.waitForTimeout(5_000);
        }
        const server = { question: await stored("question"), second: await stored("second") };
        const shown = await look(page, seeded);
        const targets = sent.map((each) => each.target);
        const same = new Set(sent.map((each) => JSON.stringify([each.target, each.body]))).size === 1;
        const untouched = server.question.state === "open";
        report({
          caller: caller.label,
          holds:
            sent.length === 0 || (what !== "rapid presses" && !offered)
              ? "UNKNOWN"
              : untouched &&
                (what === "rapid presses"
                  ? targets.length === 1 && targets[0] === "second" && server.second.state === "answered"
                  : targets.length === 2 && same && server.second.state === "answered"),
          part:
            what === "rapid presses"
              ? "four quick presses of Ctrl+Enter send one answer, to the question that was open"
              : "a refused answer, then Retry: the same target, words and version, stored once",
          point: 9,
          seen: { control: words, sent, server, shown: shown.shown },
          width: WIDE.width,
        });
      } finally {
        await context.close();
      }
    });
  }
}

for (const caller of chosen) {
  for (const { name: width, size } of WIDTHS) {
    row(`P2 place after Back ${width} ${caller.label}`, async ({ browser }) => {
      const seeded = await seed({ fillers: 10 });
      const { context, page } = await reader(browser, caller, size);
      const wide = width === "wide";
      try {
        for (const target of ["text2", "decision1"] as const) {
          await page.goto(caller.address(seeded));
          const { by, seen: before } = await goTo(page, seeded, target, wide);
          const ready = wide ? before.shown === target : before.focus === `row ${target}`;
          await navigateInApp(page, within(caller, `/issues/${seeded.key}/conversation`));
          await page.waitForTimeout(2_500);
          await page.goBack();
          const back = await until(page, seeded, 8_000, (seen) =>
            wide ? seen.shown === target : seen.focus === `row ${target}`
          );
          const spot = (seen: Look) => seen.rows.find((each) => each.name === target);
          const top = spot(back)?.top ?? 9_999;
          report({
            caller: caller.label,
            holds: !ready
              ? "UNKNOWN"
              : (wide ? back.shown === target : back.shown === "none") &&
                top >= 0 &&
                (spot(back)?.bottom ?? 9_999) <= size.height,
            part: `another page, then Back: the row ${target} is in the window`,
            point: 2,
            seen: {
              by,
              focus: [before.focus, back.focus],
              list_top: [before.listTop, back.listTop],
              row_top: [spot(before)?.top, spot(back)?.top],
              shown: back.shown,
            },
            width: size.width,
          });
        }
      } finally {
        await context.close();
      }
    });
  }
}

// The control of point 2: the reading finds the words of a place that does stand in the window,
// tells the two decisions apart, and finds none where the document stands at its start.
for (const caller of pages.length > 0 ? pages : [CALLERS.new as Caller]) row(`P2 control ${caller.label}`, async ({ browser }) => {
  const seeded = await seed();
  const { context, page } = await reader(browser, caller, WIDE);
  try {
    for (const name of ["none", "decision2", "text2"] as const) {
      await page.goto(within(caller, `/issues/${seeded.key}/artifacts/${seeded.planSlug}`));
      await until(page, seeded, 15_000, (seen) => seen.document !== "");
      if (name !== "none") {
        // Details quotes the same words, so look in the document alone.
        await page
          .locator(".ProseMirror")
          .getByText(PLACE[name] ?? "", { exact: false })
          .last()
          .scrollIntoViewIfNeeded();
      }
      const seen = await settled(page, seeded);
      const found = Object.keys(seen.documentPlaces).filter((each) => inPlace(seen, each));
      report({
        caller: caller.label,
        holds:
          name === "none"
            ? seen.document !== "" && !found.includes("decision2") && !found.includes("text2")
            : found.includes(name) && !found.includes("decision1") && !found.includes("text1"),
        part: `control: the document at ${name === "none" ? "its start" : name}`,
        point: 2,
        seen: { document: seen.document, found, places: placesIn(seen) },
        width: WIDE.width,
      });
    }
  } finally {
    await context.close();
  }
});

// ------------------------------------------------------------------ 2: ordinary links
for (const caller of chosen.filter((each) => !each.label.startsWith("Inbox"))) {
  for (const { name: width, size } of WIDTHS) row(`P2 links ${width} ${caller.label}`, async ({ browser }) => {
    const seeded = await seed();
    await editArtifact(
      seeded.planId,
      { ops: [{ find: FIRST_EDITION, op: "replace", with: SECOND_EDITION }] },
      asSession()
    );
    await createNamedVersion(seeded.planId, "second", { login: "alice" });
    await expect
      .poll(
        async () => ((await getArtifact(seeded.planId, { login: "alice" })).versions ?? []).length,
        seconds(30, "the document has two versions")
      )
      .toBeGreaterThan(1);
    const { context, page } = await reader(browser, caller, size);
    const words = async () => {
      await page.waitForTimeout(4_000);
      return page.evaluate(
        ([first, second, text]) => {
          const main = document.querySelector("main") ?? document.body;
          const shown = (main as HTMLElement).innerText;
          // Every drawn element in the window whose own words or chosen value name a version.
          const namesVersion = (root: Element) => {
            const found: string[] = [];
            for (const each of root.querySelectorAll("*")) {
              const rect = each.getBoundingClientRect();
              if (each.getClientRects().length === 0 || rect.top < 0 || rect.bottom > innerHeight) continue;
              if (each.closest("option") !== null) continue;
              const own =
                each instanceof HTMLSelectElement
                  ? (each.selectedOptions[0]?.text ?? "")
                  : each instanceof HTMLInputElement
                    ? each.value
                    : [...each.childNodes]
                        .filter((node) => node.nodeType === Node.TEXT_NODE)
                        .map((node) => (node as Text).data)
                        .join("");
              const words = /\b(?:version \d+|v\d+|current(?: version)?)\b/i.exec(own)?.[0];
              if (words === undefined) continue;
              found.push(`${each.tagName.toLowerCase()} "${words}" at ${Math.round(rect.top)}`);
            }
            return found;
          };
          return {
            at: `${location.pathname}${location.search}${location.hash}`,
            comment: shown.includes(text ?? ""),
            first: shown.includes(first ?? ""),
            names_version: namesVersion(main),
            not_found: /not found|no page here/i.test(shown),
            notes: /Plan note \d+:/.test(shown),
            second: shown.includes(second ?? ""),
          };
        },
        [FIRST_EDITION, SECOND_EDITION, WORDS.comment]
      );
    };
    const say = (part: string, holds: Verdict, seen: unknown) =>
      report({ caller: caller.label, holds, part, point: 2, seen, width: size.width });
    try {
      await page.goto(within(caller, `/issues/${seeded.key}/conversation`));
      const conversation = await words();
      say(
        "a link to the Conversation opens it",
        conversation.at.includes("/conversation") && conversation.comment,
        conversation
      );
      await page.goto(within(caller, `/issues/${seeded.key}/comments/${seeded.ids.comment}`));
      const comment = await words();
      say("a link to a comment in no document shows the comment", comment.comment, comment);
      await page.goto(within(caller, `/issues/${seeded.key}/artifacts/${seeded.planSlug}?v=1`));
      const pinned = await words();
      say(
        "a link that names version 1 opens version 1",
        pinned.first && !pinned.second && pinned.notes,
        pinned
      );
      await page.goto(within(caller, `/issues/${seeded.key}/artifacts/${seeded.planSlug}`));
      const latest = await words();
      const one = /"(?:version 1|v1)"/i;
      say(
        "an older version says in the window which version it is, and the latest does not",
        !pinned.first || !latest.second
          ? "UNKNOWN"
          : pinned.names_version.some((each) => one.test(each)) &&
              !latest.names_version.some((each) => one.test(each)),
        { latest: latest.names_version, pinned: pinned.names_version }
      );
      say(
        "a link to the document opens its latest text",
        latest.second && !latest.first && latest.notes,
        latest
      );
    } finally {
      await context.close();
    }
  });
}

// ------------------------------------------------------------------ 4: the bare address with Details open
interface Moment {
  readonly at: number;
  readonly box: number;
  readonly details: number;
  readonly focus: string;
  readonly history: string;
  readonly layout: string;
  readonly pane: string;
  readonly path: string;
  readonly rows: number;
  readonly selected: string;
}

/** Writes down every state the page goes through: after each change of the document, in each frame
 *  drawn, at each move of the focus and at each write of the address. */
function installTrace(): void {
  const moments: Moment[] = [];
  const bare = (id: string | null | undefined) => (id ?? "").replace(/^(reply|agent):/, "");
  const drawn = (element: Element | null): element is Element =>
    element !== null && element.getClientRects().length > 0;
  const wide = (element: Element | null) =>
    drawn(element) ? Math.round(element.getBoundingClientRect().width) : 0;
  const idOfRow = (element: Element | null | undefined) =>
    bare(element?.getAttribute("data-inbox-row") ?? element?.getAttribute("data-thread-row"));
  const read = (history: string) => {
    if (document.body === null) return;
    const root = document.querySelector(
      "[data-issue-threads], section[aria-label='Threads'], [data-testid='inbox-list']"
    );
    const rows = [...document.querySelectorAll("main [data-inbox-row], main [data-thread-row]")].filter(
      drawn
    );
    const pane = [
      ...document.querySelectorAll(
        "[data-testid='inbox-pane'], [data-testid='inbox-reading-view'], [data-issue-threads-pane], [data-thread-main]"
      ),
    ].find(drawn);
    const record = pane?.querySelector("[data-thread-record]")?.getAttribute("data-thread-record");
    const reading = (
      pane?.closest("[data-inbox-reading-row]") ?? pane?.querySelector("[data-inbox-reading-row]")
    )?.getAttribute("data-inbox-reading-row");
    const card =
      pane?.querySelector("[data-inbox-thread-card]")?.getAttribute("data-inbox-thread-card") ||
      pane?.querySelector("[data-ask-card]")?.getAttribute("data-ask-card");
    const active = document.activeElement;
    const next = {
      box: wide(root),
      details: wide(document.querySelector("[data-testid='desktop-margin-shell']")),
      focus:
        active === null || active === document.body
          ? "nothing"
          : idOfRow(active.closest("[data-inbox-row],[data-thread-row]")) ||
            (pane?.contains(active) === true ? "in the pane" : active.tagName.toLowerCase()),
      layout: document.querySelector("[data-issue-threads]")?.getAttribute("data-issue-threads") ?? "",
      pane: pane === undefined ? "no pane" : bare(record ?? reading ?? card) || "no thread",
      path: location.pathname + location.search,
      rows: rows.length,
      selected:
        rows
          .filter(
            (each) =>
              each.getAttribute("data-inbox-selected") === "true" ||
              each.querySelector("[aria-current='true'],[aria-current='page']") !== null
          )
          .map(idOfRow)
          .join(" and ") || "none",
    };
    const last = moments.at(-1);
    if (last !== undefined && history === "") {
      const { at: _at, history: _history, ...was } = last;
      if (JSON.stringify(was) === JSON.stringify(next)) return;
    }
    moments.push({ at: Math.round(performance.now()), history, ...next });
  };
  for (const name of ["pushState", "replaceState"] as const) {
    const write = history[name].bind(history);
    history[name] = (...args: Parameters<History["pushState"]>) => {
      write(...args);
      read(name);
    };
  }
  new MutationObserver(() => read("")).observe(document, {
    attributes: true,
    childList: true,
    subtree: true,
  });
  addEventListener("focusin", () => read(""), true);
  addEventListener("popstate", () => read("popstate"), true);
  const frame = () => {
    read("");
    requestAnimationFrame(frame);
  };
  requestAnimationFrame(frame);
  Object.assign(window, { listpaneTrace: moments });
}

const ENTRIES = [
  { box: 700, margin: 620, name: "little room", window: 1280 },
  { box: undefined, margin: 280, name: "room", window: 1680 },
] as const;

for (const caller of chosen.filter((each) => !each.label.startsWith("Inbox"))) {
  for (const entry of ENTRIES) {
    row(`P4 bare entry ${entry.name} ${caller.label}`, async ({ browser }) => {
      const seeded = await seed({ fillers: 4 });
      const threadReads: string[] = [];
      const issueReads: string[] = [];
      const { context, page } = await reader(
        browser,
        caller,
        { height: 900, width: entry.window },
        async (made, made_page) => {
          await made.addInitScript((width) => {
            localStorage.setItem("dispatch.shell.margin:alice", "shown");
            localStorage.setItem("dispatch.shell.margin-width:alice", String(width));
            localStorage.setItem("dispatch.shell.sidebar:alice", "hidden");
          }, entry.margin);
          if (entry.box !== undefined) {
            // Details lies over the page on the new issue page and is not drawn beside Threads on
            // today's, so nothing a reader does narrows the box below 832 px in this window. A
            // style does, from the first frame the box is in.
            await made.addInitScript((width) => {
              const hold = () => {
                const style = document.createElement("style");
                style.textContent = `:has(> [data-issue-threads]) { width: ${width}px !important; max-width: ${width}px !important }`;
                document.documentElement.append(style);
              };
              if (document.documentElement === null) {
                new MutationObserver((_, watch) => {
                  if (document.documentElement === null) return;
                  watch.disconnect();
                  hold();
                }).observe(document, { childList: true });
              } else hold();
            }, entry.box);
          }
          await made.addInitScript(installTrace);
          made_page.on("request", (request) => {
            if (request.method() === "GET") return;
            const { pathname } = new URL(request.url());
            const one = /\/me\/threads\/([^/]+)\/read$/.exec(pathname)?.[1];
            if (one !== undefined) threadReads.push(seeded.names[decodeURIComponent(one)] ?? one);
            if (/\/me\/issues\/[^/]+\/state$/.test(pathname)) {
              issueReads.push(request.postData()?.slice(0, 80) ?? "");
            }
          });
        }
      );
      const named = (id: string) =>
        id
          .split(" and ")
          .map((each) => seeded.names[each] ?? each)
          .join(" and ");
      const moments = async () =>
        (
          await page.evaluate(
            () => (window as unknown as { listpaneTrace: Moment[] }).listpaneTrace.slice()
          )
        ).map((each) => ({
          ...each,
          focus: named(each.focus),
          pane: named(each.pane),
          path: Object.entries(seeded.names).reduce(
            (path, [id, name]) => path.replaceAll(id, name),
            each.path
          ),
          selected: named(each.selected),
        }));
      const clear = () =>
        page.evaluate(() => {
          (window as unknown as { listpaneTrace: Moment[] }).listpaneTrace.length = 0;
        });
      const picked = (each: { pane: string; path: string; selected: string }) =>
        each.selected !== "none" ||
        !["no pane", "no thread"].includes(each.pane) ||
        /\/threads\/./.test(each.path);
      const say = (part: string, holds: Verdict, seen: unknown) =>
        report({ caller: caller.label, holds, part, point: 4, seen, width: entry.window });
      try {
        // Details is docked on another view of the issue first, so that Threads is entered with it open.
        await page.goto(`/issues/${seeded.key}/spec`);
        const shell = page.getByTestId("desktop-margin-shell");
        await page.waitForTimeout(2_500);
        if (!(await shell.isVisible())) {
          await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
          await page.keyboard.press("Shift+M");
          await page.waitForTimeout(1_200);
        }
        const docked = await shell.isVisible();
        for (const how of ["in the app", "by a load"] as const) {
          if (how === "by a load" && caller.newPage) continue; // a load closes Details there
          const at = `bare address, Details open, ${entry.name}, entered ${how}`;
          threadReads.length = 0;
          issueReads.length = 0;
          const before = await page.evaluate(() => history.length);
          if (how === "in the app") {
            await clear();
            await navigateInApp(page, caller.address(seeded));
          } else await page.goto(caller.address(seeded));
          await settled(page, seeded);
          await page.waitForTimeout(3_500);
          const seen = await moments();
          const withRows = seen.filter((each) => each.rows > 0);
          const last = seen.at(-1);
          const picks = seen.filter(picked);
          const after = await page.evaluate(() => history.length);
          const first = (await look(page, seeded)).rows[0]?.name;
          const facts = {
            box: last?.box,
            details: last?.details,
            details_open_before: docked,
            first_row: first,
            first_with_rows: withRows[0],
            history_steps: after - before,
            history_writes: seen.filter((each) => each.history !== "").map((each) => `${each.history} ${each.path}`),
            issue_marks: issueReads.slice(),
            moments: seen.length,
            picks: picks.slice(0, 4),
            settled: last,
            thread_marks: threadReads.slice(),
          };
          const fits = (last?.box ?? 0) >= 832;
          const sound = withRows.length > 0 && fits === (entry.name === "room");
          if (entry.name === "little room") {
            say(
              `${at}: the list alone, no pick and no mark at any moment`,
              !sound ? "UNKNOWN" : picks.length === 0 && threadReads.length === 0,
              facts
            );
          } else {
            const chosenRows = new Set(picks.map((each) => each.selected).filter((each) => each !== "none"));
            say(
              `${at}: the first visible row opens once`,
              !sound
                ? "UNKNOWN"
                : chosenRows.size === 1 && chosenRows.has(first ?? "") && last?.pane === first,
              facts
            );
          }
        }

        // The control: the page itself shows a pick for one frame; the trace must have it.
        await navigateInApp(page, `/issues/${seeded.key}/spec`);
        await page.waitForTimeout(1_500);
        await clear();
        await page.evaluate(() => {
          const watch = new MutationObserver(() => {
            const row = document.querySelector("main [data-inbox-row], main [data-thread-row]");
            if (row === null || row.getClientRects().length === 0) return;
            watch.disconnect();
            row.setAttribute("data-inbox-selected", "true");
            requestAnimationFrame(() => row.removeAttribute("data-inbox-selected"));
          });
          watch.observe(document, { childList: true, subtree: true });
        });
        await navigateInApp(page, caller.address(seeded));
        await settled(page, seeded);
        const planted = (await moments()).filter((each) => each.selected !== "none");
        say(`control, ${entry.name}: the trace sees a pick of one frame`, planted.length > 0, {
          length_ms: (planted.at(-1)?.at ?? 0) - (planted[0]?.at ?? 0),
          moments: planted.length,
          selected: planted[0]?.selected,
        });

        await navigateInApp(page, `/issues/${seeded.key}/spec`);
        await page.waitForTimeout(1_500);
        await navigateInApp(page, caller.address(seeded, "comment"));
        const direct = await until(page, seeded, 8_000, (each) => each.shown === "comment");
        say(
          `a direct link with Details open, ${entry.name}, shows its thread`,
          direct.shown === "comment",
          brief(direct)
        );
        await page.goBack();
        await page.waitForTimeout(1_500);
        const back = await page.evaluate(() => location.pathname);
        say(`Back from it, ${entry.name}, leaves Threads in one step`, back === `/issues/${seeded.key}/spec`, {
          after_back: back,
        });
      } finally {
        await context.close();
      }
    });
  }
}

// ------------------------------------------------------------------ 4: widths
const WINDOWS = [
  { details: false, name: "1023", sidebar: "hidden", width: 1023 },
  { details: false, name: "1024", sidebar: "hidden", width: 1024 },
  { details: false, name: "1100", sidebar: "hidden", width: 1100 },
  { details: false, name: "1280, no column docked", sidebar: "hidden", width: 1280 },
  { details: false, name: "1280, sidebar docked", sidebar: "shown", width: 1280 },
  { details: true, name: "1280, sidebar and Details docked", sidebar: "shown", width: 1280 },
  { details: true, name: "1100, Details docked", sidebar: "shown", width: 1100 },
  { details: true, name: "1024, Details docked", sidebar: "shown", width: 1024 },
] as const;

for (const font of [16, 20, 32] as const) {
  row(`P4 font ${font}`, async ({ browser }) => {
    test.setTimeout(800_000);
    const seeded = await seed({ fillers: 4 });
    const splits: Record<string, Record<string, string>> = {};
    for (const caller of chosen) {
      for (const window of WINDOWS) {
        if (window.details && caller.label.startsWith("Inbox")) continue;
        const { context, page } = await reader(browser, caller, { height: 900, width: window.width });
        try {
          await context.addInitScript(
            (shown) => localStorage.setItem("dispatch.shell.sidebar:alice", shown),
            window.sidebar
          );
          await page.goto(caller.address(seeded, "comment"));
          await setDefaultFont(page, font);
          await page.reload();
          await until(page, seeded, 8_000, (seen) => seen.shown === "comment");
          let docked = true;
          if (window.details) {
            const shell = page.getByTestId("desktop-margin-shell");
            if (!(await shell.isVisible())) {
              await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
              await page.keyboard.press("Shift+M");
              await page.waitForTimeout(800);
            }
            docked = await shell.isVisible();
          }
          const seen = await settled(page, seeded, 5_000);
          const box = await page.evaluate(() => {
            const drawn = (each: Element) => each.getClientRects().length > 0;
            const all = (selector: string) =>
              [...document.querySelectorAll<HTMLElement>(selector)].filter(drawn);
            const pane = all(
              "[data-testid='inbox-reading-view'], [data-issue-threads-pane], [data-testid='inbox-pane'], [data-thread-main]"
            )[0];
            const row = all("main [data-inbox-row], main [data-thread-row]")[0];
            const list = row?.closest<HTMLElement>(
              "[data-testid='inbox-list'], [data-issue-threads-scroller], [data-thread-list]"
            );
            const reach = (element: HTMLElement | undefined | null) => {
              if (element == null) return undefined;
              const rect = element.getBoundingClientRect();
              const left = Math.max(0, rect.left);
              const right = Math.min(innerWidth, rect.right);
              const top = Math.max(0, rect.top);
              const bottom = Math.min(innerHeight, rect.bottom);
              const covers = new Map<string, number>();
              let covered = 0;
              for (let across = 1; across <= 9; across += 1) {
                for (let down = 1; down <= 9; down += 1) {
                  const hit = document.elementFromPoint(
                    left + ((right - left) * across) / 10,
                    top + ((bottom - top) * down) / 10
                  );
                  if (hit === null || element.contains(hit) || hit.contains(element)) continue;
                  covered += 1;
                  const by = hit.closest("[data-testid],[aria-label]");
                  const name =
                    by?.getAttribute("data-testid") ?? by?.getAttribute("aria-label") ?? hit.tagName;
                  covers.set(name, (covers.get(name) ?? 0) + 1);
                }
              }
              const outside = [
                ...element.querySelectorAll<HTMLElement>("button, a, input, textarea, [role='button']"),
              ]
                .filter((each) => drawn(each) && each.getBoundingClientRect().width > 1)
                .filter((each) => {
                  const own = each.getBoundingClientRect();
                  return own.right > rect.right + 1 || own.left < rect.left - 1;
                })
                .map((each) => (each.getAttribute("aria-label") ?? each.textContent ?? "").slice(0, 30));
              const cut = [...element.querySelectorAll<HTMLElement>("*")]
                .filter((each) => {
                  const style = getComputedStyle(each);
                  return (
                    drawn(each) &&
                    each.clientWidth > 1 &&
                    /hidden|clip/.test(style.overflowX) &&
                    style.textOverflow !== "ellipsis" &&
                    each.scrollWidth > each.clientWidth + 1 &&
                    (each.textContent ?? "").trim().length > 2
                  );
                })
                .map((each) => (each.textContent ?? "").trim().slice(0, 30));
              return {
                covered,
                covered_by: [...covers].map(([name, count]) => `${name} ${count}`),
                cut: cut.slice(0, 5),
                left: Math.round(rect.left),
                outside: outside.slice(0, 5),
                right: Math.round(rect.right),
                width: Math.round(rect.width),
              };
            };
            const root = document.scrollingElement ?? document.documentElement;
            const details = document
              .querySelector("[data-testid='desktop-margin-shell']")
              ?.getBoundingClientRect();
            const past = [...document.querySelectorAll<HTMLElement>("body *")]
              .filter((each) => drawn(each) && each.getBoundingClientRect().right > innerWidth + 1)
              .filter((each) => list?.contains(each) !== true && pane?.contains(each) !== true)
              .map(
                (each) =>
                  `${each.tagName.toLowerCase()} ${(each.getAttribute("aria-label") ?? each.getAttribute("data-testid") ?? each.textContent ?? "").trim().slice(0, 30)}`
              );
            return {
              details: details === undefined ? 0 : Math.round(details.width),
              list: reach(list),
              past: past.slice(0, 3),
              pane: reach(pane),
              sideways: root.scrollWidth - root.clientWidth,
              window: innerWidth,
            };
          });
          const beside = box.list !== undefined && box.pane !== undefined;
          const split = beside ? "beside" : box.pane !== undefined ? "single" : "no thread";
          (splits[window.name] ??= {})[caller.label] = split;
          const clear = [box.list, box.pane].every(
            (part) =>
              part === undefined ||
              (part.covered === 0 &&
                part.left >= 0 &&
                part.right <= box.window + 1 &&
                part.outside.length === 0 &&
                part.cut.length === 0)
          );
          // Below its docking width Details is a drawer over the page, which covers by design.
          const overlaid =
            window.details &&
            [box.list, box.pane].some((part) =>
              part?.covered_by.some((each) => each.startsWith("issue-margin"))
            );
          report({
            caller: caller.label,
            holds:
              seen.shown !== "comment" || !docked || overlaid
                ? "UNKNOWN"
                : clear &&
                  (!beside || ((box.list?.width ?? 0) >= 320 && (box.pane?.width ?? 0) >= 480)),
            part: `nothing cut, covered or outside at ${window.name}, font ${font}`,
            point: 4,
            seen: { docked, ...(overlaid ? { details_is: "a drawer over the page" } : {}), split, ...box },
            width: window.width,
          });
          if (box.sideways > 1) {
            report({
              caller: caller.label,
              holds: false,
              part: `the page does not scroll sideways at ${window.name}, font ${font}`,
              point: 4,
              seen: { past: box.past, sideways: box.sideways },
              width: window.width,
            });
          }
          if (process.env.LISTPANE_SHOTS !== undefined) {
            await page.screenshot({
              path: `${process.env.LISTPANE_SHOTS}/${HEAD}-${caller.label}-${window.name}-${font}.png`.replaceAll(
                /[ ,']+/g,
                "-"
              ),
            });
          }
        } finally {
          await context.close();
        }
      }
    }
    for (const window of WINDOWS) {
      if (window.details) continue;
      const seen = splits[window.name] ?? {};
      const kinds = new Set(Object.values(seen));
      const expected = window.width >= 1024 ? "beside" : "single";
      report({
        caller: "all",
        holds: kinds.size === 0 ? "UNKNOWN" : kinds.size === 1 && kinds.has(expected),
        part: `the same layout in each caller at ${window.name}, font ${font}: ${expected}`,
        point: 4,
        seen,
        width: window.width,
      });
    }
  });
}
