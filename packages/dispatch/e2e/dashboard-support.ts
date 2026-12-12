/** What the rows of Dashboard on both pages read it by - today's page
 *  (`e2e/issue-dashboard-today.e2e.ts`) and the new one (`e2e/issue-page-dashboard.e2e.ts`): the
 *  words of its parts, which main the server is, the locators of what waits on the reader, the
 *  reads R8 names for its first load, told apart from the shell's own, and what the rows that
 *  press the phase track read before the press. */

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import {
  type DashboardSeed,
  type HandoffPhase,
  type MainHolds,
  mainHolds,
  ROUNDS,
  type RoundIds,
  roundSummary,
  type WaitingItem,
} from "./dashboard-seed";
import { expect, type Locator, test } from "./test";
import { type ApiRequest, type ApiRequests, expectLoadSettled } from "./traffic";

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

export type Step = (typeof STEPS)[number];

/** The phase whose handoffs each counted step counts (R3). */
const STEP_PHASES: Readonly<Partial<Record<Step, HandoffPhase>>> = {
  Implementing: "implement",
  Planning: "plan",
  Reviewing: "review",
  Testing: "test",
};

/** The rounds each step carries: the seed's handoffs of its phase (R3), none for a step that
 *  takes no handoff. */
function roundsOf(step: Step): number {
  const phase = STEP_PHASES[step];
  return phase === undefined ? 0 : ROUNDS[phase];
}

/** Each step of the track as it reads over the seed's rounds (`writeRounds`): its name, and the
 *  count of its rounds where it has any. */
export const STEP_ROWS: readonly RegExp[] = STEPS.map((step) => {
  const rounds = roundsOf(step);
  return new RegExp(rounds === 0 ? `^${step}$` : `^${step}\\s*${rounds}$`);
});

/** The steps the seed's rounds make links, in the track's order: each counted step with a round,
 *  which leaves Reviewing out. */
export const LINKED_STEPS: readonly Step[] = STEPS.filter((step) => roundsOf(step) > 0);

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

/** Whether a read of Dashboard's first load is one R8 names on this main, for `seed`: the issue,
 *  its open asks, its handoffs, its Legion state, the reader's unread replies of the issue with
 *  no `limit`, the own route of each thread drawn, the decisions and the Changes' comments of
 *  the decisions document, the results and the coverage, the batched reference targets, and a
 *  picture's version with the summary. Where main holds the tree read, the issue's tree. R8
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

/** The new page's R8 reads: DashboardTab and useWaitingItems share the brief issue and the
 *  view's counts-sized results, asks and coverage. Drawn threads keep their own whole reads,
 *  and drawn citations use the batched names read. Pictures use the issue's artifact list,
 *  so neither a summary nor the whole results, coverage or issue is read. */
