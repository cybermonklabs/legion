/** Dashboard on today's issue page, with the new page's setting off: what the server decides for
 *  each of its parts is what these rows read - the issue's Legion phase and claims from the rows
 *  the sampler writes, the rounds from the handoffs, which open asks wait on the reader and whose
 *  turn each is, which decisions wait for a review, which approval a later version made stale,
 *  which threads hold a write the reader has not read, how each check stands at the commit the
 *  page names, and what each act in place writes. The tiles row turns the setting on at its end,
 *  to read the new page's Verification view by the rule its tiles count by (R6). */

// The DOM contract these rows read, which the Dashboard tasks build (dispatch://INFRA-5702):
//
// - The tab is the `tab` "Dashboard", the first of the tablist "Issue detail". Its panel is
//   `#issue-dashboard-panel`, role `tabpanel`, and no element of the page carries
//   `data-issue-page`.
// - The four parts are `region`s named by `DASHBOARD_WORDS`' part names: "Phase" (the track),
//   "Waiting on you" (what waits), "Progress" (the tiles) and "Agents at work" (the agents).
// - Phase: a `list` of eight `listitem`s, the steps Admitted, Planning, Implementing, Testing,
//   Reviewing, Accepting, Retro and Merging, each its name and, on Planning, Implementing,
//   Testing and Reviewing, its count of rounds as a number where it has one. The marked step
//   carries `aria-current="step"`. The phase's words ("Waiting on a person", "Waiting on
//   children", "Integrating", "Held", "In another phase") stand in the region. The region holds
//   no `button` and no `link`.
// - Waiting on you: the count, `data-testid="dashboard-waiting-count"`, whose text is the
//   number of items. Each item is one element with `data-testid="dashboard-item-<kind>-<id>"`,
//   in the order drawn: kind `question` or `approval` with the ask's id, `stale` with the
//   document's id, `decision` with the decision's block id, `thread` with the thread's root id.
//   A question and an approval request draw `[data-ask-body]`; a decision `[data-decision-card]`
//   with "Keep", "Change", the field "Your change" and "Send change"; a stale approval the
//   approval control with "Approve"; a comment thread its reply control (the field "Reply" and
//   "Send") and a `link` to the thread's own address. Five items are drawn, with the `button`
//   "Show the next five", whose text holds the number left. Where nothing waits, the region
//   holds no item and one line of declared words.
// - Progress: four `button`s named "Statements met", "Checks passed", "Children done" and
//   "Questions waiting on others", each holding a `meter` whose `aria-valuenow` is its number and
//   whose `aria-valuemax` is the whole. A press opens under it a `list` named as the tile, of
//   `link`s to what the number counts.
// - Agents at work: a `list` with one `listitem` per role that holds a claim, in the order the
//   Legion state gives, each its role and then its role words.
// - The new page's Verification view, which the tiles row opens at its own address with the
//   setting on (`e2e/issue-page-option.ts`), is the contract `e2e/issue-page-v.ts` states: each
//   statement a `[data-verification-card]` with `data-node-id` and `data-statement-state`, and its
//   word in `span[data-statement-state]`; each check under it a `[data-verification-check]` with
//   `data-node-id` and `data-node-state`.

