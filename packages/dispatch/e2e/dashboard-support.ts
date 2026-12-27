import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { getIssueStoredCount } from "./api";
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
import { type ApiRequest, type ApiRequests, expectNothingLater } from "./traffic";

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

const STEP_PHASES: Readonly<Partial<Record<Step, HandoffPhase>>> = {
  Implementing: "implement",
  Planning: "plan",
  Reviewing: "review",
  Testing: "test",
};

function roundsOf(step: Step): number {
  const phase = STEP_PHASES[step];
  return phase === undefined ? 0 : ROUNDS[phase];
}

export const STEP_ROWS: readonly RegExp[] = STEPS.map((step) => {
  const rounds = roundsOf(step);
  return new RegExp(rounds === 0 ? `^${step}$` : `^${step}\\s*${rounds}$`);
});

export const LINKED_STEPS: readonly Step[] = STEPS.filter((step) => roundsOf(step) > 0);

export const ROLE_WORDS: Readonly<Record<string, string>> = {
  failed: "failed",
  "failed to start": "failed",
  idle: "idle",
  launch_uncertain: "starting",
  launching: "starting",
  queued: "starting",
  ready: "idle",
  registered: "idle",
  running: "idle",
  shim_connected: "starting",
  starting: "starting",
  suspended: "paused",
  working: "in a turn",
};

export function roleWordsOf(role: { readonly state: string; readonly in_turn?: boolean }): string {
  return role.in_turn === true ? "in a turn" : (ROLE_WORDS[role.state] ?? "in another state");
}

export const TILES = {
  children: "Children done",
  met: "Statements met",
  passed: "Checks passed",
  questions: "Questions waiting on others",
} as const;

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

export function literal(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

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

export async function drawEveryItem(waiting: Locator, seed: DashboardSeed): Promise<void> {
  await expect(countOf(waiting)).toHaveText(String(seed.items.length));
  for (let drawn = 5; drawn < seed.items.length; drawn += 5) await nextFive(waiting).click();
  await expect(itemsOf(waiting)).toHaveCount(seed.items.length);
}

export function namedByR8(
  seed: DashboardSeed,
  method: string,
  sent: URL,
  countForm: "stored" | "stored_or_live"
): boolean {
  if (method !== "GET") return false;
  const issue = `/api/v1/issues/${seed.key}`;
  const query = [...sent.searchParams]
    .map(([name, value]) => `${name}=${value}`)
    .sort()
    .join("&");
  const threads = seed.items.filter((item) => item.kind === "thread").map((item) => item.id);
  switch (sent.pathname) {
    case issue:
      return (
        query ===
        (countForm === "stored_or_live"
          ? "artifacts=documents&referenced_by_count=stored_or_live&versions=latest"
          : "referenced_by_count=stored")
      );
    case `${issue}/handoffs`:
    case `${issue}/legion`:
    case `${issue}/decisions`:
    case `${issue}/coverage`:
    case `${issue}/summary`:
      return query === "";
    case `${issue}/results`:
      return query === "comparisons=none&results=standing";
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

function routeOf(sent: ApiRequest): string {
  return `${sent.method} ${sent.route}`;
}

export function shellRoutesOf(shell: ApiRequests): ReadonlySet<string> {
  return new Set(shell.requests.map(routeOf));
}

export function shellPollsOf(shell: ApiRequests): ReadonlySet<string> {
  return new Set(shell.requests.filter((sent) => !sent.route.includes("/issues/")).map(routeOf));
}

export function beyondShell(
  requests: readonly ApiRequest[],
  shellRoutes: ReadonlySet<string>,
  shellPolls: ReadonlySet<string>
): ApiRequest[] {
  return requests.filter(
    (sent) => !shellRoutes.has(routeOf(sent)) && !shellPolls.has(routeOf(sent))
  );
}

export function phaseLink(track: Locator, step: Step): Locator {
  return track.getByRole("link", { name: new RegExp(`^${step}\\b`) });
}

export async function roundsTrack(view: Locator): Promise<Locator> {
  const track = view.getByRole("region", { exact: true, name: "Phase" });
  await expect(track, "Dashboard draws no phase track").toBeVisible();
  await expect(track.getByRole("listitem")).toHaveText(STEP_ROWS);
  return track;
}

function idsOf(rounds: RoundIds, step: Step): readonly string[] {
  const phase = STEP_PHASES[step];
  return phase === undefined ? [] : rounds[phase];
}

export function newestOf(rounds: RoundIds, step: Step): string {
  const id = idsOf(rounds, step).at(-1);
  if (id === undefined) throw new Error(`the seed wrote no handoff of ${step}`);
  return id;
}

export function olderOf(rounds: RoundIds, step: Step): readonly string[] {
  return idsOf(rounds, step).slice(0, -1);
}

const COUNT_STORED_TIMEOUT_MS = 15_000;

export async function untilCountStored(key: string): Promise<void> {
  await expect
    .poll(async () => (await getIssueStoredCount(key)).referenced_by_count ?? null, {
      message: `${test.info().title}: the worker did not store ${key}'s backlink count within ${COUNT_STORED_TIMEOUT_MS} ms`,
      timeout: COUNT_STORED_TIMEOUT_MS,
    })
    .not.toBeNull();
}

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

export async function expectLinkedSteps(track: Locator): Promise<void> {
  for (const step of LINKED_STEPS) {
    await expect(phaseLink(track, step), `${step} is no link to its newest handoff`).toHaveCount(1);
  }
}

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

export async function trackBeforePress(
  view: Locator,
  reads: ApiRequests,
  key: string,
  rounds: RoundIds,
  search = ""
): Promise<Locator> {
  const track = await roundsTrack(view);
  await expectNothingLater(view.page(), reads, () => expect(track).toBeVisible());
  expectIssueReadsOnce(reads, key);
  await expectNoHandoffList(view, track, key, rounds);
  await expectPhaseLinks(track, key, rounds, search);
  return track;
}
