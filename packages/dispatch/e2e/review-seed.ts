/** The one corpus both review layers open `e2e/review-routes.ts`'s pages against: the accessibility
 *  pass and the containerised visual review read the same rows, so a finding of one is a finding
 *  about the page the other shot.
 *
 *  It builds on the fixtures that already exist rather than writing a second corpus:
 *  `seedWorkspace` fills the Inbox, the Agents page, a broadcast, the answers, the projects and
 *  the issue tree, and the delivery fixtures fill `/delivery` and `/pipeline`. What it adds is
 *  the four documents the issue tabs need, the priorities the two priority pages are read
 *  against - `seedWorkspace` writes none, and both of those pages draw a sentence instead of a
 *  row for a deployment that has written no priority - the work under them and beside them,
 *  shaped as production's (`WORK`), two sessions that hold some of it, named as production's
 *  claim holders often are (`claimHolderSessions`), and the issue header of a working issue: its
 *  whose-turn chip, two labels and a message route someone receives. */
import { setLiveSessions } from "./agents";
import {
  claimIssue,
  createIssue,
  createIssueArtifact,
  createPlanReview,
  createPriority,
  getArtifact,
  getBroadcast,
  getIssue,
  getProjectArtifact,
  patchIssue,
  putAgentState,
  putDocumentRead,
} from "./api";
import { PIPELINE_AT, TIMELINE_FIXTURE_QUERY } from "./delivery-fixture";
import { seedDeliveryFixture, seedPipelineRows } from "./delivery-seed";
import { blockId } from "./editor";
import { awaitFact } from "./local-instance-support";
import { sql } from "./psql";
import type { ReviewSeed, SeededReadMarks } from "./review-routes";
import {
  DECISION,
  PERSON,
  priorities,
  REASON,
  REQUIREMENTS,
  WORK,
  type Work,
  type WorkName,
} from "./review-seed-texts";
import { sessionIds } from "./session-ids";
import { asWorkspaceSession, seedWorkspace } from "./workspace";
import { reviewSessions, workspaceSessions } from "./workspace-texts";

/** The machine `/machines/:machine` is opened on: the one the first seeded session reports.
 *  Read from the registry rather than written here, so a rename in `e2e/workspace.ts` moves
 *  that page's URL with it, and a registry that carries none fails by name rather than opening
 *  `/machines/undefined`, which draws a page saying it knows no such machine. */
function firstMachine(): string {
  const machine = workspaceSessions[0]?.machine_id;
  if (machine === undefined) {
    throw new Error("seedReviewRoutes: no seeded session names a machine");
  }
  return machine;
}

/** Writes, before any row draws a page, the read marks the pages of the shot set write as they
 *  are drawn, so each page shows the same reads whichever pages a run drew before it. A read mark
 *  cannot be taken back: an agent's `read_through` only moves forward and its `read_replies` only
 *  add ids (`putUserAgentState`, `api/state.go`), and a document's read version is what the Spec
 *  tab compares its blocks against. So a page that wrote one changed every page drawn after it -
 *  the rail's Agents badge read "New replies 2" before the broadcast page and "New reply 1" after
 *  it - and the visual layer, which seeds once for the whole run, held each of those two states
 *  in the baselines of the rows on either side.
 *
 *  The pages of the shot set can write two kinds of read mark as they draw: the broadcast page's
 *  read of the replies its recipients wrote (`BroadcastPage.tsx`, `useMarkShownRepliesRead`),
 *  which it sends while the server counts one of a recipient's replies unread, and the Spec tab's
 *  read of the issue's spec at the version it shows, its newest (`useSpecMarks`), which it sends
 *  only while the stored read version is another one. These are those writes, the same requests
 *  the pages send: after them the Spec tab sends no mark, in the desktop row or the phone row, and
 *  a repeat of the broadcast page's mark changes nothing. It answers the marks it wrote, which the
 *  visual rows' guard lets a page write again only exactly as they stand (`isSeededReadMark`,
 *  e2e/visual-guard.ts): a page of the shot set that comes to write another mark as it draws needs
 *  that mark written here, and until it is, the guard stops the write and fails the row that made
 *  it, by name. */
