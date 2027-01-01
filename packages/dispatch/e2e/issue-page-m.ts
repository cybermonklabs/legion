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
import { gotoIssue, issuePage, marginShell, openDetails } from "./issue-page";
import { expectOpeningLanded, focusRow, nodeRow, unfoldEveryBranch } from "./issue-page-g";
import { focusedNodeId, openEveryDeeperBranch } from "./issue-page-i";
import { settledState } from "./settled";

export function historyPanel(page: Page): Locator {
  return page.getByTestId("issue-history");
}

export async function showWholeHistory(page: Page): Promise<void> {
  await page
    .getByTestId("issue-history-newest")
    .getByRole("button", { exact: true, name: CONTROL_LABELS.show_history })
    .click();
  await expect(historyPanel(page), "Show the history drew no whole history").toBeVisible();
}

const DETAILS_SCROLLPORT = `(() => {
  const groups = document.querySelector('[data-testid="issue-property-groups"]');
  for (let node = groups?.parentElement; node != null; node = node.parentElement) {
    const overflow = getComputedStyle(node).overflowY;
    if ((overflow === "auto" || overflow === "scroll") && node.scrollHeight > node.clientHeight) {
      return node;
    }
  }
  return null;
})()`;

export function detailsViewport(page: Page): Promise<{ bottom: number; top: number }> {
  return page.evaluate(`(() => {
    const port = ${DETAILS_SCROLLPORT};
    if (port === null) return { bottom: window.innerHeight, top: 0 };
    const box = port.getBoundingClientRect();
    return { bottom: box.bottom, top: box.top };
  })()`) as Promise<{ bottom: number; top: number }>;
}

export function detailsScrollTop(page: Page): Promise<number> {
  return page.evaluate(`(() => {
    const port = ${DETAILS_SCROLLPORT};
    return port === null ? window.scrollY : port.scrollTop;
  })()`) as Promise<number>;
}

export function historyHeading(page: Page): Locator {
  return historyPanel(page).getByRole("heading", { exact: true, name: CONTROL_LABELS.history });
}

function literally(words: string): string {
  return words.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&");
}

const SHOW_MORE = new RegExp(
  `^${literally(CONTROL_LABELS.show_more)}(?: \\(\\d+\\+? ${literally(CONTROL_LABELS.show_more_left)}\\))?$`,
  "u"
);

export function historyShowMore(page: Page): Locator {
  return historyPanel(page).getByRole("button", { name: SHOW_MORE });
}

const READS_FIRST = new RegExp(
  `^${literally(CONTROL_LABELS.show_more)} \\((?:${Array.from({ length: PAGE_SIZE }, (_, index) => index + 1).join("|")})\\+ ${literally(CONTROL_LABELS.show_more_left)}\\)$`,
  "u"
);

export function historyNextPage(page: Page): Locator {
  return historyPanel(page).getByRole("button", { name: READS_FIRST });
}

export type HistoryShowMoreState =
  | "counted"
  | "gone"
  | "reading"
  | "reads"
  | "stopped"
  | "uncounted";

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

export function expectShowMoreCounts(
  state: HistoryShowMoreState,
  messages: { readonly stopped: string; readonly uncounted: string }
): void {
  expect(state, messages.uncounted).not.toBe("uncounted");
  expect(state, messages.stopped).not.toBe("stopped");
}

export function isOlderPageRead(url: URL, key: string): boolean {
  return url.pathname === `/api/v1/issues/${key}/events` && url.searchParams.has("before");
}

export function isReadMarkRead(url: URL, key: string): boolean {
  return (
    url.pathname === `/api/v1/issues/${key}/events` &&
    [...url.searchParams.keys()].sort().join(",") === "limit,order" &&
    url.searchParams.get("limit") === "1" &&
    url.searchParams.get("order") === "desc"
  );
}

export function olderPageAnswered(page: Page, key: string): Promise<Response> {
  return page.waitForResponse((response) => isOlderPageRead(new URL(response.url()), key));
}

export function historyItem(page: Page, id: string): Locator {
  return historyPanel(page).locator(`[data-history-item="${id}"]`);
}

export function historyEntries(page: Page): Locator {
  return historyPanel(page).locator("[data-event-seq]");
}

export interface HistoryDayRead {
  readonly date: string;
  readonly label: string;
  readonly today: boolean;
}

