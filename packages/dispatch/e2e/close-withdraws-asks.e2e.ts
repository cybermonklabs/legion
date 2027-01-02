/** @stack real close withdraws asks server-side, then reopen and version history are re-read */
import { execFile } from "node:child_process";
import { isAbsolute } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import type { Actor } from "@legion/contracts";
import { newDpopKey } from "@legion/cipher-client/dpop";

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
  retractCheckResult,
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
import { fakeBrokerToken, jwkThumbprint } from "./fake-broker-token";
import { type FakeGithubRepo, patchFakeGithubRepo, seedFakeGithub } from "./fake-github-helpers";
import { hashedId, pullRequestIdOf } from "./fake-github-ids";
import { githubDelivery, postSigned, waitForListener } from "./github-events";
import { harnessPorts } from "./harness-ports";
import { type DispatchProcess, pinnedTo, responseAttributionHeader } from "./harness-processes";
import { harnessSignIn } from "./harness-signin";
import { inboxRow } from "./inbox-pane";
import { databaseAddress, withDatabase } from "./pg-url";
import { databaseUrl, openPsql, sql } from "./psql";
import { sqlLiteral } from "./seed";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";
import { verifiedClaims, verifiedPersonOf } from "./verified-identity";

const asker = { actor: { id: "e2e-seed", kind: "session" } as Actor, as: "agent" as const };
const personalDoneProof = process.env.DISPATCH_E2E_PERSONAL_DONE === "1";
const closeVariants = [
  ["first", "first deployment", 409],
  ["missing", "one preceding result is missing", 409],
  ["never", "one check never passed on any deployment", 409],
  ["retracted", "one preceding pass was retracted", 409],
  ["superseded", "a preceding pass was replaced by a failure", 409],
  ["failed-previous", "the check failed on the preceding deployment", 409],
  ["definition", "the current approved check has a new definition", 409],
  ["unrelated", "a preceding pass belongs to another repository", 409],
  ["too-old", "only the deploy before the preceding one passed", 409],
  ["mixed", "one current pass and one immediately preceding pass", 200],
  ["v2", "a signed-in person records ordinary Done through version 2 of the API", 200],
  ["child", "a child is open", 409],
  ["defect", "an earlier failure remains unresolved", 409],
  ["failure", "a current check failed", 409],
  ["required", "an unrelated required result is missing", 409],
  ["racing-failure", "a failure lands between the results read and dashboard close", 409],
  ["racing-deploy", "the deployment changes between the results read and dashboard close", 409],
  ["merge", "the current build does not contain the merge", 409],
  ["unreadable", "the current build cannot be compared", 503],
  ["private", "a signed-in person without project access cannot close the eligible issue", 404],
  ["agent", "the same authority can close when both current checks pass", 200],
  ["cancel", "a person cancels a separate issue with a reason", 200],
  ["verified", "verified close waits for both new passes", 200],
] as const;
type CloseVariant = (typeof closeVariants)[number][0];
type ProtectedPull = Required<Pick<
  NonNullable<FakeGithubRepo["pulls"]>[string],
  "head_sha" | "head_ref" | "title" | "merge_commit_sha" | "merged_at"
>> & { state: "closed"; merged: true; updated_at: string };

async function signInForPersonalDone(browser: Browser, login: string) {
  if (!personalDoneProof) return asUser(browser, login);
  const person = verifiedPersonOf(login);
  const issuer = `http://127.0.0.1:${harnessPorts().signinIssuer.port}`;
  const queued = await fetch(`${issuer}/_dev/sign-in-as`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(verifiedClaims(person)),
  });
  expect(queued.status, "the independent issuer accepts the browser persona").toBe(204);
  const context = await browser.newContext({ extraHTTPHeaders: pinnedTo("a") });
  try {
    const page = await context.newPage();
    const [callback] = await Promise.all([
      page.waitForResponse((response) => new URL(response.url()).pathname === "/auth/callback"),
      page.goto("/auth/start?next=%2Fsettings"),
    ]);
    expect(callback.status(), "the browser's OIDC callback").toBe(302);
    await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
    const who = await context.request.get("/auth/whoami");
    expect(who.status()).toBe(200);
    expect(await who.json()).toMatchObject({ kind: "user", login: person.email });
    await page.close();
    return context;
  } catch (error) {
    await context.close();
    throw error;
  }
}

