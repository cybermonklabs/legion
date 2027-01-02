/** @stack real close withdraws asks server-side, then reopen and version history are re-read */
import { execFile } from "node:child_process";
import { createHmac } from "node:crypto";
import { isAbsolute } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import type { Actor } from "@legion/contracts";

import type { Result } from "../web/src/api/paths";
import {
  baseUrl,
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  getArtifactText,
  getArtifactVersion,
  getIssue,
  getIssueEvents,
  getIssueResults,
  patchIssue,
  putProjectDefaultRepository,
  recordCheckResult,
  recordDeploy,
  requestApproval,
  reviewArtifact,
  setGatedSteps,
  withOpenedAsk,
} from "./api";
import {
  connectedDot,
  countDocumentSockets,
  documentEditor,
  pickVersion,
  reconnectedSockets,
} from "./editor";
import { fakeBrokerToken, fakeDpopProof, jwkThumbprint, newFakeDpopJwk } from "./fake-broker-token";
import { seedFakeGithub } from "./fake-github-helpers";
import { harnessPorts } from "./harness-ports";
import { harnessSignIn } from "./harness-signin";
import { inboxRow } from "./inbox-pane";
import { databaseAddress, withDatabase } from "./pg-url";
import { databaseUrl, sql } from "./psql";
import { sqlLiteral } from "./seed";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";
import { verifiedPersonOf } from "./verified-identity";

const asker = { actor: { id: "e2e-seed", kind: "session" } as Actor, as: "agent" as const };

const PROBE = { intervals: [50, 50, 100, 200, 500] };

const decisionBlock =
  ':::ask{#decision urgency="high" multiple="false" state="open"}\nShip now?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n';

const storedDecision = ':::ask{#decision urgency="high" multiple="false"}\n';
const storedResolvedDecision =
  ':::ask{#decision urgency="high" multiple="false" state="resolved"}\n';

async function decisionState(artifactId: string): Promise<string | undefined> {
  const text = await getArtifactText(artifactId);
  expect(text.markdown).toContain(storedDecision);
  return text.asks?.find((entry) => entry.block_id === "decision")?.state;
}

async function newestVersion(artifactId: string): Promise<number> {
  const { versions } = await getArtifact(artifactId, { login: "alice" });
  return Math.max(...(versions ?? []).map((version) => version.number));
}

interface Seeded {
  askIds: string[];
  artifactId: string;
  key: string;
}

async function seedIssue(project: string): Promise<Seeded> {
  await createProject({ key: project, name: project });
  const issue = await createIssue({
    project,
    spec: "## Plan\n\nContext.\n",
    title: "Close withdraws asks",
  });
  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ after: "end", markdown: decisionBlock, op: "insert" }] },
    asker
  );
  await expect
    .poll(
      async () =>
        ((await getIssue(issue.key)).open_asks ?? []).some((ask) => ask.block_id === "decision"),
      PROBE
    )
    .toBe(true);
  const block = ((await getIssue(issue.key)).open_asks ?? []).find(
    (ask) => ask.block_id === "decision"
  );
  if (block === undefined) {
    throw new Error("the decision block was not indexed");
  }
  const [plain, requested] = await Promise.all([
    createAsk(issue.key, { question: "Which region first?" }, asker),
    requestApproval(issue.primary_artifact_id, {}, asker),
  ]);
  const approval = withOpenedAsk(requested);
  return {
    askIds: [plain.id, block.id, approval.ask.id],
    artifactId: issue.primary_artifact_id,
    key: issue.key,
  };
}

interface Opened {
  decision: Locator;
  inbox: Page;
  page: Page;
  sockets: () => number;
}

async function openIssueAndInbox(
  browser: Browser,
  seeded: Seeded,
  { clock = false }: { clock?: boolean } = {}
): Promise<Opened> {
  const alice = await asUser(browser, "alice");
  const inbox = await alice.newPage();
  const page = await alice.newPage();
  const sockets = countDocumentSockets(page, seeded.artifactId);
  if (clock) await page.clock.install();
  await Promise.all([inbox.goto("/"), page.goto(`/issues/${seeded.key}`)]);
  for (const id of seeded.askIds) {
    await expect(inboxRow(inbox, id)).toBeVisible();
  }
  const decision = documentEditor(page).locator('[data-dispatch-ask-block="decision"]');
  await expectOpenDecision(decision);
  await expect(page.getByTestId("issue-whose-turn")).toHaveText("Waiting on you (3)");
  await expect(page.getByRole("button", { name: "Awaiting approval" })).toBeVisible();
  return { decision, inbox, page, sockets };
}

