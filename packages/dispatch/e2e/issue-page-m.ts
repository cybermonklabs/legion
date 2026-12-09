import type {
  ArtifactWithTrees,
  PlanRecordInput,
  PlanTaskInput,
  StepExperimentInput,
} from "@legion/contracts";
import { expect, type Locator, type Page, type Request, type Response } from "@playwright/test";

import { routeUrl } from "../web/src/api/paths";
import type { GraphReferences, HandoffBodies } from "../web/src/api/types";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PAGE_SIZE, showMoreName } from "../web/src/features/issue-page/show-more-fixture";
import { issueProject } from "../web/src/lib/issue-key";
import { baseUrl, e2eAgentToken, getIssue } from "./api";
import { gotoIssue, issuePage, issueSidebar, openDetails } from "./issue-page";
import { focusRow, nodeRow, unfoldEveryBranch } from "./issue-page-g";
import { focusedNodeId, openEveryDeeperBranch } from "./issue-page-i";
import { settledState } from "./settled";

/**
 * What the rows of `e2e/issue-page-m.e2e.ts` read of Details on the new issue page: the
 * history, the runs and the handoffs it holds, the facts of the focused row, and the way to them;
 * `putStepExperiment` and `putPlan`, the two writes of their seeds that `e2e/api.ts` has no
 * wrapper for; `referencesTo`, the read of what references a node that a seed waits on;
 * `daemonOf`, the Legion daemon of a project as their seed's writes name it;
 * `expectDashboardDrawn`, the check that the new page stands with Dashboard drawn in it; and
 * `expectHandoffLanded`, the check that Details stands at the handoff a page address names.
 *
 * This file is those rows' own, and the reading list's drivers of Details' history
 * (`e2e/reading-conversation.e2e.ts`) take its `historyItem`, `historyPanel` and `daemonOf`, as
 * part L's rows of the box do its `daemonOf` (`e2e/issue-page-l.ts`'s `seedHistoryTurns`) and its
 * `historyItem` (`e2e/issue-page-l.e2e.ts`), and Dashboard's press rows
 * (`e2e/issue-page-dashboard.e2e.ts`) its `expectHandoffLanded` and `historyPanel`: it imports
 * the readers of `e2e/issue-page.ts`, `e2e/issue-page-g.ts` and `e2e/issue-page-i.ts`,
 * `settledState` of `e2e/settled.ts`, and `baseUrl`, `e2eAgentToken` and `getIssue` of
 * `e2e/api.ts`, and copies none of them.
 *
 * The DOM a row reads, all of it inside the sidebar (`[data-issue-sidebar]`), which holds every
 * property the Details panel held (the design's Part 2, 11.2). Its History group draws the three
 * newest events and "Show the history"; the whole list below is what that control, or an address
 * of the history, draws in their place (`showWholeHistory` of `e2e/issue-page.ts`):
 *
 * - **The history** `[data-testid="issue-history"]`, a `section` named "History"
 *   (`IssueHistory.tsx`). Each day is `[data-history-day="<YYYY-MM-DD>"]`, drawn open under its
 *   line, a `p` that names the day; each entry carries `data-history-entry` and `data-event-seq`
 *   (0 for every thread, whose first turn's event the history's read of the log leaves out); a
 *   turn of an agents' thread is `[data-history-item="<id>"]`, its Reply `[data-history-reply]`
 *   and its time the link `[data-history-time]`; an upload run is `[data-history-uploads="<n>"]`.
 *   Under the last entry drawn stands one control, Show more, "Show more (<n> left)" while entries
 *   read are left to draw, its count `[data-history-left]` and "<n>+" while an older page of the
 *   log is unread; a press that would leave no entry read and not drawn reads that page first,
 *   the control reading `loading_older`, "Loading older", meanwhile, and the control goes once the
 *   whole log is drawn.
 * - **The facts** `[data-testid="focused-node-facts"]`, carrying `data-focused-node` with the
 *   focused node's id, or the issue's key with no node focused (`FocusedNodeFacts.tsx`); its
 *   deliveries are `[data-deliveries] li`, its controls `[data-focused-controls]`, and what
 *   references the row is `[data-node-references]` (`node-references/NodeReferences.tsx`).
 * - **The people** in the People group: "Subscribers" and the row
 *   `[data-sidebar-row="Collaborators"]` (`IssueSidebarGroups.tsx`).
 * - **The runs and the handoffs**, entries of the history (`history-entries.tsx`): under the
 *   history's heading the line `[data-step-variant]` where the newest run names an experiment;
 *   then, still above the entries, each task the plan says something of or none of whose steps
 *   has run a `section` "Task <task>" `[data-step-task="<task>"]` with its `h3`
 *   (`history-tasks.tsx`), holding the line of the tasks it needs `[data-step-needs]`, the list of
 *   the steps the plan gives it `[data-step-planned]`, and the line `[data-step-no-run]` where
 *   none of its steps has run; each run `[data-step-run="<record id>"]`, each of its labelled
 *   values `[data-step-field="<field>"]`, its label the `dt` and its value the `dd`; each
 *   handoff, in its own entry or in its run's, its line `[data-handoff-line="<id>"]`, then a
 *   `span` holding its fold control (a button carrying `aria-expanded`) and its fields
 *   `[data-handoff-field="<key>"]`, a list in them an `ol`, an object a `dl` of
 *   `[data-handoff-key="<key>"]`. The entry a handoff's page address names carries
 *   `aria-current="true"`, and an address of no handoff of the issue draws
 *   `[data-handoff-missing]` under the heading.
 */