import {
  DECLARED_WORDS,
  VERIFICATION_WORDS,
  wordsIn,
} from "../web/src/features/issue-page/page-words";
import {
  blockNodeId,
  checkStanding,
  namedCommit,
} from "../web/src/features/issue-page/statement-rules";
import {
  createAsk,
  createIssue,
  createProject,
  getArtifact,
  getAsk,
  getComment,
  getIssue,
  getIssueCoverage,
  getIssueDecisions,
  getIssueLegion,
  getIssueResults,
  getMessage,
  listComments,
  listIssueAsks,
  listMyReplies,
} from "./api";
import {
  type DashboardSeed,
  EVERY_CLAIM_STATE,
  type LegionStateSeed,
  READER,
  SEEDED_LEGION,
  seedDashboard,
  seedPhaseIssue,
  seedQuietIssue,
  type TileCount,
  UNLISTED,
  type WaitingItem,
  writeRounds,
} from "./dashboard-seed";
import {
  beyondShell,
  countOf,
  drawEveryItem,
  drawnItems,
  itemOf,
  itemsOf,
  literal,
  mainOfThisRun,
  namedByR8,
  nextFive,
  ROLE_WORDS,
  STEP_ROWS,
  STEPS,
  shellPollsOf,
  shellRoutesOf,
  TILES,
  testIdOf,
  waitingOf,
} from "./dashboard-support";
import { asPlanner, PROJECT } from "./issue-layout-seed-support";
import { focusThePage } from "./issue-page-g";
import { openPreset } from "./issue-page-i";
import { withIssuePage } from "./issue-page-option";
import { verificationCard } from "./issue-page-v";
import { expect, type Locator, type Page, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";

/** Today's ten tabs, by the names and in the order `features/issue/issue-tab-list.ts` gives them
 *  at the merge-base `ac1c9a33`; Artifacts carries its count where the issue holds one. */
const TODAYS_TABS: readonly (string | RegExp)[] = [
  "Spec",
  "Verification",
  "Plan",
  "Steps",
  "Conversation",
  "Children",
  /^Artifacts( \d+)?$/,
  "Activity",
  "Decisions",
  "Collaborators",
];

/** The words a phase draws beside the track (R3). */
const PHASE_LINES = [
  "Waiting on a person",
  "Waiting on children",
  "Integrating",
  "Held",
  "In another phase",
] as const;

/** Which main this run's server is, read once per worker (R27). */
const thisMain = mainOfThisRun();

/** Opens `key`'s Dashboard at its own address and answers its panel, failing the row where the
 *  page draws none. */
async function openDashboard(page: Page, key: string): Promise<Locator> {
  await page.goto(`/issues/${key}/dashboard`);
  const panel = page.locator("#issue-dashboard-panel");
  await expect(panel, "today's page draws no Dashboard panel").toBeVisible();
  await expect(panel).toHaveAttribute("role", "tabpanel");
  await expect(page.getByRole("tab", { exact: true, name: "Dashboard" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  await expect(page.locator("[data-issue-page]")).toHaveCount(0);
  return panel;
}

test("Dashboard is today's first tab, opens at /dashboard and loads its chunk only when opened", async ({
  page,
}) => {
  const key = await seedPhaseIssue(SEEDED_LEGION);
  const chunks: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (request.resourceType() === "script" && path.startsWith("/assets/DashboardTab-")) {
      chunks.push(path);
    }
  });
  const reads = watchApiRequests(page);

  // The bare address still opens Spec, with Dashboard first and today's ten tabs after it.
  await page.goto(`/issues/${key}`);
  const tabs = page.getByRole("tablist", { name: "Issue detail" }).getByRole("tab");
  await expect(tabs).toHaveText(["Dashboard", ...TODAYS_TABS]);
  await expect(page.getByRole("tab", { exact: true, name: "Spec" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  await expectLoadSettled(reads);
  expect(chunks, "today's page fetched Dashboard's chunk before the tab opened").toEqual([]);

  // Opening the tab fetches its chunk and writes its address.
  await page.getByRole("tab", { exact: true, name: "Dashboard" }).click();
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/dashboard$`));
  await expect(page.locator("#issue-dashboard-panel")).toBeVisible();
  await expect
    .poll(() => chunks.length, { message: "opening the tab fetched no Dashboard chunk" })
    .toBe(1);

  // The address opens the tab.
  await openDashboard(page, key);

  // No key opens it: `t w` is a chord today's page does not bind.
  await page.goto(`/issues/${key}`);
  await expect(page.getByRole("tab", { exact: true, name: "Spec" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  await focusThePage(page);
  await page.keyboard.press("t");
  const chord = page.getByTestId("chord-indicator");
  await expect(chord).toHaveText(/t/);
  await page.keyboard.press("w");
  await expect(chord).toHaveCount(0);
  await expect(page).toHaveURL(new RegExp(`/issues/${key}$`));
  await expect(page.getByRole("tab", { exact: true, name: "Spec" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  await expect(page.getByRole("tab", { exact: true, name: "Dashboard" })).toHaveAttribute(
    "aria-selected",
    "false"
  );
});

/** The issue's Legion state of each phase row, with one claim, so the agents part stands
 *  wherever the issue is one Legion runs. */
function phaseState(phase: LegionStateSeed["phase"], configured = true): LegionStateSeed {
  return { configured, phase, roles: [{ role: "architect", state: "working" }] };
}

/** The track's region, failing the row where Dashboard draws none. */
async function trackOf(panel: Locator): Promise<Locator> {
  const track = panel.getByRole("region", { exact: true, name: "Phase" });
  await expect(track, "Dashboard draws no phase track").toBeVisible();
  await expect(track.getByRole("listitem")).toHaveText(
    STEPS.map((step) => new RegExp(`^${step}\\b`))
  );
  await expect(track.getByRole("button")).toHaveCount(0);
  await expect(track.getByRole("link")).toHaveCount(0);
  return track;
}

/** The track marks `marked` (none where null) and stands beside `words` alone of the phase
 *  words (none where null). */
async function expectPhase(
  track: Locator,
  marked: (typeof STEPS)[number] | null,
  words: (typeof PHASE_LINES)[number] | null
): Promise<void> {
  const current = track.locator('[aria-current="step"]');
  if (marked === null) {
    await expect(current).toHaveCount(0);
  } else {
    await expect(current).toHaveCount(1);
    await expect(current).toHaveText(new RegExp(`^${marked}\\b`));
  }
  for (const line of PHASE_LINES) {
    if (line === words) await expect(track).toContainText(line);
    else await expect(track).not.toContainText(line);
  }
}

test.describe("the phase track reads each phase the issue's Legion state gives", () => {
  test("the phase track reads planning", async ({ page }) => {
    const key = await seedPhaseIssue(phaseState("planning"));
    await writeRounds(key);
    const track = await trackOf(await openDashboard(page, key));
    await expectPhase(track, "Planning", null);
    // Each step that takes a handoff carries the seed's rounds of it; a step with none, and the
    // four steps that take no handoff, carry no count.
    await expect(track.getByRole("listitem")).toHaveText(STEP_ROWS);
  });

  for (const row of [
    {
      marked: "Admitted",
      phase: "awaiting_person",
      title: "awaiting_person",
      words: "Waiting on a person",
    },
    {
      marked: "Admitted",
      phase: "awaiting_children",
      title: "awaiting_children",
      words: "Waiting on children",
    },
    { marked: null, phase: "held", title: "held", words: "Held" },
    { marked: "Merging", phase: "integrating", title: "integrating", words: "Integrating" },
    { marked: "Merging", phase: "awaiting_merge", title: "awaiting_merge", words: null },
    {
      marked: null,
      phase: UNLISTED,
      title: "a phase the list does not hold",
      words: "In another phase",
    },
  ] as const) {
    test(`the phase track reads ${row.title}`, async ({ page }) => {
      const key = await seedPhaseIssue(phaseState(row.phase));
      const track = await trackOf(await openDashboard(page, key));
      await expectPhase(track, row.marked, row.words);
    });
  }

  for (const row of [
    { legion: phaseState("done"), title: "no track and no agents where the phase is done" },
    {
      legion: phaseState("unrecorded"),
      title: "no track and no agents where the phase is unrecorded",
    },
    {
      legion: phaseState(null),
      title: "no track and no agents where the Legion state holds no phase",
    },
    {
      legion: phaseState("planning", false),
      title: "no track and no agents where the project names no daemon",
    },
  ]) {
    test(row.title, async ({ page }) => {
      const key = await seedPhaseIssue(row.legion);
      const panel = await openDashboard(page, key);
      await expect(waitingOf(panel), "Dashboard draws no list of what waits").toBeVisible();
      await expect(panel.getByRole("region", { exact: true, name: "Phase" })).toHaveCount(0);
      await expect(panel.getByRole("region", { exact: true, name: "Agents at work" })).toHaveCount(
        0
      );
    });
  }
});

test("an issue Legion does not run draws no track, no agents and the nothing-waits line", async ({
  page,
}) => {
  const key = await seedQuietIssue();
  expect((await getIssueLegion(key)).configured, "the quiet issue's project names a daemon").toBe(
    false
  );
  const panel = await openDashboard(page, key);
  const waiting = waitingOf(panel);
  await expect(waiting, "Dashboard draws no list of what waits").toBeVisible();
  await expect(panel.getByRole("region", { exact: true, name: "Phase" })).toHaveCount(0);
  await expect(panel.getByRole("region", { exact: true, name: "Agents at work" })).toHaveCount(0);
  await expect(itemsOf(waiting)).toHaveCount(0);
  await expect(nextFive(waiting)).toHaveCount(0);
  // One line, of the page's declared words, says nothing waits.
  const lines = (await waiting.innerText())
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "" && line !== "Waiting on you" && !/^\d+$/.test(line));
  expect(lines, "the list of what waits holds no line, or more than one").toHaveLength(1);
  expect(
    wordsIn(lines[0] ?? "").filter((word) => !DECLARED_WORDS.includes(word)),
    "the nothing-waits line draws words the page's list does not declare"
  ).toEqual([]);
});

// SLOW(>=2s): the whole Dashboard seed - an issue with seven children, six handoffs, five checks
// and four results read through to the fake GitHub, six questions, five decisions, two approvals
// and three threads, each written through its route - before one load of the tab.
test("what waits on the person lists each item once, newest first, five at a time", async ({
  page,
}) => {
  const seed = await seedDashboard(thisMain());
  // What decides the list's scope, as the server reads it: `me/replies` lists the Legion
  // daemon's thread beside the other two and leaves out the open ask the questions part holds;
  // the spec's approval waits on a request, and the Verification document's is stale, by the
  // reader.
  const unread = ((await listMyReplies({ issue: seed.key, state: "unread" })).rows ?? []).map(
    (row) => row.thread_id
  );
  expect(unread).toEqual(
    expect.arrayContaining([seed.threads.daemon, seed.threads.comment, seed.threads.message])
  );
  expect(unread).not.toContain(seed.asks.replied);
  const documents = (await getIssue(seed.key)).artifacts ?? [];
  const approvalOf = (id: string) => documents.find((document) => document.id === id)?.approval;
  expect(approvalOf(seed.specArtifactId)?.state).toBe("awaiting");
  expect(approvalOf(seed.verificationArtifactId)).toMatchObject({
    by: { id: READER },
    state: "stale",
  });

  const waiting = waitingOf(await openDashboard(page, seed.key));
  await expect(waiting, "Dashboard draws no list of what waits").toBeVisible();
  await expect(countOf(waiting)).toHaveText(String(seed.items.length));
  await expect
    .poll(() => drawnItems(waiting), { message: "the first five are not the newest five" })
    .toEqual(seed.items.slice(0, 5).map(testIdOf));
  await expect(nextFive(waiting)).toContainText(String(seed.items.length - 5));
  await nextFive(waiting).click();
  await expect
    .poll(() => drawnItems(waiting), { message: "the list is not each item once, newest first" })
    .toEqual(seed.items.map(testIdOf));
  await expect(nextFive(waiting)).toHaveCount(0);

  // The Legion daemon's thread is no item; the open ask stands once, in the questions part; the
  // spec's stale approval folds into its request's item, which names the version it asks for.
  await expect(itemOf(waiting, { id: seed.threads.daemon, kind: "thread" })).toHaveCount(0);
  await expect(itemOf(waiting, { id: seed.asks.replied, kind: "thread" })).toHaveCount(0);
  await expect(itemOf(waiting, { id: seed.specArtifactId, kind: "stale" })).toHaveCount(0);
  await expect(itemOf(waiting, { id: seed.verificationArtifactId, kind: "stale" })).toHaveCount(1);
  const request = itemOf(waiting, { id: seed.asks.approval.id, kind: "approval" });
  await expect(request.locator("[data-ask-body]")).toHaveCount(1);
  await expect(request).toContainText(new RegExp(`\\b${seed.asks.approval.version}\\b`));
  for (const item of seed.items.filter((one) => one.kind === "question")) {
    await expect(itemOf(waiting, item).locator("[data-ask-body]")).toHaveCount(1);
  }
  for (const item of seed.items.filter((one) => one.kind === "decision")) {
    await expect(itemOf(waiting, item).locator("[data-decision-card]")).toHaveCount(1);
  }
});

// SLOW(>=2s): the whole Dashboard seed, then seven acts in place, each read back from the server.
test("each item is acted on in place and leaves the list and the count", async ({ page }) => {
  const seed = await seedDashboard(thisMain());
  const waiting = waitingOf(await openDashboard(page, seed.key));
  await expect(waiting, "Dashboard draws no list of what waits").toBeVisible();
  await expect(countOf(waiting)).toHaveText(String(seed.items.length));
  const origin = await page.evaluate(() => performance.timeOrigin);
  let left = seed.items.length;
  const gone = async (item: WaitingItem) => {
    left -= 1;
    await expect(itemOf(waiting, item), `${testIdOf(item)} stays in the list`).toHaveCount(0);
    await expect(countOf(waiting)).toHaveText(String(left));
  };

  // A thread item links to the thread's own address.
  await expect(
    itemOf(waiting, { id: seed.threads.message, kind: "thread" }).locator(
      `a[href$="/issues/${seed.key}/messages/${seed.threads.message}"]`
    )
  ).not.toHaveCount(0);
  await expect(
    itemOf(waiting, { id: seed.threads.comment, kind: "thread" }).locator(
      `a[href$="/issues/${seed.key}/comments/${seed.threads.comment}"]`
    )
  ).not.toHaveCount(0);

  // The approval request, answered with Approve.
  const request: WaitingItem = { id: seed.asks.approval.id, kind: "approval" };
  // The ask body answers an approval request as every surface does: its Approve option, then
  // Answer.
  await itemOf(waiting, request)
    .getByRole("radio", { name: /^Approve/ })
    .check();
  await itemOf(waiting, request).getByRole("button", { exact: true, name: "Answer" }).click();
  await gone(request);
  await expect
    .poll(async () => (await getArtifact(seed.specArtifactId)).approval?.state)
    .toBe("approved");

  // The stale Verification approval, approved again at the newest version.
  const stale: WaitingItem = { id: seed.verificationArtifactId, kind: "stale" };
  await itemOf(waiting, stale)
    .getByRole("button", { name: /^Approve v\d+$/ })
    .click();
  await gone(stale);
  await expect
    .poll(async () => {
      const approval = (await getArtifact(seed.verificationArtifactId)).approval;
      return [approval?.state, approval?.version === approval?.latest_version];
    })
    .toEqual(["approved", true]);

  // A Change on the second decision, anchored to its words.
  const changed: WaitingItem = { id: seed.decisions.second.id, kind: "decision" };
  const changedCard = itemOf(waiting, changed).locator("[data-decision-card]");
  await changedCard.getByRole("button", { exact: true, name: "Change" }).click();
  await changedCard.getByRole("textbox", { name: "Your change" }).fill("Count the threads apart.");
  await changedCard.getByRole("button", { exact: true, name: "Send change" }).click();
  await gone(changed);
  await expect
    .poll(async () =>
      (await listComments(seed.key, seed.decisionsDocumentId))
        .filter((comment) => comment.body === "Count the threads apart.")
        .map((comment) => [comment.author.id, comment.anchor?.quote ?? ""])
    )
    .toEqual([[READER, expect.stringContaining(seed.decisions.second.words)]]);

  // Keep on the first decision.
  const kept: WaitingItem = { id: seed.decisions.first.id, kind: "decision" };
  await itemOf(waiting, kept)
    .locator("[data-decision-card]")
    .getByRole("button", { exact: true, name: "Keep" })
    .click();
  await gone(kept);
  if (!thisMain().decisionsAreNodes) {
    await expect
      .poll(async () => {
        const decision = ((await getIssueDecisions(seed.key)).decisions ?? []).find(
          (one) => one.block_id === seed.decisions.first.id
        );
        return [decision?.kept?.kept_by, decision?.waiting_review];
      })
      .toEqual([READER, false]);
  }

  // A question answered by one of its options.
  const byOption: WaitingItem = { id: seed.asks.byOption.id, kind: "question" };
  await itemOf(waiting, byOption).getByRole("radio", { name: seed.asks.byOption.option }).check();
  await itemOf(waiting, byOption).getByRole("button", { exact: true, name: "Answer" }).click();
  await gone(byOption);
  await expect
    .poll(async () => {
      const { ask } = await getAsk(seed.asks.byOption.id);
      return [ask.state, ask.answer?.selected];
    })
    .toEqual(["answered", [seed.asks.byOption.option]]);

  // A question answered in words.
  const inWords: WaitingItem = { id: seed.asks.inWords, kind: "question" };
  await itemOf(waiting, inWords).locator("[data-ask-answer]").fill("Nothing waits on you.");
  await itemOf(waiting, inWords).getByRole("button", { exact: true, name: "Answer" }).click();
  await gone(inWords);
  await expect
    .poll(async () => {
      const { ask } = await getAsk(seed.asks.inWords);
      return [ask.state, ask.answer?.text];
    })
    .toEqual(["answered", "Nothing waits on you."]);

  // A reply to the comment thread, which moves the reader's read mark past the planner's reply.
  const thread: WaitingItem = { id: seed.threads.comment, kind: "thread" };
  await itemOf(waiting, thread).getByRole("textbox", { name: "Reply" }).fill("Thank you.");
  await itemOf(waiting, thread).getByRole("button", { exact: true, name: "Send" }).click();
  await gone(thread);
  await expect
    .poll(async () => {
      const replies = (await getComment(seed.threads.comment)).replies ?? [];
      const unread = (await listMyReplies({ issue: seed.key, state: "unread" })).rows ?? [];
      return [
        replies.some((reply) => reply.body === "Thank you." && reply.author.id === READER),
        unread.some((row) => row.thread_id === seed.threads.comment),
      ];
    })
    .toEqual([true, false]);

  // Every act left in place: the page never loaded again.
  expect(await page.evaluate(() => performance.timeOrigin), "the page loaded again").toBe(origin);
});

/** What each tile counts, computed from the reads Dashboard reads by R6's rule: the commit the
 *  page names is the newest standing result's (`namedCommit`), and a check passed at it where it
 *  reads Passed (`checkStanding`) on a result recorded at that commit, or on its own where no
 *  result names a commit; the statements of `coverage` each of whose checks in `results` (by
 *  their `serves`) passed at it; the children done of the issue read; and the open questions
 *  whose turn is not the reader's. */
async function countedTiles(key: string): Promise<Record<keyof typeof TILES, TileCount>> {
  const [coverage, results, issue, asks] = await Promise.all([
    getIssueCoverage(key),
    getIssueResults(key),
    getIssue(key),
    listIssueAsks(key),
  ]);
  const statements = (coverage.requirements ?? []).map((requirement) => requirement.block_id);
  const checks = results.checks ?? [];
  const serves = (check: object): readonly unknown[] =>
    "serves" in check && Array.isArray(check.serves) ? check.serves : [];
  const commit = namedCommit(checks);
  const passed = checks.filter((check) => {
    const standing = checkStanding(check);
    return (
      standing.state === "passed" &&
      (commit === undefined || standing.stands?.commit_sha === commit)
    );
  });
  const children = issue.children ?? [];
  const open = asks.filter((ask) => ask.state === "open");
  return {
    children: {
      ids: children.filter((child) => child.status === "done").map((child) => child.key),
      whole: children.length,
    },
    met: {
      ids: statements.filter((statement) => {
        const served = checks.filter((check) =>
          serves(check).includes(`dispatch://${key}/spec#b-${statement}`)
        );
        return served.length > 0 && served.every((check) => passed.includes(check));
      }),
      whole: statements.length,
    },
    passed: { ids: passed.map((check) => check.block_id), whole: checks.length },
    questions: {
      ids: open
        .filter((ask) => !(ask.waiting_on === "human" && ask.waiting_on_person === READER))
        .map((ask) => ask.id),
      whole: open.length,
    },
  };
}

// SLOW(>=2s): the whole Dashboard seed, then four presses, each opening the list under its tile.
test("the four tiles count what the reads hold and open their lists", async ({ page }) => {
  const seed = await seedDashboard(thisMain());
  const panel = await openDashboard(page, seed.key);
  const progress = panel.getByRole("region", { exact: true, name: "Progress" });
  await expect(progress, "Dashboard draws no tiles").toBeVisible();

  const counted = await countedTiles(seed.key);
  const sorted = (tile: TileCount) => ({ ids: [...tile.ids].sort(), whole: tile.whole });
  for (const tile of Object.keys(TILES) as (keyof typeof TILES)[]) {
    expect(
      sorted(counted[tile]),
      `the reads count ${tile} otherwise than the seed made it`
    ).toEqual(sorted(seed.tiles[tile]));
  }

  /** Each of `hrefs` that links `id`. */
  const linking = (hrefs: readonly string[], id: string) =>
    hrefs.filter((href) => new RegExp(`(?:^|[/#=-])${literal(id)}(?:$|[/?#&])`).test(href));
  const linked: Partial<Record<keyof typeof TILES, readonly string[]>> = {};
  for (const [tile, name] of Object.entries(TILES) as [keyof typeof TILES, string][]) {
    const { ids, whole } = counted[tile];
    const button = progress.getByRole("button", { name: new RegExp(`^${name}`) });
    const meter = button.getByRole("meter");
    await expect(meter, `the ${name} tile`).toHaveAttribute("aria-valuenow", String(ids.length));
    await expect(meter, `the ${name} tile`).toHaveAttribute("aria-valuemax", String(whole));
    await expect(button).toContainText(String(ids.length));
    await button.click();
    await expect(button).toHaveAttribute("aria-expanded", "true");
    const links = progress.getByRole("list", { exact: true, name }).getByRole("link");
    await expect(links).toHaveCount(ids.length);
    const hrefs = await links.evaluateAll((anchors) =>
      anchors.map((anchor) => anchor.getAttribute("href") ?? "")
    );
    for (const id of ids) {
      expect(linking(hrefs, id), `the ${name} list does not link ${id} once`).toHaveLength(1);
    }
    linked[tile] = hrefs;
  }

  // R6: the statement whose two checks passed at different commits. Its older check reads Passed
  // on its own row, and Out of date at the commit the page names, the newer check's: the statement
  // counts in no Met tile, and that check in no passed tile.
  const { newer, older, statement } = seed.twoCommits;
  const olderCheck = ((await getIssueResults(seed.key)).checks ?? []).find(
    (check) => check.block_id === older
  );
  expect(
    olderCheck === undefined ? undefined : checkStanding(olderCheck).state,
    `${older} does not read Passed on its own row`
  ).toBe("passed");
  expect(counted.met.ids, `${statement} counts as met`).not.toContain(statement);
  expect(counted.passed.ids, `${older} counts as passed`).not.toContain(older);
  expect(counted.passed.ids, `${newer} does not count as passed`).toContain(newer);
  expect(linking(linked.met ?? [], statement), `the met list links ${statement}`).toEqual([]);
  expect(linking(linked.passed ?? [], older), `the passed list links ${older}`).toEqual([]);

  // The new page's Verification view reads each statement by the same rule: that statement
  // Unknown while both its checks read Passed on their rows, and Met exactly the statements the
  // Met tile counts.
  await withIssuePage(page.context(), READER);
  await openPreset(page, seed.key, "verification");
  const specSlug = (await getArtifact(seed.specArtifactId)).slug;
  const verificationSlug = (await getArtifact(seed.verificationArtifactId)).slug;
  const card = verificationCard(page, blockNodeId(specSlug, statement));
  for (const id of [older, newer]) {
    await expect(
      card.locator(
        `[data-verification-check][data-node-id="${blockNodeId(verificationSlug, id)}"]`
      ),
      `the Verification view does not draw ${id} Passed on its row`
    ).toHaveAttribute("data-node-state", "passed");
  }
  await expect(card, `the Verification view does not draw ${statement} Unknown`).toHaveAttribute(
    "data-statement-state",
    "unknown"
  );
  await expect(card.locator("span[data-statement-state]")).toHaveText(
    VERIFICATION_WORDS.states.unknown
  );
  for (const id of ((await getIssueCoverage(seed.key)).requirements ?? []).map(
    (requirement) => requirement.block_id
  )) {
    await expect(
      verificationCard(page, blockNodeId(specSlug, id)),
      `the Verification view and the Met tile read ${id} otherwise`
    ).toHaveAttribute(
      "data-statement-state",
      counted.met.ids.includes(id) ? "met" : /^(?:not_met|unknown)$/
    );
  }
});

test("the agents at work are the roles that hold a claim, in the role words", async ({ page }) => {
  const key = await seedPhaseIssue({
    configured: true,
    phase: "implementing",
    roles: EVERY_CLAIM_STATE,
  });
  // The roles in the order the issue's Legion state gives them, a retired claim among them.
  const roles = (await getIssueLegion(key)).state?.roles ?? [];
  expect(roles.map((role) => role.state).sort()).toEqual(
    EVERY_CLAIM_STATE.map((role) => role.state).sort()
  );
  const listed = roles.filter((role) => role.state !== "retired");

  const panel = await openDashboard(page, key);
  const agents = panel.getByRole("region", { exact: true, name: "Agents at work" });
  await expect(agents, "Dashboard draws no agents at work").toBeVisible();
  await expect(agents.getByRole("listitem")).toHaveText(
    listed.map(
      (role) =>
        new RegExp(
          `^${literal(role.role)}\\b[\\s\\S]*\\b${ROLE_WORDS[role.state] ?? "in another state"}$`,
          "i"
        )
    )
  );
});

// SLOW(>=2s): the whole Dashboard seed, two loads of today's page and a press of the tab, each
// read until nothing has been in flight for 1.5 s.
test("Dashboard sends only the reads R8 names", async ({ context, page }) => {
  const seed = await seedDashboard(thisMain());
  const reads = watchApiRequests(page);
  await page.goto(`/issues/${seed.key}`);
  await expectLoadSettled(reads);
  // Today's page with no Dashboard, over the same time: what it sends is the shell's own.
  const control = await context.newPage();
  const shell = watchApiRequests(control);
  await control.goto(`/issues/${seed.key}`);
  await expectLoadSettled(shell);

  const tab = page.getByRole("tab", { exact: true, name: "Dashboard" });
  await expect(tab, "today's page draws no Dashboard tab").toBeVisible();
  // The shell's own polls repeat on their own clock, on either page (`shellPollsOf`).
  const shellPolls = shellPollsOf(shell);
  reads.reset();
  shell.reset();
  await tab.click();
  const waiting = waitingOf(page.locator("#issue-dashboard-panel"));
  await expect(waiting, "Dashboard draws no list of what waits").toBeVisible();
  await expect(itemsOf(waiting)).toHaveCount(5);
  await expectLoadSettled(reads);
  const shellRoutes = shellRoutesOf(shell);
  const dashboards = beyondShell(reads.requests, shellRoutes, shellPolls);
  expect(
    dashboards
      .filter((sent) => !namedByR8(seed, sent.method, new URL(sent.path, "http://dashboard")))
      .map((sent) => `${sent.method} ${sent.path}`),
    "Dashboard's first load sent reads R8 does not name"
  ).toEqual([]);
  expect(
    dashboards.filter((sent) =>
      /^\/api\/v1\/(?:comments\/[^/?]+|issues\/[^/]+\/messages\/[^/?]+|asks\/[^/?]+)$/.test(
        sent.path
      )
    ).length,
    "Dashboard read more than five threads"
  ).toBeLessThanOrEqual(5);

  // The reply control reads the agents only once the reader reaches it.
  reads.reset();
  await itemOf(waiting, { id: seed.threads.comment, kind: "thread" })
    .getByRole("textbox", { name: "Reply" })
    .focus();
  await expectLoadSettled(reads);
  expect(
    beyondShell(reads.requests, shellRoutes, shellPolls)
      .filter(
        (sent) =>
          !(sent.method === "GET" && sent.path === "/api/v1/agents") &&
          !namedByR8(seed, sent.method, new URL(sent.path, "http://dashboard"))
      )
      .map((sent) => `${sent.method} ${sent.path}`),
    "reaching the reply control sent a read other than the agents"
  ).toEqual([]);
  await control.close();
});

/** Every string the reads of `seed`'s issue hold, its whitespace folded: the records whose text
 *  Dashboard may draw. */
async function recordTexts(seed: DashboardSeed): Promise<readonly string[]> {
  const asks = seed.items.filter((item) => item.kind === "question").map((item) => getAsk(item.id));
  const reads: unknown[] = await Promise.all([
    getIssue(seed.key),
    listIssueAsks(seed.key),
    getIssueDecisions(seed.key),
    getIssueResults(seed.key),
    getIssueCoverage(seed.key),
    listMyReplies({ issue: seed.key, state: "unread" }),
    getComment(seed.threads.comment),
    getMessage(seed.key, seed.threads.message),
    getIssueLegion(seed.key),
    ...asks,
  ]);
  const strings: string[] = [];
  const walk = (value: unknown): void => {
    if (typeof value === "string") strings.push(value.replace(/\s+/g, " ").trim());
    else if (typeof value === "object" && value !== null) Object.values(value).forEach(walk);
  };
  walk(reads);
  return strings.filter((text) => text !== "");
}

// SLOW(>=2s): the whole Dashboard seed, every item drawn, and ten reads of what the issue holds.
test("every text node of Dashboard is a number, a name, a time, a declared word or a record's text", async ({
  page,
}) => {
  const seed = await seedDashboard(thisMain());
  const panel = await openDashboard(page, seed.key);
  const waiting = waitingOf(panel);
  await expect(waiting, "Dashboard draws no list of what waits").toBeVisible();
  await drawEveryItem(waiting, seed);
  await expect(panel.getByRole("region", { exact: true, name: "Progress" })).toBeVisible();
  await expect(panel.getByRole("region", { exact: true, name: "Agents at work" })).toBeVisible();

  const drawn = await panel.evaluate((root) => {
    const found: { text: string; time: boolean }[] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const parent = node.parentElement;
      const text = (node.textContent ?? "").replace(/\s+/g, " ").trim();
      if (parent === null || text === "" || !parent.checkVisibility()) continue;
      found.push({ text, time: parent.closest("time") !== null });
    }
    return found;
  });
  const records = await recordTexts(seed);
  const names = new Set(seed.names.flatMap(wordsIn));
  // A reference in a record's words is drawn by its target's name, which a chip cuts to its
  // room with an ellipsis: the words before it are the target's own.
  const cut = (text: string) => text.replace(/…$/u, "");
  const explained = ({ text, time }: { text: string; time: boolean }) =>
    time ||
    // The shared approval control's actions name the version they approve, the same on every
    // surface (`doc/ApprovalChip.tsx`, R5).
    /^Approve v\d+$/.test(text) ||
    wordsIn(text).every(
      (word) => DECLARED_WORDS.includes(word) || /^v?\d+$/.test(word) || names.has(word)
    ) ||
    records.some((record) => record.includes(cut(text)));
  expect(
    drawn.filter((node) => !explained(node)).map((node) => node.text),
    "Dashboard draws text that is no number, name, time, declared word or record's text"
  ).toEqual([]);
  expect(
    drawn.filter((node) => node.text.includes("dispatch://")).map((node) => node.text),
    "Dashboard draws a reference by its address rather than its name"
  ).toEqual([]);
});