async function expectOpenDecision(decision: Locator): Promise<void> {
  await expect(decision.getByRole("radio", { name: "Ship Release it" })).toBeVisible();
  await expect(decision.getByRole("textbox", { name: "Ask a question back" })).toBeVisible();
  await expect(decision.getByTestId("ask-resolution-badge")).toHaveCount(0);
}

async function expectWithdrawn(
  { decision, inbox, page }: Opened,
  seeded: Seeded,
  closer: string
): Promise<void> {
  await expect(page.getByRole("button", { name: "Reopen" })).toBeVisible();
  await expect(page.getByTestId("issue-whose-turn")).toHaveCount(0);
  await expect(decision.getByTestId("ask-resolution-badge")).toHaveText("Withdrawn");
  await expect(decision).toContainText(`Withdrawn when ${closer} closed the issue`);
  await expect(decision).not.toContainText("Withdrawn by the close of");
  await expect(decision.getByRole("radio")).toHaveCount(0);
  await expect(decision.locator("[data-ask-answer]")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Awaiting approval" })).toHaveCount(0);
  await inbox.reload();
  await expect(inbox.getByText("Nothing needs you")).toBeVisible();
  for (const id of seeded.askIds) {
    await expect(inboxRow(inbox, id)).toHaveCount(0);
  }
}

// SLOW(>=2s): two pages of the issue, one of them the document editor with its own socket, then a
test("a person's Close withdraws the issue's asks and writes one version showing them resolved, and Reopen brings the asks back in one more", async ({
  browser,
}) => {
  const seeded = await seedIssue("CLOSE");
  const opened = await openIssueAndInbox(browser, seeded, { clock: true });
  const { decision, inbox, page, sockets } = opened;
  try {
    const before = await newestVersion(seeded.artifactId);
    await page.getByRole("button", { name: "Close issue" }).click();
    await expectWithdrawn(opened, seeded, "alice");

    const savedMarkdown = (await getArtifactVersion(seeded.artifactId, before)).markdown;
    expect(savedMarkdown).toContain(storedDecision);
    expect(savedMarkdown).not.toContain("state=");
    await pickVersion(page, before);
    const saved = page
      .getByRole("region", { name: `Document version ${before}` })
      .locator('[data-dispatch-ask-block="decision"]');
    await expect(saved).toContainText("Ship now?");
    await expect(saved.locator('ul[aria-label="Options"] li')).toHaveCount(2);
    await expect(saved.locator("[data-dispatch-ask-asked]")).toBeVisible();
    await expect(saved.getByRole("radio")).toHaveCount(0);
    await expect(saved.getByTestId("ask-resolution-badge")).toHaveCount(0);
    await expect(saved).not.toContainText("Withdrawn");
    await expect(saved.getByText("Resolved", { exact: true })).toBeVisible();
    await pickVersion(page, null);

    await reconnectedSockets(page, sockets, 2);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "false");
    await expect(page.getByText("Reload to edit.")).toHaveCount(0);
    await expect.poll(() => decisionState(seeded.artifactId), PROBE).toBe("resolved");
    await expect.poll(() => newestVersion(seeded.artifactId), PROBE).toBe(before + 1);
    expect((await getArtifactVersion(seeded.artifactId, before + 1)).markdown).toContain(
      storedResolvedDecision
    );
    await page.getByRole("button", { name: "Reopen" }).click();
    await expect(page.getByRole("button", { name: "Close issue" })).toBeVisible();
    await expect(page.getByTestId("issue-whose-turn")).toHaveText("Waiting on you (3)");
    await expect(decision.getByTestId("ask-resolution-badge")).toHaveCount(0);
    await expect(decision).not.toContainText("Withdrawn");
    await reconnectedSockets(page, sockets, 3);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
    await expect(page.getByText("Reload to edit.")).toHaveCount(0);
    await expectOpenDecision(decision);
    await expect(decision.getByRole("radio", { name: "Hold Wait for review" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Awaiting approval" })).toBeVisible();
    for (const id of seeded.askIds) {
      await expect(inboxRow(inbox, id)).toBeVisible();
    }
    await page.reload();
    await reconnectedSockets(page, sockets, 4);
    await expect(connectedDot(page)).toHaveText("connected");
    await expectOpenDecision(decision);
    expect(await decisionState(seeded.artifactId)).toBe("open");
    await expect.poll(() => newestVersion(seeded.artifactId), PROBE).toBe(before + 2);
    expect((await getArtifactVersion(seeded.artifactId, before + 2)).markdown).toContain(
      storedDecision
    );
  } finally {
    await page.context().close();
  }
});

const execFileAsync = promisify(execFile);

async function clickPersonalDone(page: Page, key: string, hasOpenChild = false) {
  const [patched] = await Promise.all([
    page.waitForResponse(
      (response) =>
        response.request().method() === (hasOpenChild ? "POST" : "PATCH") &&
        new URL(response.url()).pathname ===
          `/api/v1/issues/${key}${hasOpenChild ? "/status-change" : ""}`
    ),
    page.getByRole("button", { name: "Close issue", exact: true }).click(),
  ]);
  const headers = await patched.request().allHeaders();
  expect(headers.cookie?.includes("dsession=")).toBe(true);
  expect(headers.authorization).toBeUndefined();
  expect(patched.request().postDataJSON()).toEqual(
    hasOpenChild ? { status: "done", dry_run: true } : { status: "done" }
  );
  return patched;
}

async function runPersonalDoneDaemon(
  binary: string,
  stage: "defect" | "prepare" | "replay" | "late",
  issue: { key: string; project: string; repo: string; failure: string | undefined; late?: string }
): Promise<void> {
  const dispatch = databaseUrl();
  const server = process.env.DISPATCH_E2E_SERVER_BIN;
  const shared = process.env.DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY;
  const signing =
    process.env.DISPATCH_E2E_SIGNING_KEY ??
    (shared && createHmac("sha256", shared).update("dispatch dev sign-in").digest("base64url"));
  if (
    process.env.PLAYWRIGHT_BASE_URL ||
    process.env.DATABASE_URL ||
    !("path" in databaseAddress(dispatch)) ||
    !isAbsolute(binary) ||
    server === undefined ||
    !signing ||
    !isAbsolute(server)
  ) {
    throw new Error(
      "Personal Done replay needs harness-owned PostgreSQL and absolute daemon test and Dispatch binaries"
    );
  }
  const database = `personal_done_${issue.project.toLowerCase()}`;
  const daemon = withDatabase(dispatch, database);
  if (stage === "prepare") await sql(`CREATE DATABASE ${database}`);
  const { stdout } = await execFileAsync(
    binary,
    ["-test.v", "-test.run=^TestPersonalDoneBrowserDaemon$", "-test.timeout=40s"],
    {
      env: {
        ...process.env,
        PERSONAL_DONE_STAGE: stage,
        PERSONAL_DONE_DISPATCH_DB: dispatch,
        PERSONAL_DONE_DAEMON_DB: daemon,
        PERSONAL_DONE_DISPATCH_BIN: server,
        PERSONAL_DONE_FIXTURE_SIGNING_KEY: signing,
        PERSONAL_DONE_PROJECT: issue.project,
        PERSONAL_DONE_ISSUE: issue.key,
        PERSONAL_DONE_REPO: issue.repo,
        PERSONAL_DONE_FAILURE: issue.failure ?? "",
        PERSONAL_DONE_LATE_FAILURE: issue.late ?? "",
        PERSONAL_DONE_GITHUB_PORT: String(harnessPorts().fakeGithub.port),
        PERSONAL_DONE_ROOT: fileURLToPath(new URL("../../..", import.meta.url)),
      },
      timeout: 45_000,
    }
  );
  expect(stdout).toMatch(/^--- PASS: TestPersonalDoneBrowserDaemon\b/m);
}

async function tryPersonalDoneAsAgent(key: string, project: string, person: string): Promise<void> {
  const signer = await newFakeDpopJwk();
  const session = crypto.randomUUID();
  const token = fakeBrokerToken({
    active: true,
    client_id: "dispatch-token-exchange",
    exp: Math.floor(Date.now() / 1000) + 60,
    jkt: await jwkThumbprint(signer),
    person,
    project_scope: "person",
    projects: [project],
    scope: "person",
    session,
    valid_for: 8,
  });
  async function request(method: string, path: string, body?: { status: string }) {
    const url = new URL(path, baseUrl).href;
    return fetch(url, {
      method,
      body: body === undefined ? undefined : JSON.stringify(body),
      headers: {
        Authorization: `DPoP ${token}`,
        DPoP: await fakeDpopProof(signer, { accessToken: token, method, url }),
        ...(body === undefined ? {} : { "Content-Type": "application/json" }),
      },
    });
  }

  const identity = await request("GET", "/api/v2/me");
  expect(identity.status).toBe(200);
  expect(await identity.json()).toMatchObject({ person, session, project_scope: "person" });
  const refused = await request("PATCH", `/api/v1/issues/${key}`, { status: "done" });
  expect(refused.status).toBe(409);
  const body = await refused.text();
  expect(body).toContain("ISSUE_CHECKS_NOT_PASSING");
  expect(body).toContain("c-deploy-step (unknown, no_result_from_deploy)");
  expect(body).toContain("c-real-live (unknown, no_result_from_deploy)");
}

async function exercisePersonalDone(browser: Browser, repaired: boolean): Promise<void> {
  const daemon =
    test.info().project.name === "chromium" ? process.env.PERSONAL_DONE_DAEMON_TEST_BIN : undefined;
  test.skip(
    repaired && daemon === undefined,
    "the repaired history needs the Chromium daemon fixture"
  );
  if (daemon !== undefined) test.setTimeout(150_000);
  const project = repaired ? "LIVEDONE" : "FRESHDONE";
  const repo = `acme/${project.toLowerCase()}`;
  const person = harnessSignIn === "oidc" ? verifiedPersonOf("alice").email : "alice";
  const pull = 31;
  const head = "a".repeat(40);
  const repairPull = 32;
  const repairHead = "e".repeat(40);
  const merge = "b".repeat(40);
  const previous = "c".repeat(40);
  const current = "d".repeat(40);
  const checks = ["c-deploy-step", "c-real-live"];
  await createProject({ key: project, name: "Personal Done after delivery" });
  await putProjectDefaultRepository(project, repo);
  const { key } = await createIssue({
    project,
    title: "Ship the deployed changes",
    spec: "The deployed program answers the agreed checks.",
  });
  await patchIssue(key, { labels: ["legion"], status: "in_progress" });
  await seedFakeGithub({
    [repo]: {
      branch_commits: { main: [merge, previous, current] },
      commit_pulls: { [head]: [pull], ...(repaired ? { [repairHead]: [repairPull] } : {}) },
      contents: "read",
      database_id: 312,
      installation_id: 312,
      pull_requests: "read",
      pulls: {
        [pull]: {
          head_sha: head,
          state: "closed",
          merged: true,
          merge_commit_sha: merge,
          merged_at: new Date().toISOString(),
          title: `${key} ship the changes`,
        },
        ...(repaired
          ? {
              [repairPull]: {
                head_sha: repairHead,
                state: "closed",
                merged: true,
                merge_commit_sha: previous,
                merged_at: new Date().toISOString(),
                title: `${key} repair the reported failure`,
              },
            }
          : {}),
      },
    },
  });
  await sql(
    `INSERT INTO merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
     VALUES ('${repo}', 'main', '${current}', '{}', now())`,
    `INSERT INTO pull_request_heads
       (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
        merge_commit_sha, merged_at, attribution_complete, verified_head_repository,
        verified_repository_head_sha, verified_repository_event_at, pull_repository_id,
        pull_request_id, verified_repository_pull_repository_id, verified_repository_pull_request_id)
     VALUES ('${repo}', ${pull}, '${head}', 'ship', 'main', 'merged', ${sqlLiteral(key)}, now(),
             now(), '${merge}', now(), true, '${repo}', '${head}', now(), 312, 1000, 312, 1000)`,
    `INSERT INTO commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
     VALUES ('${repo}', '${previous}', '${merge}', true, now()),
            ('${repo}', '${current}', '${merge}', true, now())`
  );
  const content = checks
    .map(
      (id) =>
        `:::check{#${id} when="after_merge" subject="production" program="dispatch" surface="api" run="Read ${id} on the deployed build."}\n` +
        `The deployed build answers ${id}.\n:::\n`
    )
    .join("\n");
  await setGatedSteps(project, ["criteria"]);
  const { artifact } = await createIssueArtifact(key, { content, name: "verification.md" });
  await reviewArtifact(artifact.id, { state: "approved" }, { login: "alice" });

  const deploy = { repo, program: "dispatch" };
  const oldResults: string[] = [];
  let failure: string | undefined;
  if (repaired && daemon !== undefined) {
    await recordDeploy({ ...deploy, commit: merge });
    const { result } = await recordCheckResult(
      key,
      {
        check: "c-real-live",
        commit: merge,
        verdict: "fail",
        surface: "api",
        run: "Read c-real-live on the deployed build.",
        observed: "The original check did not answer.",
        negative_control: "A deployed build that answers the check does not produce this failure.",
      },
      asker
    );
    failure = result.id;
    oldResults.push(failure);
    const failed = (await getIssueResults(key)).checks?.find(
      (check) => check.block_id === "c-real-live"
    );
    expect(failed?.pass_stands).toMatchObject({
      answer: "no",
      reason: "fail",
      results: [failure],
      deploy: { commit: merge },
    });
    await sql(
      `INSERT INTO pull_request_heads
         (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
          merge_commit_sha, merged_at, attribution_complete, verified_head_repository,
          verified_repository_head_sha, verified_repository_event_at, pull_repository_id,
          pull_request_id, verified_repository_pull_repository_id, verified_repository_pull_request_id)
       VALUES ('${repo}', ${repairPull}, '${repairHead}', 'repair', 'main', 'merged', ${sqlLiteral(key)},
               now(), now(), '${previous}', now(), true, '${repo}', '${repairHead}', now(), 312, 1001, 312, 1001)`,
      `INSERT INTO commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
       VALUES ('${repo}', '${current}', '${previous}', true, now())`
    );
  }
  await recordDeploy({ ...deploy, commit: previous });
  for (const check of checks) {
    const { result } = await recordCheckResult(
      key,
      {
        check,
        commit: previous,
        verdict: "pass",
        surface: "api",
        run: `Read ${check} on the deployed build.`,
        observed: "The deployed build answered the check.",
        negative_control: "A build that does not answer the check fails.",
      },
      asker
    );
    oldResults.push(result.id);
  }
  const standings = (read: Result<"/api/v1/issues/{key}/results", "get">) =>
    checks.map((id) => read.checks?.find((check) => check.block_id === id)?.pass_stands);
  expect(standings(await getIssueResults(key))).toMatchObject(
    checks.map(() => ({ answer: "yes", deploy: { commit: previous } }))
  );
  await recordDeploy({ ...deploy, commit: current });
  if (!repaired) {
    const { result } = await recordCheckResult(
      key,
      {
        check: "c-real-live",
        commit: previous,
        verdict: "pass",
        surface: "api",
        run: "Read c-real-live on the deployed build.",
        observed: "A repeat on the preceding build still passed after the newer deployment.",
        negative_control: "A build that does not answer the check fails.",
      },
      asker
    );
    oldResults.push(result.id);
  }
  const fixture = { key, project, repo, failure };
  const before = await getIssueResults(key);
  expect(standings(before)).toMatchObject(
    checks.map(() => ({
      answer: "unknown",
      reason: "no_result_from_deploy",
      deploy: { commit: current },
    }))
  );
  expect(
    before.checks?.flatMap((check) => check.results?.map((result) => result.id) ?? []).sort()
  ).toEqual(oldResults.sort());

  const deliveryQuery = `SELECT repo, number, state, merge_commit_sha FROM pull_request_heads
                          WHERE issue_key = ${sqlLiteral(key)} ORDER BY repo, number`;
  const delivered = await sql(deliveryQuery);
  expect(delivered).toBe(
    [
      `${repo}|${pull}|merged|${merge}`,
      ...(repaired ? [`${repo}|${repairPull}|merged|${previous}`] : []),
    ].join("\n")
  );
  const deployQuery = `SELECT commit_sha FROM deploys WHERE repo = '${repo}' AND program = 'dispatch'
                       ORDER BY deployed_at, id`;
  const deployments = (
    failure === undefined ? [previous, current] : [merge, previous, current]
  ).join("\n");
  expect(await sql(deployQuery)).toBe(deployments);
  const alice = await asUser(browser, "alice");
  try {
    const closePath = `/api/v2/issues/${key}/close`;
    const page = await alice.newPage();
    if (daemon !== undefined && failure !== undefined) {
      await test.step("the signed-in person's Close cannot skip an unresolved defect", async () => {
        await runPersonalDoneDaemon(daemon, "defect", fixture);
        await page.goto(`/issues/${key}`);
        const before = await getIssueEvents(key);
        const denied = await clickPersonalDone(page, key);
        expect(denied.status()).toBe(409);
        const reason = await denied.text();
        expect(reason).toContain("CLOSE_DEFECT_OPEN");
        expect(reason).toContain(failure);
        expect((await getIssue(key)).status).toBe("in_progress");
        expect(await getIssueEvents(key)).toEqual(before);
      });
    }
    if (daemon !== undefined) {
      await test.step("prepare and stop the first daemon", () =>
        runPersonalDoneDaemon(daemon, "prepare", fixture));
    }
    if (!repaired && daemon !== undefined) {
      expect(process.env.DISPATCH_PARENT_STATUS_RULE_PROJECTS?.split(",")).toContain(project);
      await test.step("an open child refuses the signed-in person's Close", async () => {
        const child = await createIssue({
          project,
          parent: key,
          title: "Open child of the delivery",
        });
        await page.goto(`/issues/${key}`);
        const before = await getIssueEvents(key);
        const denied = await clickPersonalDone(page, key, true);
        expect(denied.status()).toBe(409);
        expect(await denied.text()).toContain(child.key);
        expect((await getIssue(child.key)).status).not.toBe("done");
        expect((await getIssue(key)).status).toBe("in_progress");
        expect(await getIssueEvents(key)).toEqual(before);
        await patchIssue(child.key, { parent: null });
      });
    }
    const open = await alice.request.get(closePath);
    expect(open.status()).toBe(200);
    const openState = await open.json();
    expect(openState).toMatchObject({
      state: "open",
      disposition: null,
      blockers: [{ rule: "CLOSE_CHECK_PENDING", keys: expect.arrayContaining(checks), count: 2 }],
    });
    const history = await getIssueEvents(key);
    expect(history.filter(({ type }) => type === "issue.closed")).toHaveLength(0);
    const lastBeforeClose = Math.max(...history.map((event) => event.seq));
    await test.step("the same person's proven agent cannot use the exception", async () => {
      await tryPersonalDoneAsAgent(key, project, person);
      const after = await alice.request.get(closePath);
      expect(after.status()).toBe(200);
      expect(await after.json()).toEqual(openState);
      expect(await getIssueEvents(key)).toEqual(history);
      expect(await getIssueResults(key)).toEqual(before);
    });
    const refused = await test.step("verified close waits for both current results", async () => {
      const request = await alice.request.post(closePath, {
        data: { request_id: crypto.randomUUID(), expected_revision: openState.revision },
      });
      expect(request.status()).toBe(409);
      expect(await request.text()).toContain("CLOSE_CHECK_PENDING");
      const state = await alice.request.get(closePath);
      expect(state.status()).toBe(200);
      const record = (await state.json()).request;
      expect(record).toMatchObject({ code: "CLOSE_CHECK_PENDING" });
      return record;
    });

    await page.goto(`/issues/${key}`);
    await test.step("signed-in person clicks Close issue", async () => {
      const patched = await clickPersonalDone(page, key);
      expect(patched.status(), "the signed-in Close issue PATCH status").toBe(200);
      await expect(page.getByRole("button", { name: "Reopen issue", exact: true })).toBeVisible();
    });

    if (daemon !== undefined) {
      await test.step("restart the daemon and replay the committed close and recorded defects", () =>
        runPersonalDoneDaemon(daemon, "replay", fixture));
    }

    const closed = await alice.request.get(closePath);
    expect(closed.status()).toBe(200);
    expect(await closed.json()).toMatchObject({
      state: "closed",
      disposition: "ordinary",
      close_request_id: null,
      request: refused,
    });
    expect((await getIssue(key)).status).toBe("done");
    expect(await getIssueResults(key)).toEqual(before);
    expect(await sql(deliveryQuery)).toBe(delivered);
    expect(await sql(deployQuery)).toBe(deployments);

    const newEvents = await getIssueEvents(key, { after: lastBeforeClose });
    const actor = {
      kind: "user",
      id: person,
      proven: true,
    };
    expect(newEvents.filter(({ type }) => type === "issue.closed")).toMatchObject([
      {
        actor,
        payload: {
          status: "done",
          closed_by_person: true,
          close: { actor, disposition: "ordinary", request_id: null },
        },
      },
    ]);
    expect(
      newEvents.filter(
        ({ type }) =>
          type === "issue.updated" ||
          type === "result.recorded" ||
          type === "pull_request.finalized"
      )
    ).toEqual([]);

    if (daemon !== undefined && failure !== undefined) {
      await test.step("keep the new production failure across another daemon boot", async () => {
        const { result } = await recordCheckResult(
          key,
          {
            check: "c-real-live",
            commit: current,
            verdict: "fail",
            surface: "api",
            run: "Read c-real-live on the deployed build.",
            observed: "The new deployed build no longer answers.",
            negative_control: "The preceding deployed build answered the check.",
          },
          asker
        );
        const failed = await getIssueResults(key);
        expect(standings(failed)).toMatchObject([
          { answer: "unknown", reason: "no_result_from_deploy", deploy: { commit: current } },
          { answer: "no", reason: "fail", results: [result.id], deploy: { commit: current } },
        ]);
        const afterFailure = await getIssueEvents(key);
        expect(afterFailure.filter(({ type }) => type === "issue.closed")).toHaveLength(1);
        await runPersonalDoneDaemon(daemon, "late", { ...fixture, late: result.id });
        expect(await getIssueResults(key)).toEqual(failed);
        expect(await getIssueEvents(key)).toEqual(afterFailure);
        expect((await getIssue(key)).status).toBe("done");
      });
    }
  } finally {
    await alice.close();
  }
}

for (const [history, repaired] of [
  ["with a delivered repair", true],
  ["without defect history", false],
] as const) {
  // SLOW(>=2s): an approved verification, two deployments, and a signed-in page that closes against real Dispatch.
  test(`a person's Close records ordinary Done between production results ${history}`, ({
    browser,
  }) => exercisePersonalDone(browser, repaired));
}

// SLOW(>=2s): the six-call seed and two pages, one of them the document editor with its own
test("an agent session's close names the session on the withdrawn decision", async ({
  browser,
}) => {
  const seeded = await seedIssue("AGENT");
  const opened = await openIssueAndInbox(browser, seeded);
  try {
    await patchIssue(
      seeded.key,
      { status: "done" },
      { actor: { id: "closer-session", kind: "session" }, as: "agent" }
    );
    await expectWithdrawn(opened, seeded, "session:closer-s…");
  } finally {
    await opened.page.context().close();
  }
});

// SLOW(>=2s): the six-call seed and two pages, one of them the document editor with its own
test("the Legion daemon's close names the daemon whole on the withdrawn decision", async ({
  browser,
}) => {
  const seeded = await seedIssue("DAEMON");
  const opened = await openIssueAndInbox(browser, seeded);
  try {
    await patchIssue(
      seeded.key,
      { status: "done" },
      { actor: { id: "legion-daemon:E2E", kind: "session" }, as: "agent" }
    );
    await expectWithdrawn(opened, seeded, "legion-daemon:E2E");
  } finally {
    await opened.page.context().close();
  }
});

test("a closed issue's document names no unsent edit to a person who typed nothing", async ({
  browser,
}) => {
  await createProject({ key: "READ", name: "READ" });
  const issue = await createIssue(
    { project: "READ", spec: "## Plan\n\nContext.\n", title: "Closed" },
    asker
  );
  await patchIssue(issue.key, { status: "done" }, asker);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const load of ["first", "reload"]) {
      if (load === "first") {
        await page.goto(`/issues/${issue.key}/spec`);
      } else {
        await page.reload();
      }
      await expect(documentEditor(page)).toContainText("Context.");
      await expect(
        page.getByText("This issue is closed. Its document is read-only.")
      ).toBeVisible();
      await expect(connectedDot(page)).toHaveAccessibleName("connected");
    }
  } finally {
    await alice.close();
  }
});