async function markWhatTheShotPagesRead(
  broadcastId: string,
  issue: string,
  specId: string
): Promise<SeededReadMarks> {
  const broadcast = await getBroadcast(broadcastId);
  const agents: Record<string, readonly string[]> = {};
  let replies = 0;
  for (const recipient of broadcast.recipients ?? []) {
    // The page's own filter: a reply its session wrote, by kind and id, which is what the server
    // takes in `read_replies` and refuses the whole write over one that fails it.
    const shown = (recipient.replies ?? [])
      .filter(
        (reply) => reply.author.kind === "session" && reply.author.id === recipient.session_id
      )
      .map((reply) => reply.id);
    if (shown.length > 0) {
      await putAgentState(recipient.session_id, { read_replies: shown });
      agents[recipient.session_id] = [...(agents[recipient.session_id] ?? []), ...shown];
      replies += shown.length;
    }
  }
  if (replies === 0) {
    throw new Error(
      "seedReviewRoutes: the broadcast holds no reply its recipients wrote, so its page marks " +
        "nothing read and the rows' Agents badge reads a state no baseline holds"
    );
  }
  if (specId === "") {
    throw new Error(`seedReviewRoutes: ${issue} has no spec for its Spec tab to read`);
  }
  // The server lists a document's versions oldest first, and the Spec tab shows the one with the
  // highest number (`versionsNewestFirst`, then the first): so the mark is the highest number, read
  // from every version, and never the list's first, which is the newest only for a one-version spec.
  const numbers = ((await getArtifact(specId)).versions ?? []).map((version) => version.number);
  if (numbers.length === 0) {
    throw new Error(`seedReviewRoutes: ${issue}'s spec has no version for its Spec tab to read`);
  }
  const version = Math.max(...numbers);
  await putDocumentRead(specId, version);
  return { agents, documents: { [specId]: version } };
}

/** Waits, within `boundMs`, until the document service owes no document a settlement, then holds
 *  that the corpus records no check result and holds no pull request's head, so no read of a shot
 *  page has a settlement to run or a commit to ask GitHub about. */
async function awaitNothingOwed(boundMs: number): Promise<void> {
  await awaitFact({
    boundMs,
    fact: "seedReviewRoutes: the document service owes no document of the corpus a settlement",
    holds: (owed) => owed === "",
    // A tenth of a second between reads, as the seed's other waits read.
    intervalMs: 100,
    read: () =>
      sql(
        `SELECT coalesce(string_agg(artifact_id::text, ', ' ORDER BY artifact_id), '')
           FROM doc_settlements_pending`
      ),
    show: (owed) => `settlements owed to ${owed}`,
  });
  const held = await sql(
    `SELECT (SELECT count(*) FROM check_results) || ' ' || (SELECT count(*) FROM pull_request_heads)`
  );
  if (held !== "0 0") {
    const [results, heads] = held.split(" ");
    throw new Error(
      `seedReviewRoutes: the corpus records ${results} check result(s) and ${heads} pull request ` +
        "head(s): the Verification tab's read would ask GitHub which pull request holds a " +
        "result's commit and write the answer, a write the visual rows' corpus must not take"
    );
  }
}

/** Seeds the review corpus into an empty database; the caller resets first. `boundMs` is the
 *  bound of the seed's waits, which `seedWorkspace` gives each of its own: the caller's, so a
 *  browser row's seed gives up at the bound that row's assertions use. */
