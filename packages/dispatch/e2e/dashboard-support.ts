/** What the rows of Dashboard on both pages read it by - today's page
 *  (`e2e/issue-dashboard-today.e2e.ts`) and the new one (`e2e/issue-page-dashboard.e2e.ts`): the
 *  words of its parts, which main the server is, the locators of what waits on the reader, and
 *  the reads R8 names for its first load, told apart from the shell's own. */

import { VIEW_LOADING } from "../web/src/features/issue-page/view-loading-line";
import {
  type DashboardSeed,
  type MainHolds,
  mainHolds,
  ROUNDS,
  type TwoQuestionsSeed,
  type WaitingItem,
} from "./dashboard-seed";
import { expect, type Locator, type Page, test } from "./test";
import { type ApiRequest, type ApiRequests, watchApiRequests } from "./traffic";

/** The eight steps of the track, in order (R3). */
export const STEPS = [
  "Admitted",
  "Planning",
  "Implementing",
  "Testing",
  "Reviewing",
  "Accepting",
  "Retro",
  "Merging",
] as const;

/** The rounds each counted step carries: the seed's handoffs of its phase (R3). */
const STEP_ROUNDS: Readonly<Partial<Record<(typeof STEPS)[number], number>>> = {
  Implementing: ROUNDS.implement,
  Planning: ROUNDS.plan,
  Reviewing: ROUNDS.review,
  Testing: ROUNDS.test,
};

/** Each step of the track as it reads over the seed's rounds (`writeRounds`): its name, and the
 *  count of its rounds where it has any. */
export const STEP_ROWS: readonly RegExp[] = STEPS.map((step) => {
  const rounds = STEP_ROUNDS[step] ?? 0;
  return new RegExp(rounds === 0 ? `^${step}$` : `^${step}\\s*${rounds}$`);
});

/** The role words of each claim state (R7): any other state reads "in another state", and a
 *  `retired` claim is not listed. */
export const ROLE_WORDS: Readonly<Record<string, string>> = {
  failed: "failed",
  idle: "idle",
  launch_uncertain: "starting",
  launching: "starting",
  queued: "starting",
  ready: "idle",
  registered: "idle",
  shim_connected: "starting",
  suspended: "paused",
  working: "in a turn",
};

export const TILES = {
  children: "Children done",
  met: "Statements met",
  passed: "Checks passed",
  questions: "Questions waiting on others",
} as const;

/** Reads which main this run's server is once per worker, in a `beforeAll` of the file that calls
 *  it (R27), and answers what it read; a row that asks before the hook ran fails. */
export function mainOfThisRun(): () => MainHolds {
  let holds: MainHolds | undefined;
  test.beforeAll(async () => {
    holds = await mainHolds();
  });
  return () => {
    if (holds === undefined) throw new Error("the file's beforeAll read no main");
    return holds;
  };
}

