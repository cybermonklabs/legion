/** @stack real inventories the routed app, its shell and real server answers. Deferred reads and
 * replies are consequences of real seeded writes, not mocked query answers. */
import type { Preset } from "../web/src/features/issue-page/page-words";
import { getIssue } from "./api";
import { FIRST_LOAD_ACTS, runFirstLoadAct } from "./first-load-acts";
import { expectCanonicalView, namesPath, VIEWS, viewPath } from "./first-load-fixture";
import { seedWholeIssue, type WholeIssueSeed } from "./issue-layout-seed";
import { gotoIssue } from "./issue-page";
import { expect, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";

/** These are test literals, not VIEW_READS or production query factories. A new mounted producer
 * must change this inventory, even when another consumer already asks for the same route.
 * Read-mark PUTs are recorded alongside the inventory but are writes, not first-load reads. */
async function expectedInventory(seed: WholeIssueSeed, view: Preset): Promise<string[]> {
  const issue = await getIssue(seed.key);
  const slugOf = (id: string) => {
    const artifact = issue.artifacts?.find((artifact) => artifact.id === id);
    if (artifact === undefined) throw new Error(`The issue holds no artifact ${id}`);
    return artifact.slug;
  };
  const specSlug = slugOf(seed.specArtifactId);
  const planSlug = slugOf(seed.planArtifactId);
  const verificationSlug = slugOf(seed.verificationArtifactId);
  const key = seed.key;
  const root = `dispatch://${key}`;
  const statement = (id: string) => `${root}/spec#b-${id}`;
  // addDocumentBlocks keeps the summary callout's artifact address; only requirements use /spec.
  const summary = `${root}/artifact/${specSlug}#b-summary`;
  const task = (id: string) => `${root}/artifact/${planSlug}#b-${id}`;
  const check = (id: string) => `${root}/artifact/${verificationSlug}#b-${id}`;
  // A decision is a `decision` block of the spec, named by the spec's address the decisions read
  // answers for it (`DecisionEntry.ref`).
  const decision = statement;
  const requirements = [
    "r1",
    "r2",
    "r3",
    "r4",
    "r5",
    "r6",
    "r7",
    "r8",
    "r9",
    "r10",
    "r11",
    "r12",
    "r-cites",
  ].map(statement);
  const allTasks = ["t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9"].map(task);
  const allChecks = ["c1", "c2", "c3", "c4", "c5", "c6"].map(check);
  const allDecisions = seed.decisions.map(decision);
  const asks = [`${root}/ask/${seed.answeredAskId}`, `${root}/ask/${seed.openQuestion.askId}`];
  const cited = `${root}/artifact/${seed.documents.cited}`;
  const names: Record<Preset, readonly string[]> = {
    conversation: [
      root,
      summary,
      ...requirements,
      cited,
      ...["c2", "c3", "c4", "c5"].map(check),
      // Task 2 is drawn under requirement 2's open branch; its needs chip names task 1 as well.
      ...["t1", "t2", "t3", "t4", "t5", "t9"].map(task),
      // seededDecisions' second decision is under the answered ask, whose branch stays folded.
      ...allDecisions.filter((_, index) => index !== 1),
      ...asks,
      ...seed.comments.threads.map((id) => `${root}/comment/${id}`),
      `${root}/comment/${seed.comments.anchored}`,
      `${root}/message/${seed.messages.root}`,
    ],
    spec: [root, summary, ...requirements, cited],
    verification: [root, ...requirements, ...allChecks, cited],
    plan: [root, ...allTasks, ...["r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"].map(statement)],
    decisions: [
      root,
      ...allDecisions,
      ...asks,
      ...["r1", "r2", "r3", "r4", "r5", "r6"].map(statement),
    ],
    dashboard: [],
    threads: [],
  };
  // IssueMarginPanel mounts GitHubLink only with Details and Development open, never here.
  const common = [
    "GET /api/v1/credential-requests?approver=me",
    "GET /api/v1/inbox",
    "GET /api/v1/me/agents/state",
    "GET /api/v1/me/replies?kind=reply%2Cagent&limit=1",
    "GET /api/v1/me/state",
    "GET /api/v1/projects",
    `GET /api/v1/projects/LAY/architecture-sources`,
    `GET /api/v1/projects/LAY/architecture`,
    `GET /api/v1/issues/${key}?artifacts=brief`,
    `GET /api/v1/issues/${key}/asks?state=open`,
    `GET /api/v1/issues/${key}/decisions?outline=true`,
    `GET /api/v1/issues/${key}/comments?artifact=${seed.specArtifactId}`,
    `GET /api/v1/issues/${key}/subscribers`,
    `GET /api/v1/me/replies?issue=${key}&state=unread`,
    `GET /api/v1/artifacts/${seed.specArtifactId}/blocks`,
    `GET /api/v1/artifacts/${seed.planArtifactId}/blocks`,
    `GET /api/v1/artifacts/${seed.verificationArtifactId}/blocks`,
    "GET /api/v1/agents?id=issue-layout-planner",
  ];
  const byView: Record<Preset, readonly string[]> = {
    conversation: [
      `GET /api/v1/issues/${key}/results?results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all`,
      `GET /api/v1/issues/${key}/coverage`,
      `GET /api/v1/issues/${key}/comments`,
      `GET /api/v1/issues/${key}/messages?outline=true`,
      `GET /api/v1/issues/${key}/events?limit=1&order=desc&fields=marks`,
      // No newest thread write is drawn: NodeRow's folded one-line rows mount no ThreadReadMark.
    ],
    spec: [
      `GET /api/v1/issues/${key}/results?check_words=none&results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all`,
      `GET /api/v1/issues/${key}/coverage`,
    ],
    verification: [
      `GET /api/v1/issues/${key}/results?results=drawn`,
      `GET /api/v1/issues/${key}/asks?state=all&words=none`,
      `GET /api/v1/issues/${key}/coverage`,
      // Verification's Author uses useAgentText's cached titles, not AgentName's registry read.
    ],
    plan: [
      `GET /api/v1/issues/${key}/results?check_words=none&results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all&words=none`,
      `GET /api/v1/issues/${key}/coverage?words=none`,
    ],
    decisions: [
      `GET /api/v1/issues/${key}/results?check_words=none&results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all`,
      `GET /api/v1/issues/${key}/coverage?words=none`,
      `GET /api/v1/me/replies?issue=${key}&limit=200`,
    ],
    dashboard: [
      `GET /api/v1/issues/${key}/results?check_words=none&results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all&words=none`,
      `GET /api/v1/issues/${key}/coverage?words=none`,
      `GET /api/v1/issues/${key}/handoffs`,
      // Dashboard's legionIssueQuery subscribes /ws/live; it sends no /legion GET.
      `GET ${namesPath([statement("r1"), statement("r2"), statement("r4"), statement("r5")])}`,
    ],
    threads: [
      `GET /api/v1/issues/${key}/results?check_words=none&results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all&words=none`,
      `GET /api/v1/issues/${key}/coverage?words=none`,
      `GET /api/v1/issues/${key}/comments?limit=20&person=in&order=activity&replies=heads`,
      `GET /api/v1/issues/${key}/messages?limit=20&person=in&order=activity&replies=heads`,
      `GET /api/v1/issues/${key}/asks?limit=20&thread=1&order=activity&replies=heads`,
      `GET /api/v1/issues/${key}/events?limit=200&order=desc&fields=marks`,
    ],
  };
  return [
    ...common,
    ...byView[view],
    ...(names[view].length === 0 ? [] : [`GET ${namesPath(names[view])}`]),
  ].sort();
}

for (const view of VIEWS) {
  // SLOW(>=2s): writes the whole real-stack issue, loads its shell and waits for 1,500 ms of quiet.
  test(`${view} first load has its literal request inventory with Details shut @phone`, async ({
    page,
  }, info) => {
    test.setTimeout(150_000);
    const seed = await seedWholeIssue();
    const expected = await expectedInventory(seed, view);
    await page.setViewportSize(
      info.project.name === "iphone" ? { width: 390, height: 844 } : { width: 1440, height: 900 }
    );
    const traffic = watchApiRequests(page);
    await gotoIssue(page, viewPath(seed.key, view));
    await expectCanonicalView(page, seed, view);
    await expectLoadSettled(traffic);
    await info.attach("first-load-requests", {
      body: JSON.stringify(traffic.requests, null, 2),
      contentType: "application/json",
    });
    expect(
      traffic.requests
        .filter(({ method }) => method === "GET")
        .map(({ method, path }) => `${method} ${path}`)
        .sort()
    ).toEqual(expected);
  });
}

for (const act of FIRST_LOAD_ACTS) {
  // SLOW(>=2s): real fixture writes, one cold load, the deferred act and the settled literal list.
  test(`${act.title}: literal act request inventory @phone`, async ({ page }, info) => {
    test.setTimeout(180_000);
    await runFirstLoadAct(page, act, info, false);
  });
}