/** The issue's history, in Details. */
export function historyPanel(page: Page): Locator {
  return page.getByTestId("issue-history");
}

/** The history's heading, "History", in Details. */
export function historyHeading(page: Page): Locator {
  return historyPanel(page).getByRole("heading", { exact: true, name: CONTROL_LABELS.history });
}

/** Escapes `words` for a regular expression, so the page's words match as written. */
function literally(words: string): string {
  return words.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&");
}

/** Show more's name, with or without its count of the entries left: "Show more (25 left)",
 *  "Show more (3+ left)" or "Show more". */
const SHOW_MORE = new RegExp(
  `^${literally(CONTROL_LABELS.show_more)}(?: \\(\\d+\\+? ${literally(CONTROL_LABELS.show_more_left)}\\))?$`,
  "u"
);

/** The history's Show more, the one control under its last entry drawn, whatever its count says:
 *  it draws the next entries, reading the log's next page first where it holds too few. */
export function historyShowMore(page: Page): Locator {
  return historyPanel(page).getByRole("button", { name: SHOW_MORE });
}

/** Show more's name where its press reads the log's next page before it draws: "Show more
 *  (<n>+ left)" with `n` from 1 to `PAGE_SIZE`, so no more entries are read and not drawn than a
 *  press draws, and at least one is: "0+" is no such name (`historyShowMoreState`'s `stopped`). */
const READS_FIRST = new RegExp(
  `^${literally(CONTROL_LABELS.show_more)} \\((?:${Array.from({ length: PAGE_SIZE }, (_, index) => index + 1).join("|")})\\+ ${literally(CONTROL_LABELS.show_more_left)}\\)$`,
  "u"
);

/** The history's Show more where its press reads the log's next page before it draws the next
 *  entries: it says "<n>+" with `n` from 1 to `PAGE_SIZE`. */
export function historyNextPage(page: Page): Locator {
  return historyPanel(page).getByRole("button", { name: READS_FIRST });
}

/** What the history's Show more says (`historyShowMoreState`). */
export type HistoryShowMoreState =
  | "counted"
  | "gone"
  | "reading"
  | "reads"
  | "stopped"
  | "uncounted";

/** What the history's Show more says, read once the page shows one of them: `reads` where its
 *  press reads the log's next page before it draws (`historyNextPage`); `stopped` where it says
 *  "0+", the history having drawn every entry it read and stopped with an older page of the log
 *  unread, which it reads only once Show more is pressed (`IssueHistory.tsx`); `counted` where it
 *  says how many entries read are left and its press draws the next ones; `uncounted` where it
 *  says no number; `reading` while it reads; and `gone` where the history has drawn entries and
 *  no control stands under them. */
export function historyShowMoreState(page: Page): Promise<HistoryShowMoreState> {
  const busy = 'button[aria-busy="true"]';
  return settledState("the history's Show more", [
    ["reads", historyNextPage(page)],
    ["stopped", historyPanel(page).getByRole("button", { exact: true, name: showMoreName("0+") })],
    ["counted", historyShowMore(page).filter({ has: page.locator("[data-history-left]") })],
    [
      "uncounted",
      historyPanel(page).getByRole("button", { exact: true, name: CONTROL_LABELS.show_more }),
    ],
    ["reading", historyPanel(page).locator(busy)],
    [
      "gone",
      historyPanel(page)
        .filter({ has: page.locator("[data-event-seq]") })
        .filter({ hasNot: page.getByRole("button", { name: SHOW_MORE }) })
        .filter({ hasNot: page.locator(busy) }),
    ],
  ]);
}

/** Fails where `state`, what the history's Show more says (`historyShowMoreState`), is no number
 *  (`uncounted`) or "0+" (`stopped`), with the message of that one: at an address that names no
 *  entry older than the log read so far, the history says how many entries are left while any
 *  may be, and its first view and each press read on until more entries are read than they draw. */
export function expectShowMoreCounts(
  state: HistoryShowMoreState,
  messages: { readonly stopped: string; readonly uncounted: string }
): void {
  expect(state, messages.uncounted).not.toBe("uncounted");
  expect(state, messages.stopped).not.toBe("stopped");
}