export async function seedReviewRoutes({
  boundMs,
}: {
  readonly boundMs: number;
}): Promise<ReviewSeed> {
  const workspace = await seedWorkspace({ boundMs });
  // The registry with the two claim holders beside the workspace's sessions, written before any
  // of them claims an issue, so the Agents page lists them and each claim reads as held.
  await setLiveSessions(reviewSessions);
  const issue = workspace.issues.workflow;

  // `seedPipelineFixture()` is `seedDeliveryFixture()`'s settings row written a second time and
  // then the Pipeline's own rows, and `delivery_settings` holds one row, so the two fixtures are
  // seeded as their halves: the settings and the timeline's rows, then `seedPipelineRows()`,
  // which only updates that one row's job names before writing the Pipeline's runs.
  await seedDeliveryFixture();
  await seedPipelineRows();

  // The freshness rows of the Delivery and the Pipeline pages, pinned to the verdict a
  // reconcile pass reaches here. Nothing seeds a GitHub App for `acme/widgets`, so every pass
  // this server runs against the corpus fails with exactly the error written below, and a
  // failed pass leaves `last_reconcile_at` null and overwrites `last_error` with it
  // (`delivery/reconcile.go`, `store.go`'s `RecordReconcileError`). What is not fixed is
  // WHETHER a pass has run: the first tick is jittered across the five-minute interval
  // (`delivery.ReconcileInterval`), so one run of these pages read "PRs never checked" and the
  // next, ninety seconds later, read "PRs never checked: the GitHub App is not installed on
  // acme/widgets" - eight lines of difference across the two pages, and two labels of
  // different widths, which no mask can cover and no wait can settle inside a row. Writing the
  // verdict here makes both reads the same whether a pass has run or not, as
  // `e2e/delivery.e2e.ts` writes it for the same reason.
  await sql(
    `UPDATE delivery_settings
       SET last_error = 'the GitHub App is not installed on acme/widgets'
     WHERE singleton`
  );

  const requirements = await createIssueArtifact(issue, {
    content: REQUIREMENTS,
    name: "requirements.md",
  });
  const served = `dispatch://${issue}/artifact/${requirements.artifact.slug}`;

  const plan = await createIssueArtifact(issue, {
    // A `needs` pointer names a task of the plan's own document, so both tasks are written in
    // the one upload that makes the plan.
    content: `How ${issue} is built.

:::plan_task{#t0 serves="${served}#b-r1"}
Write the route table.
:::

:::plan_task{#t1 serves="${served}#b-r2" needs="dispatch://${issue}/artifact/plan-md#b-t0"}
Draw each page and read the locator that says it is drawn.
:::
`,
    name: "plan.md",
  });
  // A plan is approved by its plan review, never by a person, and the tab draws that chip.
  await createPlanReview(plan.artifact.id, 1);

  // No result is recorded against either check: where a result's commit stands is judged against
  // the head of the pull request Dispatch holds for the issue, which would need a fake-GitHub
  // repository this corpus has no other use for (`e2e/verification.e2e.ts`). Both checks
  // therefore read "No result", which is a state the tab draws.
  await createIssueArtifact(issue, {
    content: `How ${issue} is proved.

:::check{#c-routes serves="${served}#b-r1" surface="cli" run="bun test e2e/__tests__/review-routes.test.ts" negative_control="Drop a row and the test names the route it no longer covers."}
Every route of the router is reviewed or excluded.
:::

:::check{#c-ready serves="${served}#b-r2" surface="browser" run="bunx playwright test --config e2e/playwright.config.ts" negative_control="Point a row at a skeleton and the run times out on it."}
Each page is read once it is drawn.
:::
`,
    name: "verification.md",
  });

  const specId = (await getIssue(issue)).primary_artifact_id ?? "";
  const shaped = await blockId(specId, "One command, a seeded corpus, a signed-in browser.");
  // The decision's words cite the block it shaped as well as its `shaped` attribute tying them:
  // a decision card draws its words, so the card beside the spec draws that block's own words,
  // which `e2e/review-routes.ts`'s `issue-spec` row waits on to know the reference graph answered.
  // The agent writes it, so its `decided_by` names the seed's session and it waits for alice's
  // review, under "Waiting for your review", where the `issue-decisions` row reads it: a decision
  // alice wrote would be hers, which waits for nobody's review.
  await createIssueArtifact(
    issue,
    {
      content: `:::decision{#d1 shaped="dispatch://${issue}/spec#b-${shaped}"}\n### ${DECISION}\n\n${REASON} Shapes dispatch://${issue}/spec#b-${shaped}.\n:::\n`,
      name: "choices.md",
    },
    { as: "agent" }
  );

  // The workflow issue's header reads as a working issue's does: the decision its spec asks
  // waits on alice, the signed-in reader, so the header carries "Waiting on you"; it carries two
  // labels; and its message route is a role the Planner session holds in the fake Envoy
  // (`workspaceSessions`), so the route reaches someone and the header warns of nothing.
  await patchIssue(issue, { labels: ["dispatch", "testing"], route: "role:planner" });

  // The work this corpus adds (`WORK`), created one at a time for the reason `seedWorkspace`
  // creates its own so: the server numbers a key as it inserts the issue, and the pages these
  // rows shoot print keys. Each description that names one of them is written with its key.
  const names = Object.keys(WORK) as WorkName[];
  const keys = {} as Record<WorkName, string>;
  for (const name of names) {
    const { project, title } = WORK[name];
    keys[name] = (await createIssue({ project, title })).key;
  }

  // The priorities `/priorities` lists, the first of which `/priorities/:id` opens, and the work
  // under them. The workflow issue stands in `in_progress`, so the first's row counts it in
  // flight and its own page lists it; the freshness-folds issue stands in `backlog`, so it is a
  // row of the second fault list, under the first priority. Three issues standing in triage
  // advance the next three, so their rows count work waiting. Every other issue of
  // `seedWorkspace`'s that is in flight advances none, which is a row of the first fault list
  // beside `WORK`'s own. The relations are written last, so the activity of each issue keeps the
  // order the rows above it were seeded in, and each write is one after the other: a priority's
  // margin lists its history newest first by the order the store wrote it, so two writes made at
  // once land in either order and the page differs between two runs of one tree (the 68 pixels
  // the visual review read on `priority` in two rounds). The priorities are written one after
  // another too, since each takes the last place of the order as it is written.
  const [first, second, third, fourth, ...rest] = priorities(keys);
  const priority = await createPriority(first);
  const docs = await createPriority(second);
  const releases = await createPriority(third);
  const notes = await createPriority(fourth);
  const ids = [priority.id, docs.id, releases.id, notes.id];
  for (const one of rest) ids.push((await createPriority(one)).id);
  await patchIssue(issue, { advances: [priority.id] });
  await patchIssue(workspace.issues.folds, { advances: [priority.id] });
  await patchIssue(workspace.issues.rotate, { advances: [docs.id] });
  await patchIssue(workspace.issues.snooze, { advances: [releases.id] });
  await patchIssue(workspace.issues.retracted, { advances: [notes.id] });
  // Each of `WORK`'s in its status, under its priority where it has one, in one write.
  for (const name of names) {
    const { status, under }: Work = WORK[name];
    const id = under === null ? undefined : ids[under];
    if (under !== null && id === undefined) {
      throw new Error(`seedReviewRoutes: ${name} is the work of priority ${under}, not written`);
    }
    await patchIssue(keys[name], id === undefined ? { status } : { advances: [id], status });
  }
  // Then the claims, after every status: a claim is a session's, and the session holds the
  // issue in the status it stands in.
  for (const name of names) {
    const { holder }: Work = WORK[name];
    if (holder !== undefined) {
      await claimIssue(keys[name], asWorkspaceSession(sessionIds[holder]));
    }
  }

  // The slug of the `Runbook` document `seedWorkspace` creates: read back rather than assumed,
  // so a rename there fails this seed instead of the page it opens.
  const runbook = await getProjectArtifact("CORE", "runbook");

  // Nothing owed before any row draws: a settlement the document service still owes runs when a
  // page opens that document's room and writes a version the shot would draw, and a result's
  // commit is one `GET /issues/{key}/results` asks GitHub the pull request of, writing what it
  // learns. The rows stop every write their pages send (e2e/visual-guard.ts) and a Go test holds
  // what the server writes while it answers their reads (visual_shot_reads_test.go); these two
  // the seed must leave settled itself.
  await awaitNothingOwed(boundMs);

  // Last, so the spec's newest version is the one its tab will show.
  const readMarks = await markWhatTheShotPagesRead(workspace.broadcast.id, issue, specId);

  return {
    broadcast: workspace.broadcast.id,
    deliveryQuery: TIMELINE_FIXTURE_QUERY,
    issue,
    issueArtifactSlug: requirements.artifact.slug,
    // The machine of the first seeded session, read from the registry this seed wrote rather
    // than named again here, so a rename in e2e/workspace.ts moves this page's URL with it.
    machine: firstMachine(),
    person: PERSON,
    pipelineAt: PIPELINE_AT,
    readMarks,
    // The id the create answered, which is this title written as a slug: read back rather than
    // spelled again here, so the rule that derives it stays the server's.
    priority: priority.id,
    project: "CORE",
    projectDocumentSlug: runbook.slug,
  };
}