/** `text` as a pattern that matches it literally. */
export function literal(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** What waits on the reader, inside `root`: today's tab panel, or the new page's root. */
export function waitingOf(root: Locator): Locator {
  return root.getByRole("region", { exact: true, name: "Waiting on you" });
}

export function itemsOf(waiting: Locator): Locator {
  return waiting.locator('[data-testid^="dashboard-item-"]');
}

export function testIdOf(item: WaitingItem): string {
  return `dashboard-item-${item.kind}-${item.id}`;
}

export function itemOf(waiting: Locator, item: WaitingItem): Locator {
  return waiting.getByTestId(testIdOf(item));
}

/** The test id of each item drawn, in the order drawn. */
export function drawnItems(waiting: Locator): Promise<string[]> {
  return itemsOf(waiting).evaluateAll((items) =>
    items.map((item) => item.getAttribute("data-testid") ?? "")
  );
}

export function countOf(waiting: Locator): Locator {
  return waiting.getByTestId("dashboard-waiting-count");
}

export function nextFive(waiting: Locator): Locator {
  return waiting.getByRole("button", { name: /^Show the next five/ });
}

/** Draws every item of the list: one press of the control for each five past the first. */
export async function drawEveryItem(waiting: Locator, seed: DashboardSeed): Promise<void> {
  await expect(countOf(waiting)).toHaveText(String(seed.items.length));
  for (let drawn = 5; drawn < seed.items.length; drawn += 5) await nextFive(waiting).click();
  await expect(itemsOf(waiting)).toHaveCount(seed.items.length);
}

/** Whether `request` writes issue `key`'s priority, as the header's digits do
 *  (`PATCH /api/v1/issues/{key}`), or its pin, as Shift+P does
 *  (`PUT /api/v1/me/issues/{key}/state`). */
function writesPriorityOrPin(request: ApiRequest, key: string): boolean {
  const issue = `/api/v1/issues/${encodeURIComponent(key)}`;
  const state = `/api/v1/me/issues/${encodeURIComponent(key)}/state`;
  const path = request.path.split("?")[0];
  return (
    (request.method === "PATCH" && path === issue) || (request.method === "PUT" && path === state)
  );
}

/** The row of an answer by keyboard on either page, once the page has drawn `waiting`, its list
 *  of what waits, over `seed`: the newest question answered by keyboard, its words typed in its
 *  answer box and then Ctrl+Enter, leaves the list, and the focus is on the other question's
 *  item itself. That item holds an ask to answer, so the page's keys that write the issue are
 *  the ask's there: `2` writes no priority and Shift+P pins nothing. */
export async function expectAnswerHandsFocusOn(
  page: Page,
  waiting: Locator,
  seed: TwoQuestionsSeed
): Promise<void> {
  const traffic = watchApiRequests(page);
  const newer: WaitingItem = { id: seed.newer, kind: "question" };
  const older: WaitingItem = { id: seed.older, kind: "question" };
  await expect
    .poll(() => drawnItems(waiting), { message: "the list does not draw the two questions" })
    .toEqual([testIdOf(newer), testIdOf(older)]);
  await itemOf(waiting, newer).locator("[data-ask-answer]").click();
  await page.keyboard.type("The newest first.");
  await page.keyboard.press("Control+Enter");
  await expect(itemOf(waiting, newer), "the answered question stays in the list").toHaveCount(0);
  await expect
    .poll(() => page.evaluate(() => document.activeElement?.getAttribute("data-testid") ?? null), {
      message: "the focus is not on the other question's item",
    })
    .toBe(testIdOf(older));
  await page.keyboard.press("2");
  await page.keyboard.press("Shift+P");
  // A write the keys sent is in flight until it answers, so the page goes quiet only after it.
  await expect
    .poll(() => traffic.quietFor(500), {
      intervals: [100],
      message: "the page never went quiet after the keys",
      timeout: 30_000,
    })
    .toBe(true);
  expect(
    traffic.requests.filter((request) => writesPriorityOrPin(request, seed.key)),
    "a key wrote the issue's priority or its pin"
  ).toEqual([]);
}

/** The tiles that wait on the asks, coverage and results reads, each with the line it says while
 *  they are held. */
const HELD_TILES = [
  ["met", "Loading which checks serve each statement and the checks' results…"],
  ["passed", "Loading the checks' results…"],
  ["questions", "Loading the questions…"],
] as const;

/** Holds Dashboard's reads of `key`'s open asks, coverage and results, and answers the one that
 *  lets them go. */
export async function holdCountReads(page: Page, key: string): Promise<() => void> {
  const held = Promise.withResolvers<void>();
  const issue = `/api/v1/issues/${key}`;
  await page.route(
    (url) =>
      (url.pathname === `${issue}/asks` && url.search === "?state=open") ||
      url.pathname === `${issue}/coverage` ||
      url.pathname === `${issue}/results`,
    async (route) => {
      await held.promise;
      await route.continue();
    }
  );
  return held.resolve;
}

/** The tile named `name` among Progress's tiles: the box that draws its name. */
function tileBox(progress: Locator, name: string): Locator {
  return progress.locator(":scope > div > div").filter({ hasText: name });
}

/** The row of the counts while their reads are held on either page, once the page has drawn
 *  `root`, Dashboard's panel or the new page's root, over `seed` with its open asks, coverage and
 *  results reads held (`holdCountReads`), and `release` the call that lets them go: each count
 *  says what it waits for, in a status line, and draws no number, Children done draws its own,
 *  and once the reads answer each count draws the number the seed made. */
export async function expectCountsWaitForReads(
  root: Locator,
  seed: DashboardSeed,
  release: () => void
): Promise<void> {
  const waiting = waitingOf(root);
  const progress = root.getByRole("region", { exact: true, name: "Progress" });
  const line = waiting.locator(VIEW_LOADING);
  await expect(line, "Waiting on you says nothing of the reads it waits for").toHaveText(
    "Loading the questions and which checks serve each statement…"
  );
  await expect(line).toHaveAttribute("role", "status");
  await expect(
    countOf(waiting),
    "Waiting on you draws a number while its reads are held"
  ).toHaveCount(0);
  for (const [tile, words] of HELD_TILES) {
    const box = tileBox(progress, TILES[tile]);
    await expect(box.locator(VIEW_LOADING), `${TILES[tile]} says nothing`).toHaveText(words);
    await expect(box.locator(VIEW_LOADING)).toHaveAttribute("role", "status");
    await expect(box.getByRole("meter"), `${TILES[tile]} draws a meter`).toHaveCount(0);
    await expect(box, `${TILES[tile]} draws a number`).not.toContainText(/\d+ \/ \d+/);
  }
  // Children done is the issue read's alone, which answered.
  await expect(
    progress.getByRole("button", { name: new RegExp(`^${TILES.children}`) }).getByRole("meter")
  ).toHaveAttribute("aria-valuenow", String(seed.tiles.children.ids.length));

  release();
  await expect(countOf(waiting)).toHaveText(String(seed.items.length));
  await expect(line).toHaveCount(0);
  for (const [tile, name] of Object.entries(TILES) as [keyof typeof TILES, string][]) {
    const meter = progress.getByRole("button", { name: new RegExp(`^${name}`) }).getByRole("meter");
    await expect(meter, `the ${name} tile`).toHaveAttribute(
      "aria-valuenow",
      String(seed.tiles[tile].ids.length)
    );
    await expect(meter, `the ${name} tile`).toHaveAttribute(
      "aria-valuemax",
      String(seed.tiles[tile].whole)
    );
  }
}

/** Whether a read of Dashboard's first load is one R8 names on this main, for `seed`: the issue,
 *  its open asks, its handoffs, its Legion state, the reader's unread replies of the issue with
 *  no `limit`, the own route of each thread drawn, the decisions and the Changes' comments of
 *  the decisions document, the results and the coverage, the batched reference targets, and a
 *  picture's version with the summary. Where dispatch://INFRA-1253 is on main, its tree read. R8
 *  names one set of reads for both pages. */
export function namedByR8(seed: DashboardSeed, method: string, sent: URL): boolean {
  if (method !== "GET") return false;
  const issue = `/api/v1/issues/${seed.key}`;
  const query = [...sent.searchParams]
    .map(([name, value]) => `${name}=${value}`)
    .sort()
    .join("&");
  const threads = seed.items.filter((item) => item.kind === "thread").map((item) => item.id);
  switch (sent.pathname) {
    case issue:
    case `${issue}/handoffs`:
    case `${issue}/legion`:
    case `${issue}/decisions`:
    case `${issue}/results`:
    case `${issue}/coverage`:
    case `${issue}/summary`:
      return query === "";
    case `${issue}/asks`:
      return query === "state=open";
    case "/api/v1/me/replies":
      return query === `issue=${seed.key}&state=unread`;
    case `${issue}/comments`:
      return query === `artifact=${seed.decisionsDocumentId}`;
    case "/api/v1/reference-targets":
      return true;
    case `${issue}/tree`:
      return seed.holds.treeRead;
  }
  const own = /^\/api\/v1\/(?:comments|issues\/[^/]+\/messages)\/([^/]+)$/.exec(sent.pathname);
  if (own !== null) return threads.includes(own[1] ?? "");
  return new RegExp(`^${literal(issue)}/artifacts/[^/]+/versions/\\d+$`).test(sent.pathname);
}

/** A read's method and route, by which a page's read is matched to the shell's. */
function routeOf(sent: ApiRequest): string {
  return `${sent.method} ${sent.route}`;
}

/** The routes `shell`, a page of the same view with no Dashboard, read since its last `reset`. */
export function shellRoutesOf(shell: ApiRequests): ReadonlySet<string> {
  return new Set(shell.requests.map(routeOf));
}

/** The shell's own polls: the reads of no issue that `shell`, a page of the same view with no
 *  Dashboard, made as it loaded - the agents registry and the credential requests among them.
 *  They repeat on their own clock, on either page, at any time after: a window `shell` polled in
 *  is no window the other page polls in. A read of the issue is held to the windows a row reads. */
export function shellPollsOf(shell: ApiRequests): ReadonlySet<string> {
  return new Set(shell.requests.filter((sent) => !sent.route.includes("/issues/")).map(routeOf));
}

/** Each of `requests` whose route is neither one of `shellRoutes` nor one of `shellPolls`: what
 *  the page sent beside the shell. */
export function beyondShell(
  requests: readonly ApiRequest[],
  shellRoutes: ReadonlySet<string>,
  shellPolls: ReadonlySet<string>
): ApiRequest[] {
  return requests.filter(
    (sent) => !shellRoutes.has(routeOf(sent)) && !shellPolls.has(routeOf(sent))
  );
}