/** Whether `url` is a read of a page of issue `key`'s log older than the first (`GET
 *  /api/v1/issues/<key>/events` with `before`), the read the history sends for entries it holds
 *  too few of. */
export function isOlderPageRead(url: URL, key: string): boolean {
  return url.pathname === `/api/v1/issues/${key}/events` && url.searchParams.has("before");
}

/** Whether `url` is the read mark's read of issue `key`'s log (`IssueReadMark.tsx`, part L, on
 *  `main`): the issue's newest event, `limit=1&order=desc` and nothing else, which the new page
 *  sends to mark the issue read once the reader reaches the outline's end. It is no read of
 *  Details, so a row that counts Details' reads leaves it out. */
export function isReadMarkRead(url: URL, key: string): boolean {
  return (
    url.pathname === `/api/v1/issues/${key}/events` &&
    [...url.searchParams.keys()].sort().join(",") === "limit,order" &&
    url.searchParams.get("limit") === "1" &&
    url.searchParams.get("order") === "desc"
  );
}

/** The answer to the history's read of a page of issue `key`'s log older than the first, the
 *  read the history sends before it draws where it holds too few entries, and the one Show more
 *  sends where its press reads the next page first (`historyNextPage`), waited for from the call
 *  on: a row calls it before what sends that read. */
export function olderPageAnswered(page: Page, key: string): Promise<Response> {
  return page.waitForResponse((response) => isOlderPageRead(new URL(response.url()), key));
}

/** One turn of an agents' thread in the history, by the comment's or the message's id. */
export function historyItem(page: Page, id: string): Locator {
  return historyPanel(page).locator(`[data-history-item="${id}"]`);
}

/** Every entry of the history, newest first. */
export function historyEntries(page: Page): Locator {
  return historyPanel(page).locator("[data-event-seq]");
}

/**
 * The day the history files a time under, worked out in the page from the browser's own clock as
 * the page works it out at each render: the local date (`dateKey` of
 * `features/activity/activity-model.ts`), which `data-history-day` carries, and the name the
 * day's line reads, "Today", "Yesterday" or the date written out (`buildHistory`, `dayLabel`).
 * The server stamps each seed with its own time, so a seed made before the reader's midnight and
 * read after it is a day before the reader's today: a row names a day by this, never by "Today"
 * or "Yesterday" written out.
 */
export interface HistoryDayRead {
  readonly date: string;
  readonly label: string;
  readonly today: boolean;
}

/** The day the history files the time `at` under, and its name (`HistoryDayRead`). */
export function historyDayOf(page: Page, at: string): Promise<HistoryDayRead> {
  return page.evaluate(
    ({ time, words }) => {
      const key = (moment: Date) =>
        `${moment.getFullYear()}-${String(moment.getMonth() + 1).padStart(2, "0")}-${String(moment.getDate()).padStart(2, "0")}`;
      const today = key(new Date());
      const date = key(new Date(time));
      // Yesterday is read back from today's noon, as the page reads it.
      const noon = new Date(`${today}T12:00:00`);
      noon.setDate(noon.getDate() - 1);
      const [year, month, day] = date.split("-").map(Number);
      const written = new Intl.DateTimeFormat(undefined, {
        day: "numeric",
        month: "long",
        weekday: "long",
        ...(date.slice(0, 4) === today.slice(0, 4) ? {} : { year: "numeric" }),
      }).format(new Date(year ?? 1970, (month ?? 1) - 1, day ?? 1));
      const label = date === today ? words.today : date === key(noon) ? words.yesterday : written;
      return { date, label, today: date === today };
    },
    {
      time: at,
      words: { today: CONTROL_LABELS.history_today, yesterday: CONTROL_LABELS.history_yesterday },
    }
  );
}

/**
 * Waits until the history draws `entry`, the entry of a seed made at `at`, found by its id
 * (`historyItem`, `[data-event-seq]`, ...), in the day the page files `at` under
 * (`historyDayOf`). Every day is drawn open, and the page reads its today from the browser's
 * clock at each render, so a seed made before the reader's midnight and drawn after it stands in
 * a day before today: no row assumes which day a seed falls in.
 */
export async function seededHistoryEntry(page: Page, entry: Locator, at: string): Promise<Locator> {
  const { date } = await historyDayOf(page, at);
  const what = `the history's entry ${entry.toString()}, of ${date}`;
  await expect(entry, `${what} is not drawn`).toBeVisible();
  await expect(
    entry.locator("xpath=ancestor::li[@data-history-day][1]"),
    `${what} is drawn in another day`
  ).toHaveAttribute("data-history-day", date);
  return entry;
}

/** Waits until the history draws its newest entry, whatever seed it is: the first entry of its
 *  first day. */