// SLOW(>=2s): the whole Dashboard seed before one load of the tab and one press of the control.
test("the decision card on Dashboard draws the author from the read it makes", async ({ page }) => {
  const seed = await seedDashboard(thisMain());
  const waiting = waitingOf(await openDashboard(page, seed.key));
  await expect(waiting, "Dashboard draws no list of what waits").toBeVisible();
  await drawEveryItem(waiting, seed);
  const cards = waiting.locator("[data-decision-card]");
  await expect(cards).toHaveCount(2);
  for (const decision of [seed.decisions.second, seed.decisions.first]) {
    const card = itemOf(waiting, { id: decision.id, kind: "decision" }).locator(
      "[data-decision-card]"
    );
    await expect(card).toContainText(decision.heading);
    // On the bare `decisions` member no read holds an author, so every card says so; where the
    // read gives `decided_by`, the card names it.
    await expect(card).toContainText(seed.decisions.author);
    if (thisMain().decisionsAreNodes) await expect(card).not.toContainText("Author unknown");
  }
});

// The rows of dispatch://INFRA-6626: the focus stays in what waits after an answer (R1), and each
// count says what it waits for and draws no number until its reads answer (R2).

/** What the page counts as a control the keyboard reaches, as `components/focus-place.ts`'s
 *  `FOCUSABLE` does: a link, a disclosure's summary, a form control that is not disabled, each
 *  left in the Tab order, or anything given a Tab stop of its own. */