export function namedByNewPageR8(seed: DashboardSeed, method: string, sent: URL): boolean {
  if (method !== "GET") return false;
  const issue = `/api/v1/issues/${seed.key}`;
  const query = [...sent.searchParams]
    .map(([name, value]) => `${name}=${value}`)
    .sort()
    .join("&");
  switch (sent.pathname) {
    case issue:
      return query === "artifacts=brief";
    case `${issue}/handoffs`:
    case `${issue}/legion`:
      return query === "";
    case `${issue}/decisions`:
      return query === "outline=true";
    case `${issue}/results`:
      return query === "check_words=none&results=standing";
    case `${issue}/coverage`:
      return query === "words=none";
    case `${issue}/asks`:
      return query === "state=open" || query === "state=all&words=none";
    case "/api/v1/me/replies":
      return query === `issue=${seed.key}&state=unread`;
    case `${issue}/comments`:
      return query === `artifact=${seed.decisionsDocumentId}`;
    case "/api/v1/reference-targets":
      return true;
  }
  const threads = seed.items.filter((item) => item.kind === "thread").map((item) => item.id);
  const own = /^\/api\/v1\/(?:asks|comments|issues\/[^/]+\/messages)\/([^/]+)$/.exec(sent.pathname);
  if (own !== null) return query === "" && threads.includes(own[1] ?? "");
  return (
    query === "" &&
    new RegExp(`^${literal(issue)}/artifacts/[^/]+/versions/\\d+$`).test(sent.pathname)
  );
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

/** The link of `step` in the phase track `track`, by its name, which its count follows. */
export function phaseLink(track: Locator, step: Step): Locator {
  return track.getByRole("link", { name: new RegExp(`^${step}\\b`) });
}

/** The phase track's region inside `view`, Dashboard's own view or the page that holds it, once
 *  it draws the eight steps with the seed's rounds (`STEP_ROWS`), failing the row where Dashboard
 *  draws no track. */
export async function roundsTrack(view: Locator): Promise<Locator> {
  const track = view.getByRole("region", { exact: true, name: "Phase" });
  await expect(track, "Dashboard draws no phase track").toBeVisible();
  await expect(track.getByRole("listitem")).toHaveText(STEP_ROWS);
  return track;
}

/** The handoffs `rounds` holds of `step`'s phase, oldest first: none for a step that takes no
 *  handoff. */
function idsOf(rounds: RoundIds, step: Step): readonly string[] {
  const phase = STEP_PHASES[step];
  return phase === undefined ? [] : rounds[phase];
}

/** The newest of the handoffs `rounds` holds of `step`'s phase: the last `writeRounds` wrote. */
export function newestOf(rounds: RoundIds, step: Step): string {
  const id = idsOf(rounds, step).at(-1);
  if (id === undefined) throw new Error(`the seed wrote no handoff of ${step}`);
  return id;
}

/** Every handoff `rounds` holds of `step`'s phase but the newest, oldest first. */
export function olderOf(rounds: RoundIds, step: Step): readonly string[] {
  return idsOf(rounds, step).slice(0, -1);
}

/** Fails unless `reads`, watched from the navigation until the load settled, sent each read of
 *  issue `key` - `/api/v1/issues/<key>` and every address under it - exactly once, counted by
 *  method and by path with its query, and unless the read of the issue's handoffs is among them.
 *  It counts HTTP requests alone: a frame of the live socket is no request. */
function expectIssueReadsOnce(reads: ApiRequests, key: string): void {
  const issue = `/api/v1/issues/${key}`;
  const sent = new Map<string, number>();
  for (const read of reads.requests) {
    const { pathname } = new URL(read.path, "http://dashboard");
    if (pathname !== issue && !pathname.startsWith(`${issue}/`)) continue;
    const group = `${read.method} ${read.path}`;
    sent.set(group, (sent.get(group) ?? 0) + 1);
  }
  for (const [group, count] of sent) {
    expect(count, `${group} was sent ${count} times, not once`).toBe(1);
  }
  expect([...sent.keys()], `GET ${issue}/handoffs was not sent`).toContain(`GET ${issue}/handoffs`);
}

/** Fails unless `view`, Dashboard's own view, shows the handoffs of `rounds` only as the counts
 *  and the links of its phase track `track`: it draws no seeded handoff's summary
 *  (`roundSummary`), each of its links to a handoff's address is a link of the track, and its
 *  HTML, read with the `href` of each of the track's links left out, names no handoff but the
 *  newest of each phase. The track's addresses are `expectPhaseLinks`' to read. */
async function expectNoHandoffList(
  view: Locator,
  track: Locator,
  key: string,
  rounds: RoundIds
): Promise<void> {
  for (const phase of (Object.keys(rounds) as HandoffPhase[]).filter(
    (phase) => rounds[phase].length > 0
  )) {
    await expect(view, `Dashboard draws the summary of a ${phase} handoff`).not.toContainText(
      roundSummary(key, phase)
    );
  }
  const region = await track.elementHandle();
  const read = await view.evaluate((root, phaseTrack) => {
    const links = [...root.querySelectorAll("a")];
    const copy = root.cloneNode(true) as Element;
    const copies = [...copy.querySelectorAll("a")];
    for (const [index, link] of links.entries()) {
      if (phaseTrack.contains(link)) copies[index]?.removeAttribute("href");
    }
    return {
      html: copy.outerHTML,
      outside: links
        .filter((link) => link.matches('[href*="/handoffs/"]') && !phaseTrack.contains(link))
        .map((link) => link.getAttribute("href") ?? ""),
    };
  }, region);
  expect(read.outside, "Dashboard links a handoff outside the phase track").toEqual([]);
  expect(
    STEPS.flatMap((step) => olderOf(rounds, step)).filter((id) => read.html.includes(id)),
    "Dashboard names a handoff older than its phase's newest"
  ).toEqual([]);
}

/** Fails unless each step of `LINKED_STEPS` - Planning, Implementing and Testing - is a link of
 *  the phase track `track`, in that order, each failure naming its step: a track that draws no
 *  link fails on Planning. */
export async function expectLinkedSteps(track: Locator): Promise<void> {
  for (const step of LINKED_STEPS) {
    await expect(phaseLink(track, step), `${step} is no link to its newest handoff`).toHaveCount(1);
  }
}

/**
 * Fails unless the phase track `track` links each step of `LINKED_STEPS` to the newest handoff
 * `rounds` holds of its phase, `/issues/<key>/handoffs/<id>` with `search` after it, and nothing
 * else: Reviewing, which has no round, and the four steps that take no handoff are neither a link
 * nor a button, and the track holds no other link. It reads, in order, that each step is a link
 * (`expectLinkedSteps`), then each link's address, Implementing's first: its phase has the most
 * rounds of the three, so a link to any of its handoffs but the newest fails there.
 */
async function expectPhaseLinks(
  track: Locator,
  key: string,
  rounds: RoundIds,
  search = ""
): Promise<void> {
  await expectLinkedSteps(track);
  const mostRoundsFirst = [...LINKED_STEPS].sort(
    (one, other) => idsOf(rounds, other).length - idsOf(rounds, one).length
  );
  for (const step of mostRoundsFirst) {
    await expect(
      phaseLink(track, step),
      `${step}'s link is not the address of its newest handoff`
    ).toHaveAttribute(
      "href",
      `${buildIssuePath({ handoffId: newestOf(rounds, step), key, kind: "handoff" })}${search}`
    );
  }
  for (const step of STEPS.filter((one) => !LINKED_STEPS.includes(one))) {
    const item = track.getByRole("listitem").filter({ hasText: new RegExp(`^${step}\\b`) });
    await expect(item, `the phase track draws no ${step}`).toHaveCount(1);
    await expect(item.getByRole("link"), `${step} is a link`).toHaveCount(0);
    await expect(item.getByRole("button"), `${step} is a button`).toHaveCount(0);
  }
  await expect(
    track.getByRole("link"),
    "the phase track holds a link beside Planning's, Implementing's and Testing's"
  ).toHaveCount(LINKED_STEPS.length);
}

/** The phase track of `view`, Dashboard's own view, once a row that presses it has read what it
 *  reads before the press, in this order: the track drawn with the seed's rounds
 *  (`roundsTrack`), the load settled (`expectLoadSettled`), each read of issue `key` sent once
 *  (`expectIssueReadsOnce`), the handoffs of `rounds` shown only as the track's counts and links
 *  (`expectNoHandoffList`), and each link the address of its phase's newest handoff with `search`
 *  after it (`expectPhaseLinks`). */
export async function trackBeforePress(
  view: Locator,
  reads: ApiRequests,
  key: string,
  rounds: RoundIds,
  search = ""
): Promise<Locator> {
  const track = await roundsTrack(view);
  await expectLoadSettled(reads);
  expectIssueReadsOnce(reads, key);
  await expectNoHandoffList(view, track, key, rounds);
  await expectPhaseLinks(track, key, rounds, search);
  return track;
}