export async function newestHistoryEntry(page: Page): Promise<Locator> {
  const entry = historyEntries(page).first();
  await expect(entry, "the history's newest entry is not drawn").toBeVisible();
  return entry;
}

/** The facts of the row the reader's focus is on, in the sidebar's "The row you are on" group
 *  (the design's Part 2, 11.2; they stood in the Details panel before). */
export function focusedNodeFacts(page: Page): Locator {
  return issueSidebar(page).getByTestId("focused-node-facts");
}

/**
 * Opens the issue's conversation (`/issues/<key>/conversation`, which draws the outline), puts
 * the focus on node `id`'s row as a reader's press does, and opens Details at its facts. An
 * item's own address (`/asks/<id>`, `/comments/<id>`) does not put the focus on its node yet, so
 * a row reaches the node through the outline instead (`focusedRowFacts`).
 */
export async function rowFacts(page: Page, issueKey: string, id: string): Promise<Locator> {
  await gotoIssue(page, `/issues/${issueKey}/conversation`);
  return focusedRowFacts(page, id);
}

/**
 * On a page already on the issue, puts the focus on node `id`'s row and opens Details at its
 * facts. The comments, messages and questions arrive after the tree (`useIssueTree.ts`), and a
 * node that arrives late may arrive folded, so every branch the outline folds is opened again
 * until the row is drawn, as `expectSeedDrawn` does.
 */
export async function focusedRowFacts(page: Page, id: string): Promise<Locator> {
  await expect
    .poll(async () => {
      await unfoldEveryBranch(page);
      await openEveryDeeperBranch(page);
      return nodeRow(page, id).count();
    }, `${id} is never drawn as a row of the outline`)
    .toBeGreaterThan(0);
  await focusRow(page, id);
  await expect.poll(() => focusedNodeId(page), `${id} did not take the focus`).toBe(id);
  await openDetails(page);
  const facts = focusedNodeFacts(page);
  await expect(facts).toHaveAttribute("data-focused-node", id);
  return facts;
}

/** The facts of the ask `askId`, focused through the outline (`rowFacts`): its hand-on control,
 *  who it is asked of, its edit history, who its answer reaches and its asker's copy handles
 *  are there. */
export function askFacts(page: Page, issueKey: string, askId: string): Promise<Locator> {
  return rowFacts(page, issueKey, askId);
}

/** The primary spec of issue `key`, read through `getIssue`; throws when the issue holds none. */
export async function primarySpec(key: string): Promise<ArtifactWithTrees> {
  const spec = ((await getIssue(key)).artifacts ?? []).find((artifact) => artifact.primary);
  if (spec === undefined) throw new Error(`${key} holds no spec`);
  return spec;
}

/** Waits for the new page to stand with Dashboard drawn in it: one `[data-issue-page]`, and
 *  `[data-dashboard]` in sight. `what` names what the row did to get there, in both failures. */
export async function expectDashboardDrawn(page: Page, what: string): Promise<void> {
  await expect(issuePage(page), `${what} drew no [data-issue-page]`).toHaveCount(1);
  await expect(
    page.locator("[data-dashboard]"),
    `${what} drew no Dashboard on the new page`
  ).toBeVisible();
}

/** One run of the issue's steps, by its record's id: its entry in the history. */
export function stepRun(page: Page, id: string): Locator {
  return historyPanel(page).locator(`[data-step-run="${id}"]`);
}

/** The ids of the runs the history draws, newest first. */
export function historyRuns(page: Page): Promise<string[]> {
  return historyPanel(page)
    .locator("[data-step-run]")
    .evaluateAll((runs) => runs.map((run) => run.getAttribute("data-step-run") ?? ""));
}

/** The group of one task under the history's heading, above its entries, by the task. */
export function stepTask(page: Page, task: string): Locator {
  return historyPanel(page).locator(`[data-step-task="${task}"]`);
}

/** The entries of the runs of one task in the history, by the task each entry names. */
export function taskRuns(page: Page, task: string): Locator {
  return historyPanel(page)
    .locator("[data-step-run]")
    .filter({
      has: page.locator('[data-step-field="task"] > dd', {
        hasText: new RegExp(`^${literally(task)}$`, "u"),
      }),
    });
}

/** The line of handoff `id` in the history, in its own entry or in its run's: when, who, its
 *  phase and its version. */
export function handoffLineOf(page: Page, id: string): Locator {
  return historyPanel(page).locator(`[data-handoff-line="${id}"]`);
}

/** The control that folds handoff `id`'s fields and opens them again. */
export function handoffFoldControl(page: Page, id: string): Locator {
  return historyPanel(page).locator(`[data-handoff-line="${id}"] ~ span > button[aria-expanded]`);
}