const FOCUSABLE = [
  'a[href]:not([tabindex="-1"])',
  'details > summary:first-of-type:not([tabindex="-1"])',
  ...["button", "textarea", "input", "select"].map(
    (tag) => `${tag}:not(:disabled):not([tabindex="-1"])`
  ),
  '[tabindex]:not([tabindex="-1"])',
].join(", ");

/** Whether the focus is on the first control the keyboard reaches in the item `testId`. */
function focusOnFirstControl(page: Page, testId: string): Promise<boolean> {
  return page.evaluate(
    ([id, focusable]) => {
      const item = document.querySelector(`[data-testid="${id}"]`);
      const first = [...(item?.querySelectorAll(focusable) ?? [])].find(
        (control) => control.closest("[hidden]") === null
      );
      return first !== undefined && document.activeElement === first;
    },
    [testId, FOCUSABLE] as const
  );
}

/** A small issue on which two questions wait on the reader, the second asked the newer. */
async function seedTwoQuestions(): Promise<{ key: string; newer: string; older: string }> {
  await createProject({ key: PROJECT, name: "What waits" });
  const issue = await createIssue({ force: true, project: PROJECT, title: "Two questions wait" });
  const older = await createAsk(
    issue.key,
    { question: "Which order does the list take?" },
    asPlanner
  );
  const newer = await createAsk(
    issue.key,
    { question: "What does the line say when nothing waits?" },
    asPlanner
  );
  return { key: issue.key, newer: newer.id, older: older.id };
}