export function historyDayOf(page: Page, at: string): Promise<HistoryDayRead> {
  return page.evaluate(
    ({ time, words }) => {
      const key = (moment: Date) =>
        `${moment.getFullYear()}-${String(moment.getMonth() + 1).padStart(2, "0")}-${String(moment.getDate()).padStart(2, "0")}`;
      const today = key(new Date());
      const date = key(new Date(time));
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

export async function newestHistoryEntry(page: Page): Promise<Locator> {
  const entry = historyEntries(page).first();
  await expect(entry, "the history's newest entry is not drawn").toBeVisible();
  return entry;
}

export function focusedNodeFacts(page: Page): Locator {
  return marginShell(page).getByTestId("focused-node-facts");
}

export async function rowFacts(page: Page, issueKey: string, id: string): Promise<Locator> {
  await gotoIssue(page, `/issues/${issueKey}/conversation`);
  await expectOpeningLanded(page);
  return focusedRowFacts(page, id);
}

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

export function askFacts(page: Page, issueKey: string, askId: string): Promise<Locator> {
  return rowFacts(page, issueKey, askId);
}

export async function primarySpec(key: string): Promise<ArtifactWithTrees> {
  const spec = ((await getIssue(key)).artifacts ?? []).find((artifact) => artifact.primary);
  if (spec === undefined) throw new Error(`${key} holds no spec`);
  return spec;
}

export async function expectDashboardDrawn(page: Page, what: string): Promise<void> {
  await expect(issuePage(page), `${what} drew no [data-issue-page]`).toHaveCount(1);
  await expect(
    page.locator("[data-dashboard]"),
    `${what} drew no Dashboard on the new page`
  ).toBeVisible();
}

export function stepRun(page: Page, id: string): Locator {
  return historyPanel(page).locator(`[data-step-run="${id}"]`);
}

export function historyRuns(page: Page): Promise<string[]> {
  return historyPanel(page)
    .locator("[data-step-run]")
    .evaluateAll((runs) => runs.map((run) => run.getAttribute("data-step-run") ?? ""));
}

export function stepTask(page: Page, task: string): Locator {
  return historyPanel(page).locator(`[data-step-task="${task}"]`);
}

export function taskRuns(page: Page, task: string): Locator {
  return historyPanel(page)
    .locator("[data-step-run]")
    .filter({
      has: page.locator('[data-step-field="task"] > dd', {
        hasText: new RegExp(`^${literally(task)}$`, "u"),
      }),
    });
}

export function handoffLineOf(page: Page, id: string): Locator {
  return historyPanel(page).locator(`[data-handoff-line="${id}"]`);
}

export function handoffFoldControl(page: Page, id: string): Locator {
  return historyPanel(page).locator(`[data-handoff-line="${id}"] ~ span button[aria-expanded]`);
}

export function handoffFieldsOf(page: Page, id: string): Locator {
  return historyPanel(page).locator(`[data-handoff-line="${id}"] ~ span [data-handoff-field]`);
}

export interface HeldBodiesRead {
  readonly answeredAt: () => number | undefined;
  readonly ids: readonly string[];
  readonly left: () => readonly string[] | undefined;
  readonly release: () => Promise<void>;
  readonly sentAt: number;
}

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

export interface BandPlace {
  readonly above: boolean;
  readonly edge: boolean;
  readonly near: boolean;
}

export function bandPlaces(page: Page, ids: readonly string[]): Promise<Record<string, BandPlace>> {
  return historyPanel(page).evaluate((history, handoffs) => {
    let box: HTMLElement | null = history.parentElement;
    while (box !== null && !["auto", "scroll"].includes(getComputedStyle(box).overflowY)) {
      box = box.parentElement;
    }
    const view = box === null ? { bottom: innerHeight, top: 0 } : box.getBoundingClientRect();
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

export function whollyInHistoryView(part: Locator): Promise<boolean> {
  return part.evaluate((element) => {
    let box: HTMLElement | null = element.parentElement;
    while (box !== null && !["auto", "scroll"].includes(getComputedStyle(box).overflowY)) {
      box = box.parentElement;
    }
    const view = box === null ? { bottom: innerHeight, top: 0 } : box.getBoundingClientRect();
    const at = element.getBoundingClientRect();
    return at.height > 0 && at.top >= view.top - 1 && at.bottom <= view.bottom + 1;
  });
}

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

export async function expectHandoffLanded(
  page: Page,
  entry: string,
  id: string,
  what: string
): Promise<void> {
  await expect(marginShell(page), `${what}: the address did not open Details`).toBeVisible();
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

export interface StepsReads {
  answered(index: number): boolean;
  quietFor(ms: number): boolean;
  sent(): number;
}

export function watchStepsReads(page: Page, key: string): StepsReads {
  const path = `/api/v1/issues/${key}/steps`;
  const reads: { answeredAt: number | undefined; readonly request: Request }[] = [];
  page.on("request", (request) => {
    if (request.method() === "GET" && new URL(request.url()).pathname === path) {
      reads.push({ answeredAt: undefined, request });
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
    quietFor: (ms) =>
      reads.every((read) => read.answeredAt !== undefined && Date.now() - read.answeredAt >= ms),
    sent: () => reads.length,
  };
}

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

export function runValuesUnread(page: Page): Promise<string[]> {
  return historyPanel(page).evaluate((history) => {
    let box: HTMLElement | null = history.parentElement;
    while (box !== null && !["auto", "scroll"].includes(getComputedStyle(box).overflowY)) {
      box = box.parentElement;
    }
    if (box === null) return ["the history is in no box that scrolls"];
    const found: string[] = [];
    if (box.scrollWidth > box.clientWidth) {
      found.push(`Details scrolls sideways: ${box.scrollWidth} px in ${box.clientWidth} px`);
    }
    const sides = box.getBoundingClientRect();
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

export function daemonOf(project: string) {
  return {
    actor: { id: `legion-daemon:${project}`, kind: "session" as const },
    as: "agent" as const,
  };
}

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

export async function putPlan(
  key: string,
  tasks: PlanTaskInput[],
  artifactId: string = crypto.randomUUID()
): Promise<void> {
  const input: PlanRecordInput = {
    actor: daemonOf(issueProject(key)).actor,
    artifact_id: artifactId,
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