/** Handoff `id`'s fields, as the history draws them open. */
export function handoffFieldsOf(page: Page, id: string): Locator {
  return historyPanel(page).locator(`[data-handoff-line="${id}"] ~ span [data-handoff-field]`);
}

/** One read of an issue's handoff bodies the page sent (`GET /api/v1/issues/<key>/handoffs/bodies`),
 *  as `holdBodiesReads` holds it. */
export interface HeldBodiesRead {
  /** When its answer reached the page, by the row's clock, or undefined while it is held or out. */
  readonly answeredAt: () => number | undefined;
  /** The ids it asks for, in the order asked. */
  readonly ids: readonly string[];
  /** The ids its answer left (`left`), or undefined while it is held or out. */
  readonly left: () => readonly string[] | undefined;
  /** Lets it through to the server, and resolves once its answer has reached the page. */
  readonly release: () => Promise<void>;
  /** When the page sent it, by the row's clock. */
  readonly sentAt: number;
}

/** Holds each read of issue `key`'s handoff bodies the page sends from the call on until the row
 *  releases it (`HeldBodiesRead`), or, once `passAll` is called, lets each through as it comes,
 *  the ones held then among them. `reads` lists them in the order sent, and `sentBy(index,
 *  deadline)` answers read `index` of them as soon as the page sends it, or undefined where the
 *  page has not sent it by `deadline`, a time by the row's clock. */
export async function holdBodiesReads(
  page: Page,
  key: string
): Promise<{
  readonly passAll: () => void;
  readonly reads: readonly HeldBodiesRead[];
  readonly sentBy: (index: number, deadline: number) => Promise<HeldBodiesRead | undefined>;
}> {
  const reads: HeldBodiesRead[] = [];
  const gates: (() => void)[] = [];
  const waiting: (() => void)[] = [];
  let passing = false;
  const path = `/api/v1/issues/${key}/handoffs/bodies`;
  await page.route(
    (url) => url.pathname === path,
    async (route) => {
      const gate = Promise.withResolvers<void>();
      const answered = Promise.withResolvers<void>();
      let answeredAt: number | undefined;
      let left: readonly string[] | undefined;
      reads.push({
        answeredAt: () => answeredAt,
        ids: (new URL(route.request().url()).searchParams.get("ids") ?? "").split(","),
        left: () => left,
        release: async () => {
          gate.resolve();
          await answered.promise;
        },
        sentAt: Date.now(),
      });
      for (const wake of waiting.splice(0)) wake();
      gates.push(gate.resolve);
      if (passing) gate.resolve();
      await gate.promise;
      const response = await route.fetch();
      await route.fulfill({ response });
      answeredAt = Date.now();
      const answer: HandoffBodies = await response.json();
      left = answer.left ?? [];
      answered.resolve();
    }
  );
  return {
    passAll: () => {
      passing = true;
      for (const open of gates) open();
    },
    reads,
    sentBy: async (index, deadline) => {
      while (reads[index] === undefined && Date.now() < deadline) {
        const sent = Promise.withResolvers<void>();
        waiting.push(sent.resolve);
        const timer = setTimeout(sent.resolve, deadline - Date.now());
        await sent.promise;
        clearTimeout(timer);
      }
      return reads[index];
    },
  };
}

/** Where a handoff's open fields stand against the band the history reads bodies in: the view of
 *  the box Details scrolls in, and one screen of it above and below (`clamp-measurer.ts`'s
 *  `NEAR_BAND`, which `handoff-band.ts`'s band reads). */
export interface BandPlace {
  /** Whether the place lies wholly above the view. */
  readonly above: boolean;
  /** Whether the place lies within a few pixels of an edge of the band, where the page's observer
   *  and this measure, which read the box's sides a little apart, can differ. */
  readonly edge: boolean;
  /** Whether the place crosses the band. */
  readonly near: boolean;
}

/** Where the open fields of each handoff of `ids` stand against the band (`BandPlace`): its place,
 *  the `span` that follows its line and holds its fold control and its fields. A handoff the
 *  history does not draw, under its Show more, stands nowhere near. */