async function dashboardClose(page: Page, key: string, status: number) {
  await page.goto(`/issues/${key}`);
  const [patched] = await Promise.all([
    page.waitForResponse(
      (response) =>
        response.request().method() === "PATCH" &&
        new URL(response.url()).pathname === `/api/v1/issues/${key}`
    ),
    page.getByRole("button", { name: "Close issue", exact: true }).click(),
  ]);
  const headers = await patched.request().allHeaders();
  expect(headers.cookie?.includes("dsession=")).toBe(true);
  expect(headers.authorization).toBeUndefined();
  expect(patched.request().postDataJSON()).toEqual({ status: "done" });
  expect(patched.status(), "the signed-in Close issue PATCH status").toBe(status);
  if (personalDoneProof) {
    expect(JSON.parse(patched.headers()[responseAttributionHeader.toLowerCase()] ?? "null"))
      .toMatchObject({ process: "a" });
  }
  if (status === 200) await expect(page.getByRole("button", { name: "Reopen", exact: true })).toBeVisible();
  return patched;
}

async function dashboardCloseWithOpenChild(page: Page, key: string, child: string) {
  await page.goto(`/issues/${key}`);
  const writes: string[] = [];
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === `/api/v1/issues/${key}` && request.method() === "PATCH") {
      writes.push(request.method());
    }
  });
  const [refused] = await Promise.all([
    page.waitForResponse((response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/issues/${key}/status-change` &&
      response.request().postDataJSON().dry_run === true &&
      response.request().postDataJSON().status === "done" &&
      response.status() === 409
    ),
    page.getByRole("button", { name: "Close issue", exact: true }).click(),
  ]);
  expect(JSON.parse(refused.headers()[responseAttributionHeader.toLowerCase()] ?? "null"))
    .toMatchObject({ process: "a" });
  expect(await refused.json()).toMatchObject({
    code: "PARENT_STATUS_CONFLICT",
    error: expect.stringContaining(child),
  });
  const dialog = page.getByRole("dialog", { name: `Move ${key} to Done?` });
  await expect(dialog.getByText(child, { exact: false }).first()).toBeVisible();
  await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
  expect(writes).toEqual([]);
}

async function closeBehindPersonalDoneWrite<R>(
  key: string,
  repo: string,
  variant: "racing-failure" | "racing-deploy",
  close: () => Promise<R>,
  write: () => Promise<void>
) {
  const holder = openPsql(databaseUrl(), `personal-done-race-${key}`);
  const lock = variant === "racing-failure"
    ? `pg_advisory_xact_lock(x'4F574E52'::int, hashtext(${sqlLiteral(`issue:${key}`)}))`
    : `pg_advisory_xact_lock(hashtextextended(${sqlLiteral(`deploy:${repo}:dispatch`)}, 0))`;
  let writes: Promise<void> | undefined;
  let closes: Promise<R> | undefined;
  try {
    await holder.query("begin", `select ${lock}`);
    const pid = await holder.query("select pg_backend_pid()");
    const blocked = () => sql(`WITH RECURSIVE waiters(pid) AS (
      SELECT ${pid}::int
      UNION
      SELECT locks.pid FROM waiters JOIN pg_locks AS locks
        ON NOT locks.granted AND waiters.pid = ANY(pg_blocking_pids(locks.pid))
      ) SELECT count(*) - 1 FROM waiters`);
    writes = write();
    void writes.catch(() => undefined);
    await expect.poll(blocked, { message: "the competing write is in PostgreSQL before the click" }).toBe("1");
    closes = close();
    void closes.catch(() => undefined);
    await expect.poll(blocked, { message: "the browser close sampled the old results and reached its write lock" }).toBe("2");
    await holder.query("commit");
    await writes;
    return await closes;
  } finally {
    holder.close();
    await Promise.allSettled([writes, closes]);
  }
}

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

async function runPersonalDoneDaemon(
  binary: string,
  stage: "prepare" | "replay" | "late" | "defect",
  issue: { key: string; project: string; repo: string; failure: string | undefined; repair: string; late?: string }
): Promise<void> {
  const dispatch = databaseUrl();
  const server = process.env.DISPATCH_E2E_SERVER_BIN;
  if (
    process.env.PLAYWRIGHT_BASE_URL ||
    process.env.DATABASE_URL ||
    !("path" in databaseAddress(dispatch)) ||
    !isAbsolute(binary) ||
    server === undefined ||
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
        PERSONAL_DONE_PROJECT: issue.project,
        PERSONAL_DONE_ISSUE: issue.key,
        PERSONAL_DONE_REPO: issue.repo,
        PERSONAL_DONE_REPAIR: issue.repair,
        PERSONAL_DONE_FAILURE: issue.failure ?? "",
        PERSONAL_DONE_LATE_FAILURE: issue.late ?? "",
        PERSONAL_DONE_GITHUB_PORT: String(harnessPorts().fakeGithub.port),
        PERSONAL_DONE_ROOT: fileURLToPath(new URL("../../..", import.meta.url)),
      },
      timeout: 45_000,
    }
  ).catch((error: unknown) => {
    if (
      stage !== "prepare" && error instanceof Error && "stdout" in error &&
      /replaying .* changed the close or verified-close request/.test(String(error.stdout))
    ) {
      throw new Error("the daemon replay changed the stored close");
    }
    throw error;
  });
  expect(stdout).toMatch(/^--- PASS: TestPersonalDoneBrowserDaemon\b/m);
}

async function tryPersonalDoneAsAgent(
  key: string,
  project: string,
  person: string,
  afterRefusal?: () => Promise<void>
): Promise<void> {
  const signer = await newDpopKey();
  const session = crypto.randomUUID();
  const token = fakeBrokerToken({
    active: true,
    client_id: "dispatch-token-exchange",
    exp: Math.floor(Date.now() / 1000) + 60,
    jkt: await jwkThumbprint(signer.publicJwk),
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
        ...(personalDoneProof ? pinnedTo("a") : {}),
        DPoP: await signer.proof({ accessToken: token, method, url }),
        ...(body === undefined ? {} : { "Content-Type": "application/json" }),
      },
    });
  }

  const identity = await request("GET", "/api/v2/me");
  expect(identity.status).toBe(200);
  expect(await identity.json()).toMatchObject({ person, session, project_scope: "person" });
  for (const version of personalDoneProof ? [2, 1] : [1]) {
    const path = `/api/v${version}/issues/${key}`;
    expect((await request("GET", path)).status).toBe(200);
    const refused = await request("PATCH", path, { status: "done" });
    expect(refused.status).toBe(409);
    const body = await refused.text();
    expect(body).toContain("ISSUE_CHECKS_NOT_PASSING");
    expect(body).toContain("c-deploy-step (unknown, no_result_from_deploy)");
    expect(body).toContain("c-real-live (unknown, no_result_from_deploy)");
  }
  if (afterRefusal) {
    await afterRefusal();
    const accepted = await request("PATCH", `/api/v2/issues/${key}`, { status: "done" });
    expect(accepted.status, "the same proven agent may close when the current checks pass").toBe(200);
  }
}

async function exercisePersonalDone(
  browser: Browser,
  repaired: boolean,
  variant?: CloseVariant,
  wantedStatus = 200
): Promise<void> {
  const daemon =
    test.info().project.name === "chromium" ? process.env.PERSONAL_DONE_DAEMON_TEST_BIN : undefined;
  if (personalDoneProof && daemon === undefined) throw new Error("Personal Done needs the daemon proof binary");
  test.skip(repaired && daemon === undefined, "the repaired history needs the Chromium daemon fixture");
  if (daemon !== undefined) test.setTimeout(150_000);
  const project = variant === "private" ? "PRIVDONE" : variant === "child" ? "DONECHILD" :
    variant === undefined ? (repaired ? "LIVEDONE" : "FRESHDONE") :
    `PD${closeVariants.findIndex(([name]) => name === variant) + 1}`;
  const repo = `acme/${project.toLowerCase()}`;
  const person = harnessSignIn === "oidc" ? verifiedPersonOf("alice").email : "alice";
  const pull = 31;
  const repositoryId = hashedId(repo);
  const repairPull = 32;
  const repairHead = "f".repeat(40);
  const repair = "9".repeat(40);
  const head = "a".repeat(40);
  const merge = "b".repeat(40);
  const previous = "c".repeat(40);
  const current = "d".repeat(40);
  const other = "e".repeat(40);
  const checks = ["c-deploy-step", "c-real-live"];
  await createProject({ key: project, name: "Personal Done after delivery" });
  await putProjectDefaultRepository(project, repo);
  const { key } = await createIssue({
    project,
    title: "Ship the deployed changes",
    spec: "The deployed program answers the agreed checks.",
  });
  await patchIssue(key, { labels: ["legion"], status: "in_progress" });
  const deployedMerges = repaired ? [merge, repair] : [merge];
  const pullFixture = (number: number, tip: string, landed: string): ProtectedPull => {
    const mergedAt = new Date().toISOString();
    return {
      head_sha: tip,
      head_ref: number === pull ? "ship" : "repair",
      state: "closed",
      merged: true,
      merge_commit_sha: landed,
      merged_at: mergedAt,
      updated_at: mergedAt,
      title: `${key} ${number === pull ? "ship the changes" : "repair the deployed check"}`,
    };
  };
  const original = pullFixture(pull, head, merge);
  await seedFakeGithub({
    [repo]: {
      branch_commits: { main: [...deployedMerges, previous, current] },
      commit_pulls: { [head]: [pull], [merge]: [pull] },
      contents: "read",
      database_id: repositoryId,
      installation_id: repositoryId,
      pull_requests: "read",
      pulls: { [pull]: original },
    },
  });
  await sql(`INSERT INTO merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
             VALUES ('${repo}', 'main', '${current}', '{}', now())`);
  async function recordProtectedMerge(number: number, merged: ProtectedPull) {
    const { head_sha: tip, head_ref: branch, title, merge_commit_sha: landed, merged_at: mergedAt } = merged;
    const pullId = pullRequestIdOf(repositoryId, number);
    if (personalDoneProof) {
      const [owner, name] = repo.split("/");
      const repository = {
        id: repositoryId, full_name: repo, default_branch: "main", private: false, name,
        owner: { login: owner },
      };
      await waitForListener();
      const delivered = await postSigned(githubDelivery("pull_request", "recorded/pull_request-closed.json", {
        action: "closed",
        installation: { id: repositoryId },
        repository,
        number,
        pull_request: {
          id: pullId, number, state: "closed", merged: true, title,
          head: { sha: tip, ref: branch, repo: repository },
          base: { sha: landed, ref: "main", repo: repository },
          merge_commit_sha: landed, merged_at: mergedAt, updated_at: mergedAt,
        },
      }));
      expect(delivered.status, "the listener accepts the protected pull's merge event").toBe(200);
      await expect.poll(
        () => sql(`SELECT issue_key, base_ref, state, merge_commit_sha FROM pull_request_heads
                   WHERE repo = '${repo}' AND number = ${number} AND attribution_complete`),
        { message: "Dispatch recognizes this issue's pull request merged into its protected branch" },
      ).toBe(`${key}|main|merged|${landed}`);
    } else {
      await sql(`INSERT INTO pull_request_heads
         (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
          merge_commit_sha, merged_at, attribution_complete, verified_head_repository,
          verified_repository_head_sha, verified_repository_event_at, pull_repository_id,
          pull_request_id, verified_repository_pull_repository_id, verified_repository_pull_request_id)
       VALUES ('${repo}', ${number}, '${tip}', '${branch}', 'main', 'merged', ${sqlLiteral(key)}, now(),
               now(), '${landed}', now(), true, '${repo}', '${tip}', now(),
               ${repositoryId}, ${pullId}, ${repositoryId}, ${pullId})`);
    }
  }
  await recordProtectedMerge(pull, original);
  const covered = [merge, previous, current, ...(repaired ? [repair] : []),
    ...(variant === "racing-deploy" ? [other] : [])];
  await sql(`INSERT INTO commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
     VALUES ${covered.flatMap((commit) => deployedMerges
       .filter((landed) => commit !== landed)
       .map((landed) => `('${repo}', '${commit}', '${landed}', ${
         commit !== other && (commit !== current || variant !== "merge") &&
           (commit !== merge || landed !== repair)
       }, now())`)).join(",\n")}
     ON CONFLICT (repo, commit_sha, merge_sha) DO UPDATE
     SET holds = excluded.holds, checked_at = excluded.checked_at`);
  if (variant === "unreadable") {
    await sql(`DELETE FROM commit_holds WHERE repo = '${repo}' AND commit_sha = '${current}'`);
  }
  const content = checks
    .map(
      (id) =>
        `:::check{#${id} when="after_merge" subject="production" program="dispatch" surface="api" run="Read ${id} on the deployed build."}\n` +
        `The deployed build answers ${id}.\n:::\n`
    )
    .join("\n") + (variant === "required"
      ? '\n:::check{#c-approval when="before_merge" surface="api" run="Read approval."}\nThe work is approved.\n:::\n'
      : "");
  await setGatedSteps(project, ["criteria"]);
  const { artifact } = await createIssueArtifact(key, { content, name: "verification.md" });
  await reviewArtifact(artifact.id, { state: "approved" }, { login: "alice" });

  const deploy = { repo, program: "dispatch" };
  const oldResults: string[] = [];
  let failure: string | undefined;
  const resultAt = async (
    check: string, commit: string, verdict: "pass" | "fail", process?: DispatchProcess
  ) => {
    const { result } = await recordCheckResult(key, {
      check,
      commit,
      verdict,
      surface: "api",
      run: `Read ${check} on the deployed build.`,
      observed: verdict === "pass" ? "The deployed build answered." : "The deployed build did not answer.",
      negative_control: "Withhold the expected answer.",
    }, { ...asker, process });
    return result.id;
  };
  if ((repaired && daemon !== undefined) || variant === "defect") {
    await recordDeploy({ ...deploy, commit: merge });
    failure = await resultAt("c-real-live", merge, "fail");
    oldResults.push(failure);
  }
  if (repaired) {
    const change = pullFixture(repairPull, repairHead, repair);
    await patchFakeGithubRepo(repo, {
      pulls: { [pull]: original, [repairPull]: change },
      commit_pulls: { [head]: [pull], [merge]: [pull], [repairHead]: [repairPull], [repair]: [repairPull] },
    });
    await recordProtectedMerge(repairPull, change);
  }
  const fixture = { key, project, repo, failure, repair };
  if (variant === undefined && daemon !== undefined) {
    await test.step("prepare and stop the first daemon", () =>
      runPersonalDoneDaemon(daemon, "prepare", fixture)
    );
  }
  if (variant === "defect" && daemon !== undefined) {
    await runPersonalDoneDaemon(daemon, "defect", fixture);
  }
  if (variant === "missing") {
    await recordDeploy({ ...deploy, commit: merge });
    await resultAt("c-real-live", merge, "pass");
  }
  if (variant !== "first") {
    const preceding = variant === "too-old" ? merge : repaired ? repair : previous;
    await recordDeploy({ ...deploy, commit: preceding });
    for (const check of checks) {
      const liveCheck = check === "c-real-live";
      if ((liveCheck && (variant === "missing" || variant === "never")) ||
          (!liveCheck && variant === "mixed")) continue;
      if (liveCheck && variant === "failed-previous") {
        await resultAt(check, preceding, "fail");
        continue;
      }
      const result = await resultAt(check, preceding, "pass");
      oldResults.push(result);
      if (!liveCheck) continue;
      if (variant === "retracted") {
        await retractCheckResult(result, { reason: "The test ran against different work." }, asker);
      } else if (variant === "superseded") {
        await resultAt(check, preceding, "fail");
      } else if (variant === "unrelated") {
        await sql(`UPDATE check_results SET commit_repo = 'acme/unrelated' WHERE id = ${sqlLiteral(result)}`);
      }
    }
    if (variant === "too-old") await recordDeploy({ ...deploy, commit: previous });
  }
  const standings = (read: Result<"/api/v1/issues/{key}/results", "get">) =>
    checks.map((id) => read.checks?.find((check) => check.block_id === id)?.pass_stands);
  if (variant === undefined) {
    expect(standings(await getIssueResults(key))).toMatchObject(
      checks.map(() => ({ answer: "yes", deploy: { commit: repaired ? repair : previous } }))
    );
  }
  await recordDeploy({ ...deploy, commit: current });
  if (variant !== undefined) {
    if (variant === "definition") {
      await editArtifact(artifact.id, {
        ops: [{
          op: "replace",
          find: "The deployed build answers c-real-live.",
          with: "The deployed build reports the exact version for c-real-live.",
        }],
      }, asker);
      await reviewArtifact(artifact.id, { state: "approved" }, { login: "alice" });
    }
    const child = variant === "child"
      ? (await createIssue({ project, title: "A child remains open" })).key : undefined;
    if (child) await patchIssue(child, { parent: key });
    if (variant === "mixed") await resultAt("c-deploy-step", current, "pass");
    if (variant === "failure") await resultAt("c-real-live", current, "fail");
    if (variant === "unreadable") await patchFakeGithubRepo(repo, { installation_missing: true });
    const bob = variant === "private";
    if (bob) {
      await sql(`UPDATE projects SET owner = 'alice@example.com', visibility = 'private'
                 WHERE key = '${project}'`);
    }
    const context = await signInForPersonalDone(browser, bob ? "bob" : "alice");
    try {
      const history = await getIssueEvents(key, {}, { process: "a" });
      const initialResults = await getIssueResults(key, { process: "a" });
      if (variant === "agent") {
        await tryPersonalDoneAsAgent(key, project, person, async () => {
          expect(await getIssueEvents(key, {}, { process: "a" })).toEqual(history);
          expect(await getIssueResults(key, { process: "a" })).toEqual(initialResults);
          for (const check of checks) await resultAt(check, current, "pass");
        });
        const closed = await context.request.get(`/api/v2/issues/${key}/close`);
        expect(closed.status()).toBe(200);
        expect(await closed.json()).toMatchObject({ state: "closed", disposition: "ordinary" });
        return;
      }
      if (variant === "cancel") {
        const path = `/api/v2/issues/${key}/close`;
        const beforeClose = await context.request.get(path);
        expect(beforeClose.status()).toBe(200);
        const { revision } = await beforeClose.json();
        const reason = "The work is no longer required.";
        const requestId = crypto.randomUUID();
        const answer = await context.request.post(path, {
          headers: { Origin: new URL(baseUrl).origin },
          data: { request_id: requestId, expected_revision: revision, reason },
        });
        expect(answer.status()).toBe(200);
        expect(await (await context.request.get(path)).json()).toMatchObject({
          state: "closed", disposition: "cancelled", close_request_id: requestId,
          request: { request_id: requestId, reason },
        });
        const events = await getIssueEvents(key, {}, { process: "a" });
        expect(events.filter(({ type }) => type === "issue.closed")).toMatchObject([
          { payload: { close: { disposition: "cancelled", reason, request_id: requestId } } },
        ]);
        expect(await getIssueResults(key, { process: "a" })).toEqual(initialResults);
        return;
      }
      if (variant === "verified") {
        const path = `/api/v2/issues/${key}/close`;
        for (const check of [undefined, ...checks]) {
          if (check) await resultAt(check, current, "pass");
          const base = await context.request.get(path);
          expect(base.status()).toBe(200);
          const { revision, blockers } = await base.json();
          const owed = check === undefined ? checks : check === checks[0] ? checks.slice(1) : [];
          expect(blockers).toEqual(owed.length === 0 ? [] : [
            expect.objectContaining({ rule: "CLOSE_CHECK_PENDING", keys: expect.arrayContaining(owed), count: owed.length }),
          ]);
          const response = await context.request.post(path, {
            headers: { Origin: new URL(baseUrl).origin },
            data: { request_id: crypto.randomUUID(), expected_revision: revision },
          });
          expect(response.status()).toBe(check === "c-real-live" ? 200 : 409);
          if (check !== "c-real-live") expect(await response.text()).toContain("CLOSE_CHECK_PENDING");
        }
        expect(await (await context.request.get(path)).json()).toMatchObject({ disposition: "verified" });
        return;
      }
      if (bob) {
        const page = await context.newPage();
        const deniedPage = page.waitForResponse((response) =>
          response.request().method() === "GET" &&
          /^\/api\/v[12]\/issues\/[^/]+$/.test(new URL(response.url()).pathname) &&
          new URL(response.url()).pathname.endsWith(`/${key}`)
        );
        await page.goto(`/issues/${key}`);
        for (const version of [1, 2]) {
          const path = `/api/v${version}/issues/${key}`;
          const refused = await page.evaluate(async (issue) => {
            const response = await fetch(issue, {
              method: "PATCH",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ status: "done" }),
            });
            return { status: response.status, body: await response.text() };
          }, path);
          expect(refused.status, `the unauthorized browser's v${version} status PATCH`).toBe(404);
          expect(refused.body).toContain("ISSUE_NOT_FOUND");
        }
        expect((await deniedPage).status()).toBe(404);
        await expect(page.getByRole("button", { name: "Close issue", exact: true })).toHaveCount(0);
        expect((await getIssue(key, { process: "a" })).status).toBe("in_progress");
        expect(await getIssueEvents(key, {}, { process: "a" })).toEqual(history);
        expect(await getIssueResults(key, { process: "a" })).toEqual(initialResults);
        const alice = await signInForPersonalDone(browser, "alice");
        try {
          const minted = await alice.request.post("/api/v2/me/agent-tokens", {
            headers: { Origin: new URL(baseUrl).origin },
            data: { name: "Personal Done read-only control", scopes: ["person", "read"], projects: [project] },
          });
          expect(minted.status()).toBe(201);
          const { token } = await minted.json();
          const authorization = { Authorization: `Bearer ${token}`, ...pinnedTo("a") };
          for (const version of [1, 2]) {
            const url = new URL(`/api/v${version}/issues/${key}`, baseUrl);
            expect((await fetch(url, { headers: authorization })).status).toBe(200);
            const refusal = await fetch(url, {
              method: "PATCH",
              headers: { ...authorization, "Content-Type": "application/json" },
              body: JSON.stringify({ status: "done" }),
            });
            expect(refusal.status, `a v${version} read-only token can see the issue but cannot close it`).toBe(403);
            expect(await refusal.json()).toMatchObject({ code: "READ_ONLY_TOKEN" });
          }
          await dashboardClose(await alice.newPage(), key, 200);
          expect(await getIssueResults(key, { process: "a" })).toEqual(initialResults);
        } finally {
          await alice.close();
        }
        return;
      }
      if (variant === "v2") {
        const issue = `/api/v2/issues/${key}`;
        const response = await context.request.patch(issue, {
          headers: { Origin: new URL(baseUrl).origin },
          data: { status: "done" },
        });
        expect(response.status(), "the signed-in person's version 2 status PATCH").toBe(200);
        const closed = await context.request.get(`${issue}/close`);
        expect(closed.status()).toBe(200);
        expect(await closed.json()).toMatchObject({ state: "closed", disposition: "ordinary", close_request_id: null });
        expect(await getIssueResults(key, { process: "a" })).toEqual(initialResults);
        return;
      }
      const page = await context.newPage();
      const racing = variant === "racing-failure" || variant === "racing-deploy";
      if (racing) {
        expect(standings(initialResults)).toEqual(checks.map(() => expect.objectContaining({
          answer: "unknown", reason: "no_result_from_deploy", deploy: expect.objectContaining({ commit: current }),
        })));
      }
      if (child) {
        await dashboardCloseWithOpenChild(page, key, child);
      } else {
        const close = () => dashboardClose(page, key, wantedStatus);
        const response = racing ? await closeBehindPersonalDoneWrite(key, repo, variant, close, async () => {
          if (variant === "racing-failure") {
            await resultAt("c-real-live", current, "fail", "b");
          } else {
            await recordDeploy({ ...deploy, commit: other }, { process: "b" });
          }
        }) : await close();
        if (wantedStatus !== 200) {
          const code = variant === "defect" ? "CLOSE_DEFECT_OPEN" :
            variant === "unreadable" ? "ISSUE_CHECKS_UNREADABLE" : "ISSUE_CHECKS_NOT_PASSING";
          const reason = variant === "defect" ? failure ?? "still need tasks" :
            variant === "required" ? "c-approval" :
            variant === "failure" || variant === "racing-failure" ? "c-real-live (no, fail)" :
            variant === "merge" || variant === "racing-deploy" ? "deploy_not_merged" :
            variant === "unreadable" ? "read_failed" : "no_result_from_deploy";
          const refusal = await response.json();
          expect(refusal).toMatchObject({ code, error: expect.stringContaining(reason) });
          const pending = page.getByTestId("pending-writes");
          await expect(pending).toContainText(`Not saved: ${key} set to done`);
          await expect(pending).toContainText(reason);
        }
      }
      if (child || variant === "defect") {
        const closed = await context.request.get(`/api/v2/issues/${key}/close`);
        expect(closed.status()).toBe(200);
        const blocker = child ? { rule: "CLOSE_CHILD_OPEN", keys: [child] } :
          { rule: "CLOSE_DEFECT_OPEN", keys: [failure] };
        expect(await closed.json()).toMatchObject({
          state: "open", disposition: null, blockers: expect.arrayContaining([expect.objectContaining(blocker)]),
        });
      }
      expect((await getIssue(key, { process: "a" })).status).toBe(wantedStatus === 200 ? "done" : "in_progress");
      const after = await getIssueEvents(key, {}, { process: "a" });
      if (wantedStatus !== 200) {
        expect(after.filter(({ type }) => type === "issue.closed")).toEqual(
          history.filter(({ type }) => type === "issue.closed")
        );
      }
      const finalResults = await getIssueResults(key, { process: "a" });
      if (racing) {
        expect(standings(finalResults)[1]).toMatchObject(variant === "racing-failure"
          ? { answer: "no", reason: "fail", deploy: { commit: current } }
          : { answer: "unknown", reason: "deploy_not_merged", deploy: { commit: other } });
      } else {
        expect(finalResults).toEqual(initialResults);
      }
    } finally {
      await context.close();
    }
    return;
  }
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
  expect(delivered).toBe([
    `${repo}|${pull}|merged|${merge}`,
    ...(repaired ? [`${repo}|${repairPull}|merged|${repair}`] : []),
  ].join("\n"));
  const deployQuery = `SELECT commit_sha FROM deploys WHERE repo = '${repo}' AND program = 'dispatch'
                       ORDER BY deployed_at, id`;
  const deployments = (failure === undefined ? [previous, current] : [merge, repair, current]).join("\n");
  expect(await sql(deployQuery)).toBe(deployments);
  const alice = await signInForPersonalDone(browser, "alice");
  try {
    const closePath = `/api/v2/issues/${key}/close`;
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
        headers: { Origin: new URL(baseUrl).origin },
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

    await test.step("signed-in person clicks Close issue", async () => {
      await dashboardClose(await alice.newPage(), key, 200);
    });

    if (daemon !== undefined) {
      await test.step("restart the daemon and replay the committed close and recorded defects", () =>
        runPersonalDoneDaemon(daemon, "replay", fixture)
      );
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
    expect(await sql(`select payload #>> '{close,production_results_pending}'
                      from events where issue_key = ${sqlLiteral(key)} and type = 'issue.closed'`)).toBe("true");
    expect(
      newEvents.filter(
        ({ type }) =>
          type === "issue.updated" || type === "result.recorded" || type === "pull_request.finalized"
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
  test(`a person's Close records ordinary Done between production results ${history}`, ({ browser }) =>
    exercisePersonalDone(browser, repaired)
  );
}

if (personalDoneProof) {
  for (const [variant, title, status] of closeVariants) {
    test(`Personal Done: ${title}`, ({ browser }) => exercisePersonalDone(browser, false, variant, status));
  }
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