test("an answer by keyboard puts the focus on the next item of what waits @dashboard-waits @phone", async ({
  page,
}) => {
  const seed = await seedTwoQuestions();
  const waiting = waitingOf(await openDashboard(page, seed.key));
  const newer: WaitingItem = { id: seed.newer, kind: "question" };
  const older: WaitingItem = { id: seed.older, kind: "question" };
  await expect
    .poll(() => drawnItems(waiting), { message: "the list does not draw the two questions" })
    .toEqual([testIdOf(newer), testIdOf(older)]);
  // The newest question, answered by keyboard: its words typed in the answer box, then Ctrl+Enter.
  await itemOf(waiting, newer).locator("[data-ask-answer]").click();
  await page.keyboard.type("The newest first.");
  await page.keyboard.press("Control+Enter");
  await expect(itemOf(waiting, newer), "the answered question stays in the list").toHaveCount(0);
  await expect
    .poll(() => focusOnFirstControl(page, testIdOf(older)), {
      message: "the focus is not on the first control of the other question's item",
    })
    .toBe(true);
});

/** The tiles that wait on the asks, coverage and results reads, each with the line it says while
 *  they are held. */
const HELD_TILES = [
  ["met", "Loading which checks serve each statement and the checks' results…"],
  ["passed", "Loading the checks' results…"],
  ["questions", "Loading the questions…"],
] as const;