export function bandPlaces(page: Page, ids: readonly string[]): Promise<Record<string, BandPlace>> {
  return historyPanel(page).evaluate((history, handoffs) => {
    let box: HTMLElement | null = history.parentElement;
    while (box !== null && !["auto", "scroll"].includes(getComputedStyle(box).overflowY)) {
      box = box.parentElement;
    }
    // Where no box of its own scrolls the history the page is that box, and its view is the
    // band the page places content in: the window less its `scroll-padding`, which keeps the
    // band that stays at the top clear of whatever a scroll brings into view (`styles.css`).
    const paddingOf = (style: CSSStyleDeclaration, side: "Bottom" | "Top") =>
      Number.parseFloat(side === "Top" ? style.scrollPaddingTop : style.scrollPaddingBottom) || 0;
    const onPage = getComputedStyle(document.documentElement);
    const view =
      box === null
        ? {
            bottom: innerHeight - paddingOf(onPage, "Bottom"),
            top: paddingOf(onPage, "Top"),
          }
        : box.getBoundingClientRect();
    const screen = view.bottom - view.top;
    const band = { bottom: view.bottom + screen, top: view.top - screen };
    const places: Record<string, { above: boolean; edge: boolean; near: boolean }> = {};
    for (const id of handoffs) {
      const place = history.querySelector(`[data-handoff-line="${CSS.escape(id)}"] ~ span`);
      const at = place?.getBoundingClientRect();
      places[id] =
        at === undefined
          ? { above: false, edge: false, near: false }
          : {
              above: at.bottom <= view.top,
              edge: Math.abs(at.top - band.bottom) < 4 || Math.abs(at.bottom - band.top) < 4,
              near: at.top < band.bottom && at.bottom > band.top,
            };
    }
    return places;
  }, ids);
}

/** Whether `part` of the history stands wholly in the view of the box Details scrolls in, to a
 *  pixel, as `bandPlaces` finds that box. */
export function whollyInHistoryView(part: Locator): Promise<boolean> {
  return part.evaluate((element) => {
    let box: HTMLElement | null = element.parentElement;
    while (box !== null && !["auto", "scroll"].includes(getComputedStyle(box).overflowY)) {
      box = box.parentElement;
    }
    const onPage = getComputedStyle(document.documentElement);
    const view =
      box === null
        ? {
            bottom: innerHeight - (Number.parseFloat(onPage.scrollPaddingBottom) || 0),
            top: Number.parseFloat(onPage.scrollPaddingTop) || 0,
          }
        : box.getBoundingClientRect();
    const at = element.getBoundingClientRect();
    return at.height > 0 && at.top >= view.top - 1 && at.bottom <= view.bottom + 1;
  });
}

/** The days the history draws that are not drawn open, by their `data-history-day`: one that
 *  holds no entry, or holds an entry that draws no box. */
export function historyDaysNotOpen(page: Page): Promise<string[]> {
  return historyPanel(page).evaluate((history) =>
    [...history.querySelectorAll("[data-history-day]")].flatMap((day) => {
      const entries = [...day.querySelectorAll(":scope > ol > [data-history-entry]")];
      return entries.length === 0 || entries.some((entry) => entry.getClientRects().length === 0)
        ? [day.getAttribute("data-history-day") ?? ""]
        : [];
    })
  );
}

/**
 * Waits until the history at a handoff's page address has landed on handoff `id`, whose entry is
 * `entry`: Details open, the entry marked, the handoff drawn open with its fields and its line
 * wholly in Details' view, and no day of the history folded. `what` names the case.
 */
export async function expectHandoffLanded(
  page: Page,
  entry: string,
  id: string,
  what: string
): Promise<void> {
  await expect(historyPanel(page), `${what}: the address drew no whole history`).toBeVisible();
  await expect(
    historyPanel(page).locator(`[data-history-entry="${entry}"]`),
    `${what}: the address did not mark the entry that holds the handoff`
  ).toHaveAttribute("aria-current", "true");
  await expect(
    handoffFoldControl(page, id),
    `${what}: the address left the handoff folded`
  ).toHaveAttribute("aria-expanded", "true");
  await expect(
    handoffFieldsOf(page, id).first(),
    `${what}: the handoff's fields are not drawn`
  ).toBeVisible();
  await expect
    .poll(() => whollyInHistoryView(handoffLineOf(page, id)), {
      message: `${what}: the handoff is not in Details' view`,
    })
    .toBe(true);
  expect(await historyDaysNotOpen(page), `${what}: a day of the history is folded`).toEqual([]);
}

/** The page's reads of one issue's steps, as `watchStepsReads` sees them, counted from 0 in the
 *  order the page sent them since the watch began. */
export interface StepsReads {
  /** Whether read `index` has its answer. */
  answered(index: number): boolean;
  /** When read `index` was answered, by the row's clock, or undefined while it is out. */
  answeredAt(index: number): number | undefined;
  /** Whether no read is out and none has been sent or answered for the last `ms`. */
  quietFor(ms: number): boolean;
  /** How many reads the page has sent. */
  sent(): number;
  /** When read `index` was sent, by the row's clock. */
  sentAt(index: number): number | undefined;
}

/** Watches the page's reads of issue `key`'s steps (`GET /api/v1/issues/<key>/steps`) from the
 *  call on, so a row calls it before the page could send one. A read the network failed counts
 *  as answered, as one with a status does: either way it is no longer out. */
export function watchStepsReads(page: Page, key: string): StepsReads {
  const path = `/api/v1/issues/${key}/steps`;
  const reads: {
    answeredAt: number | undefined;
    readonly request: Request;
    readonly sentAt: number;
  }[] = [];
  page.on("request", (request) => {
    if (request.method() === "GET" && new URL(request.url()).pathname === path) {
      reads.push({ answeredAt: undefined, request, sentAt: Date.now() });
    }
  });
  const answer = (request: Request) => {
    const read = reads.find((each) => each.request === request);
    if (read !== undefined) read.answeredAt = Date.now();
  };
  page.on("requestfinished", answer);
  page.on("requestfailed", answer);
  return {
    answered: (index) => reads[index]?.answeredAt !== undefined,
    answeredAt: (index) => reads[index]?.answeredAt,
    quietFor: (ms) =>
      reads.every((read) => read.answeredAt !== undefined && Date.now() - read.answeredAt >= ms),
    sent: () => reads.length,
    sentAt: (index) => reads[index]?.sentAt,
  };
}

/** What the history draws of the instant `at` in a run's start or end, worked out in the page
 *  from the browser's own locale, zone and clock, as the Steps tab draws a run's start and end:
 *  the date, with its year where it is not this one, and the time of day. */
export function drawnInstant(page: Page, at: string): Promise<string> {
  return page.evaluate((iso) => {
    const date = new Date(iso);
    const day = new Intl.DateTimeFormat(undefined, {
      day: "numeric",
      month: "short",
      ...(date.getFullYear() === new Date().getFullYear() ? {} : { year: "numeric" }),
    });
    const time = new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit" });
    return `${day.format(date)} ${time.format(date)}`;
  }, at);
}

/**
 * What keeps a value of a run from being read whole, one line each, or none: the box the
 * history scrolls in - the nearest box above it that scrolls, or the page itself where none
 * does, since the sidebar holds the history in the page's own flow (the design's Part 2, 11.2)
 * - scrolling sideways; and each run's value wider than its own box, standing out past a side
 * of that box, or cut by an ellipsis or a line clamp on it or inside it.
 */
export function runValuesUnread(page: Page): Promise<string[]> {
  return historyPanel(page).evaluate((history) => {
    let box: HTMLElement | null = history.parentElement;
    while (box !== null && !["auto", "scroll"].includes(getComputedStyle(box).overflowY)) {
      box = box.parentElement;
    }
    const found: string[] = [];
    const scrolls = box ?? document.documentElement;
    if (scrolls.scrollWidth > scrolls.clientWidth) {
      found.push(
        `the history's box scrolls sideways: ${scrolls.scrollWidth} px in ${scrolls.clientWidth} px`
      );
    }
    const sides =
      box === null
        ? { left: 0, right: document.documentElement.clientWidth }
        : box.getBoundingClientRect();
    for (const value of history.querySelectorAll<HTMLElement>("[data-step-field] > dd")) {
      const field = value.parentElement?.getAttribute("data-step-field");
      const run = value.closest("[data-step-run]")?.getAttribute("data-step-run");
      const what = `${field} of ${run} ("${value.textContent}")`;
      if (value.scrollWidth > value.clientWidth) {
        found.push(`${what} is ${value.scrollWidth} px in ${value.clientWidth} px`);
      }
      const at = value.getBoundingClientRect();
      if (at.left < sides.left - 1 || at.right > sides.right + 1) {
        found.push(
          `${what} stands out of Details, ${at.left}-${at.right} in ${sides.left}-${sides.right}`
        );
      }
      for (const part of [value, ...value.querySelectorAll<HTMLElement>("*")]) {
        const style = getComputedStyle(part);
        if (style.textOverflow === "ellipsis" || style.webkitLineClamp !== "none") {
          found.push(`${what} is cut by ${part.tagName}'s ellipsis or line clamp`);
        }
      }
    }
    return found;
  });
}

/**
 * Each field of each entry of the history that does not fit its entry's box (the plan's D17, in
 * place of an `assertFitsItsBox` no file declares): a run's labelled value
 * (`[data-step-field]`), a handoff's field (`[data-handoff-field]`) and each key of an object in
 * it (`[data-handoff-key]`), measured against the box of the entry it stands in
 * (`[data-history-entry]`): one whose box stands past a side of its entry's, or whose content is
 * wider than its own box, is named with its sizes. A field inside the box a list or an object of
 * a handoff scrolls in (`overflow: auto`) is measured against that box, which bounds it.
 */