/** Holds Dashboard's reads of `key`'s open asks, coverage and results, and answers the one that
 *  lets them go. */
async function holdCountReads(page: Page, key: string): Promise<() => void> {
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

// SLOW(>=2s): the whole Dashboard seed before one load of the tab, with three of its reads held
// until each count's line is read.
test("the counts say what they wait for and draw no number until the asks, coverage and results reads answer @dashboard-waits @phone", async ({
  page,
}) => {
  const seed = await seedDashboard(thisMain());
  const release = await holdCountReads(page, seed.key);
  const panel = await openDashboard(page, seed.key);
  const waiting = waitingOf(panel);
  const progress = panel.getByRole("region", { exact: true, name: "Progress" });
  const line = waiting.locator("[data-view-loading]");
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
    await expect(box.locator("[data-view-loading]"), `${TILES[tile]} says nothing`).toHaveText(
      words
    );
    await expect(box.locator("[data-view-loading]")).toHaveAttribute("role", "status");
    await expect(box.getByRole("meter"), `${TILES[tile]} draws a meter`).toHaveCount(0);
    await expect(box, `${TILES[tile]} draws a number`).not.toContainText(/\d+ \/ \d+/);
  }
  const counted = await countedTiles(seed.key);
  // Children done is the issue read's alone, which answered.
  await expect(
    progress.getByRole("button", { name: new RegExp(`^${TILES.children}`) }).getByRole("meter")
  ).toHaveAttribute("aria-valuenow", String(counted.children.ids.length));

  release();
  await expect(countOf(waiting)).toHaveText(String(seed.items.length));
  await expect(line).toHaveCount(0);
  for (const [tile, name] of Object.entries(TILES) as [keyof typeof TILES, string][]) {
    const meter = progress.getByRole("button", { name: new RegExp(`^${name}`) }).getByRole("meter");
    await expect(meter, `the ${name} tile`).toHaveAttribute(
      "aria-valuenow",
      String(counted[tile].ids.length)
    );
    await expect(meter, `the ${name} tile`).toHaveAttribute(
      "aria-valuemax",
      String(counted[tile].whole)
    );
  }
});