export function fieldsPastTheirEntry(page: Page): Promise<string[]> {
  return historyPanel(page).evaluate((history) => {
    const found: string[] = [];
    const fields = history.querySelectorAll<HTMLElement>(
      "[data-step-field], [data-handoff-field], [data-handoff-key]"
    );
    for (const field of fields) {
      const entry = field.closest<HTMLElement>("[data-history-entry]");
      const name =
        field.getAttribute("data-step-field") ??
        field.getAttribute("data-handoff-field") ??
        field.getAttribute("data-handoff-key");
      const what = `${name} of ${entry?.getAttribute("data-history-entry")}`;
      if (entry === null) {
        found.push(`${what} stands in no entry`);
        continue;
      }
      let scroller: HTMLElement | null = field.parentElement;
      while (scroller !== null && scroller !== entry) {
        if (["auto", "scroll"].includes(getComputedStyle(scroller).overflowX)) break;
        scroller = scroller.parentElement;
      }
      const bound = (scroller ?? entry).getBoundingClientRect();
      const at = field.getBoundingClientRect();
      if (at.left < bound.left - 1 || at.right > bound.right + 1) {
        found.push(
          `${what} stands past its box, ${at.left}-${at.right} in ${bound.left}-${bound.right}`
        );
      }
      if (field.scrollWidth > field.clientWidth + 1) {
        found.push(`${what} is ${field.scrollWidth} px in ${field.clientWidth} px`);
      }
    }
    return found;
  });
}

/** The Legion daemon of `project`, which writes on the project's issues as the session
 *  `legion-daemon:<PROJECT>`: a message it writes with no target begins a thread the history
 *  holds whole, whoever writes in it (`agents-only.ts`), and it is the one writer the steps'
 *  routes admit for that project's issues. */
export function daemonOf(project: string) {
  return {
    actor: { id: `legion-daemon:${project}`, kind: "session" as const },
    as: "agent" as const,
  };
}

/**
 * Sends `input` to the route `route` of issue `key` (`params` holding the rest of its path) as the
 * Legion daemon of the issue's project writes there: a PUT under the agent bearer, `input`
 * naming the session of `daemonOf`, the one writer the steps' routes admit for that project's
 * issues. It throws, naming `what`, the status and the body, where the answer is not ok.
 */
async function putAsDaemon(
  route: string,
  params: { readonly id: string; readonly key: string },
  input: object,
  what: string
): Promise<void> {
  const response = await fetch(new URL(routeUrl(route, params), baseUrl), {
    body: JSON.stringify(input),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "PUT",
  });
  if (!response.ok) {
    throw new Error(`${what} failed: ${response.status} ${await response.text()}`);
  }
}

/**
 * Writes the experiment and the variant of run `id` of issue `key`, as the Legion daemon of the
 * issue's project writes them after it has written the run
 * (`PUT /api/v1/issues/{key}/steps/{id}/experiment`, `putAsDaemon`).
 */
export async function putStepExperiment(
  key: string,
  id: string,
  drawn: Pick<StepExperimentInput, "experiment" | "variant">
): Promise<void> {
  const input: StepExperimentInput = {
    actor: daemonOf(issueProject(key)).actor,
    ...drawn,
  };
  await putAsDaemon(
    "/api/v1/issues/{key}/steps/{id}/experiment",
    { id, key },
    input,
    `write the experiment of run ${id} of ${key}`
  );
}

/**
 * Writes the plan the first run of issue `key` ran from, with its tasks `tasks` in their order,
 * as the Legion daemon of the issue's project writes it when the run's work starts
 * (`PUT /api/v1/issues/{key}/plans/{id}`, `putAsDaemon`): an owner's plan at version 1 of its
 * document. The read of the steps takes each task's steps and needs from the plan alone and opens
 * no document, so the plan names a document id no artifact holds, as the server's own tests of
 * that read do. A task written with no `needs` has them not recorded, as a daemon of the release
 * before writes it.
 */
export async function putPlan(key: string, tasks: PlanTaskInput[]): Promise<void> {
  const input: PlanRecordInput = {
    actor: daemonOf(issueProject(key)).actor,
    artifact_id: crypto.randomUUID(),
    generation: 1,
    source: "owner",
    tasks,
    version: 1,
  };
  await putAsDaemon(
    "/api/v1/issues/{key}/plans/{id}",
    { id: crypto.randomUUID(), key },
    input,
    `write the plan of ${key}`
  );
}

/**
 * What references `reference`, as the references read answers it under the agent bearer
 * (`GET /api/v1/references?to=`), which the list of what references a row reads. A document's
 * mention reaches it once the document's index has placed the mention in its block, after the
 * version that holds it is written, and the list reads it once, when the reader opens it, so a
 * seed waits on this for such a mention before the page loads. It throws, naming the reference,
 * the status and the body, where the answer is not ok.
 */
export async function referencesTo(reference: string): Promise<GraphReferences> {
  const response = await fetch(
    new URL(routeUrl("/api/v1/references", {}, { to: reference }), baseUrl),
    { headers: { Authorization: `Bearer ${e2eAgentToken}` } }
  );
  if (!response.ok) {
    throw new Error(
      `read what references ${reference} failed: ${response.status} ${await response.text()}`
    );
  }
  return (await response.json()) as GraphReferences;
}
