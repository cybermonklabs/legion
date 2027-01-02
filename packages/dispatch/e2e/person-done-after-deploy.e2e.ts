/** @stack real a signed-in person's dashboard Close records ordinary Done while both production results of a new deployment are missing, against real Dispatch, its fake GitHub and a restarted Legion daemon */
import { execFile } from "node:child_process";
import { createHash, createHmac, randomUUID } from "node:crypto";
import { isAbsolute } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import type { Actor } from "@legion/contracts";
import type { Result } from "../web/src/api/paths";
import {
  baseUrl,
  createIssue,
  createIssueArtifact,
  createProject,
  dashboardOrigin,
  editArtifact,
  getIssue,
  getIssueEvents,
  getIssueResults,
  patchIssue,
  putProjectDefaultRepository,
  recordCheckResult,
  recordDeploy,
  retractCheckResult,
  reviewArtifact,
  setGatedSteps,
} from "./api";
import { fakeBrokerToken, jwkThumbprint } from "./fake-broker-token";
import { seedFakeGithub } from "./fake-github-helpers";
import { harnessPorts } from "./harness-ports";
import { harnessSignIn } from "./harness-signin";
import { databaseAddress, withDatabase } from "./pg-url";
import { databaseUrl, openPsql, sql } from "./psql";
import { sqlLiteral } from "./seed";
import { type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";
import { verifiedPersonOf } from "./verified-identity";

const execFileAsync = promisify(execFile);
const seeder = { actor: { id: "e2e-seed", kind: "session" } as Actor, as: "agent" as const };
const production = ["c-deploy-step", "c-real-live"] as const;
const unrelated = "c-before";
const person = harnessSignIn === "oidc" ? verifiedPersonOf("alice").email : "alice";

type IssueResults = Result<"/api/v1/issues/{key}/results", "get">;
type Verdict = "pass" | "fail";
type Standing = { answer?: string; reason?: string; deploy?: { commit?: string } | null };

const shaOf = (label: string) => createHash("sha1").update(label).digest("hex");

interface Copy {
  name: string;
  project: string;
  key: string;
  pull: number;
  head: string;
  merge: string;
  program: string;
  build: (n: number) => string;
  stray: string;
  lone: string;
  verification: string;
  before: string;
  results: string[];
}

interface Stage {
  repo: string;
  copies: Map<string, Copy>;
}

async function stageProjects(
  groups: Record<string, readonly string[]>,
  repo: string,
  databaseId: number,
  firstPull: number
): Promise<Stage> {
  const copies = new Map<string, Copy>();
  for (const [project, names] of Object.entries(groups)) {
    await createProject({ key: project, name: `Person done after deploy ${project}` });
    await putProjectDefaultRepository(project, repo);
    await setGatedSteps(project, ["criteria"]);
    for (const name of names) {
      const at = (role: string) => shaOf(`${project}/${name}/${role}`);
      copies.set(name, {
        name,
        project,
        key: "",
        pull: firstPull + copies.size,
        head: at("head"),
        merge: at("merge"),
        program: `p-${name}`,
        build: (n) => at(`build-${n}`),
        stray: at("stray"),
        lone: at("lone"),
        verification: "",
        before: "",
        results: [],
      });
    }
  }
  const all = [...copies.values()];
  const main = all.flatMap((copy) => [
    copy.merge,
    copy.build(0),
    copy.build(1),
    copy.build(2),
    copy.build(3),
    copy.stray,
    copy.lone,
  ]);
  await seedFakeGithub({
    [repo]: {
      branch_commits: { main },
      commit_pulls: Object.fromEntries(all.map((copy) => [copy.head, [copy.pull]])),
      contents: "read",
      database_id: databaseId,
      installation_id: databaseId,
      pull_requests: "read",
      pulls: Object.fromEntries(
        all.map((copy) => [
          copy.pull,
          {
            head_sha: copy.head,
            state: "closed",
            merged: true,
            merge_commit_sha: copy.merge,
            merged_at: new Date().toISOString(),
            title: `Deliver ${copy.name}`,
          },
        ])
      ),
    },
  });
  await sql(
    `INSERT INTO merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
     VALUES ('${repo}', 'main', '${main[main.length - 1]}', '{}', now())`
  );
  for (const copy of all) {
    const { key } = await createIssue({
      project: copy.project,
      title: `Deliver ${copy.name}`,
      force: true,
      spec: "The deployed program answers the agreed checks.",
    });
    copy.key = key;
    await patchIssue(key, { labels: ["legion"], status: "in_progress" });
    const holds = [0, 1, 2, 3]
      .map((n) => `('${repo}', '${copy.build(n)}', '${copy.merge}', true, now())`)
      .join(", ");
    await sql(
      `INSERT INTO pull_request_heads
         (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
          merge_commit_sha, merged_at, attribution_complete, verified_head_repository,
          verified_repository_head_sha, verified_repository_event_at, pull_repository_id,
          pull_request_id, verified_repository_pull_repository_id, verified_repository_pull_request_id)
       VALUES ('${repo}', ${copy.pull}, '${copy.head}', 'deliver-${copy.name}', 'main', 'merged',
               ${sqlLiteral(key)}, now(), now(), '${copy.merge}', now(), true, '${repo}', '${copy.head}',
               now(), ${databaseId}, ${100_000 + copy.pull}, ${databaseId}, ${100_000 + copy.pull})`,
      `INSERT INTO commit_holds (repo, commit_sha, merge_sha, holds, checked_at) VALUES ${holds}`
    );
    const content =
      production
        .map(
          (id) =>
            `:::check{#${id} when="after_merge" subject="production" program="${copy.program}" surface="api" run="Read ${id} on the deployed build."}\n` +
            `The deployed build answers ${id}.\n:::\n`
        )
        .join("\n") +
      `\n:::check{#${unrelated} when="before_merge" surface="api" run="Read the merged head."}\nThe merged head passed.\n:::\n`;
    const { artifact } = await createIssueArtifact(key, { content, name: "verification.md" });
    await reviewArtifact(artifact.id, { state: "approved" }, { login: "alice" });
    copy.verification = artifact.id;
    copy.before = await record(copy, unrelated, "pass", copy.head);
  }
  return { repo, copies };
}

function copyOf(stage: Stage, name: string): Copy {
  const copy = stage.copies.get(name);
  if (copy === undefined) throw new Error(`no copy ${name}`);
  return copy;
}

async function deploy(stage: Stage, copy: Copy, commit: string): Promise<void> {
  await recordDeploy({ repo: stage.repo, program: copy.program, commit });
}

async function record(
  copy: Copy,
  check: string,
  verdict: Verdict,
  commit: string
): Promise<string> {
  const { result } = await recordCheckResult(
    copy.key,
    {
      check,
      commit,
      verdict,
      surface: "api",
      run: `Read ${check} on the deployed build.`,
      observed: verdict === "pass" ? "The build answered the check." : "The build did not answer.",
      negative_control: "A build that does not answer the check fails.",
    },
    seeder
  );
  copy.results.push(result.id);
  return result.id;
}

async function standings(copy: Copy): Promise<Record<string, Standing | undefined>> {
  const read = await getIssueResults(copy.key);
  return Object.fromEntries(
    [...production, unrelated].map((id) => [
      id,
      read.checks?.find((check) => check.block_id === id)?.pass_stands as Standing | undefined,
    ])
  );
}

async function pending(
  stage: Stage,
  copy: Copy,
  earlier = copy.build(1),
  current = copy.build(2)
): Promise<Record<string, string>> {
  await deploy(stage, copy, earlier);
  const passes: Record<string, string> = {};
  for (const check of production) passes[check] = await record(copy, check, "pass", earlier);
  await deploy(stage, copy, current);
  return passes;
}

async function holdDeployLock(stage: Stage, copy: Copy) {
  const session = openPsql(databaseUrl(), "person-done-after-deploy-hold");
  const key = sqlLiteral(`deploy:${stage.repo}:${copy.program}`);
  await session.query("BEGIN", `SELECT pg_advisory_xact_lock(hashtextextended(${key}, 0))`);
  const pid = Number(await session.query("SELECT pg_backend_pid()"));
  return {
    waiters: async () =>
      Number(
        await sql(
          `SELECT count(*) FROM pg_locks WHERE NOT granted AND ${pid} = ANY(pg_blocking_pids(pid))`
        )
      ),
    release: async () => {
      await session.query("COMMIT");
      session.close();
    },
  };
}

async function failGithubCompares(repo: string, commit: string, merge: string): Promise<void> {
  const answer = await fetch(
    `http://127.0.0.1:${harnessPorts().fakeGithub.port}/__fixture/faults`,
    {
      body: JSON.stringify(
        [`${commit}...${merge}`, `${merge}...${commit}`].map((range) => ({
          count: 1_000,
          key: `${repo}:${range}`,
          route: "compare",
          status: 404,
          body: { message: "Not Found" },
        }))
      ),
      headers: { "Content-Type": "application/json" },
      method: "PUT",
    }
  );
  expect(answer.ok).toBe(true);
}

async function requireWaiting(copy: Copy, current = copy.build(2)): Promise<void> {
  const now = await standings(copy);
  for (const check of production) {
    expect(now[check], `${copy.name} ${check} waits on the new deployment`).toMatchObject({
      answer: "unknown",
      reason: "no_result_from_deploy",
      deploy: { commit: current },
    });
  }
  expect(now[unrelated], `${copy.name} ${unrelated}`).toMatchObject({ answer: "yes" });
}

async function closeOnDashboard(page: Page, copy: Copy): Promise<{ status: number; body: string }> {
  await page.goto(`/issues/${copy.key}`);
  const [sent] = await Promise.all([
    page.waitForResponse((response) => {
      const { pathname } = new URL(response.url());
      const method = response.request().method();
      return (
        (method === "PATCH" && pathname === `/api/v1/issues/${copy.key}`) ||
        (method === "POST" && pathname === `/api/v1/issues/${copy.key}/status-change`)
      );
    }),
    page.getByRole("button", { name: "Close issue", exact: true }).click(),
  ]);
  expect(sent.request().postDataJSON()).toMatchObject({ status: "done" });
  return { status: sent.status(), body: await sent.text() };
}

async function patchAsPerson(context: BrowserContext, copy: Copy) {
  const answer = await context.request.patch(`/api/v1/issues/${copy.key}`, {
    data: { status: "done" },
    headers: { Origin: dashboardOrigin },
  });
  const body = await answer.text();
  return { status: answer.status(), body };
}

async function requireStillOpen(copy: Copy, closes = 0): Promise<void> {
  expect((await getIssue(copy.key)).status, `${copy.name} stays open`).toBe("in_progress");
  const closed = (await getIssueEvents(copy.key)).filter(({ type }) => type === "issue.closed");
  expect(closed, `${copy.name} holds no new close`).toHaveLength(closes);
}

async function requireRefusedClick(
  page: Page,
  copy: Copy,
  named: readonly string[],
  status?: number
): Promise<void> {
  const before = await getIssueEvents(copy.key);
  const answer = await closeOnDashboard(page, copy);
  if (status === undefined) {
    expect(
      answer.status,
      `the person's Close of ${copy.name} is refused: ${answer.body}`
    ).toBeGreaterThanOrEqual(400);
  } else {
    expect(answer.status, `the person's Close of ${copy.name} is refused: ${answer.body}`).toBe(
      status
    );
  }
  for (const text of named) {
    expect(answer.body, `the refusal of ${copy.name} names its reason`).toContain(text);
  }
  await requireStillOpen(copy);
  expect(await getIssueEvents(copy.key)).toEqual(before);
}

async function closeState(context: BrowserContext, copy: Copy) {
  const answer = await context.request.get(`/api/v2/issues/${copy.key}/close`);
  expect(answer.status()).toBe(200);
  return answer.json();
}

async function requestVerifiedClose(context: BrowserContext, copy: Copy, reason?: string) {
  const { revision } = await closeState(context, copy);
  const requestId = randomUUID();
  const answer = await context.request.post(`/api/v2/issues/${copy.key}/close`, {
    data: { expected_revision: revision, request_id: requestId, ...(reason ? { reason } : {}) },
    headers: { Origin: dashboardOrigin },
  });
  const body = await answer.text();
  return { requestId, status: answer.status(), body: JSON.parse(body) };
}

const proofCurve = { name: "ECDSA", namedCurve: "P-256" } as const;
const base64url = (bytes: ArrayBuffer | string) =>
  Buffer.from(typeof bytes === "string" ? bytes : new Uint8Array(bytes)).toString("base64url");

async function newProofKey() {
  const { privateKey, publicKey } = await crypto.subtle.generateKey(proofCurve, true, [
    "sign",
    "verify",
  ]);
  const { crv, kty, x, y } = await crypto.subtle.exportKey("jwk", publicKey);
  const publicJwk: JsonWebKey = { crv, kty, x, y };
  const proof = async (accessToken: string, method: string, url: string) => {
    const target = new URL(url);
    target.search = "";
    target.hash = "";
    const ath = base64url(
      await crypto.subtle.digest("SHA-256", new TextEncoder().encode(accessToken))
    );
    const header = { alg: "ES256", jwk: publicJwk, typ: "dpop+jwt" };
    const claims = {
      ath,
      htm: method.toUpperCase(),
      htu: target.href,
      iat: Math.floor(Date.now() / 1000),
      jti: randomUUID(),
    };
    const input = `${base64url(JSON.stringify(header))}.${base64url(JSON.stringify(claims))}`;
    const signature = await crypto.subtle.sign(
      { hash: "SHA-256", name: "ECDSA" },
      privateKey,
      new TextEncoder().encode(input)
    );
    return `${input}.${base64url(signature)}`;
  };
  return { publicJwk, proof };
}

async function brokerCaller(claims: {
  session: string;
  person?: string;
  service?: string;
  project_scope: "named" | "person";
  projects: string[];
  scope: string;
}) {
  const signer = await newProofKey();
  const token = fakeBrokerToken({
    active: true,
    client_id: "dispatch-token-exchange",
    exp: Math.floor(Date.now() / 1000) + 300,
    jkt: await jwkThumbprint(signer.publicJwk),
    valid_for: 8,
    ...claims,
  });
  return async (method: string, path: string, body?: object) => {
    const url = new URL(path, baseUrl).href;
    const answer = await fetch(url, {
      method,
      body: body === undefined ? undefined : JSON.stringify(body),
      headers: {
        Authorization: `DPoP ${token}`,
        DPoP: await signer.proof(token, method, url),
        ...(body === undefined ? {} : { "Content-Type": "application/json" }),
      },
    });
    return { status: answer.status, body: await answer.text() };
  };
}

async function personAgent(project: string) {
  const session = randomUUID();
  const send = await brokerCaller({
    person,
    project_scope: "person",
    projects: [project],
    scope: "person",
    session,
  });
  return { session, send };
}

async function planOpenTask(copy: Copy): Promise<void> {
  const session = `legion-daemon:${copy.project}`;
  const send = await brokerCaller({
    project_scope: "named",
    projects: [copy.project],
    scope: "legion-status",
    person,
    session,
  });
  const planned = await send("PUT", `/api/v2/issues/${copy.key}/plans/${randomUUID()}`, {
    actor: { id: session, kind: "session" },
    generation: 1,
    group: "owner",
    source: "default",
    tasks: [
      {
        agent: "implementer",
        id: "work",
        merges: true,
        needs: [],
        role: "implementer",
        type: "implementation",
      },
    ],
  });
  expect(planned.status, planned.body).toBe(200);
  const plan = JSON.parse(planned.body) as { id: string; version?: number | null };
  const read = await send("GET", `/api/v2/issues/${copy.key}/workflow`);
  expect(read.status, read.body).toBe(200);
  const { tasks } = JSON.parse(read.body) as { tasks: { id: string; key: string }[] };
  const task = tasks.find((t) => t.id === "work");
  expect(task, `the workflow of ${copy.name} holds its planned task: ${read.body}`).toBeDefined();
  const attempt = sqlLiteral(randomUUID());
  const key = sqlLiteral(copy.key);
  const slot = sqlLiteral(task?.key ?? "");
  const head = `FROM pull_request_heads WHERE issue_key = ${key} AND number = ${copy.pull}`;
  await sql(
    `INSERT INTO workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
      VALUES (${key}, ${attempt}, ${slot}, 'work', gen_random_uuid(), ${sqlLiteral(copy.project)}, ${sqlLiteral(plan.id)},
        ${plan.version ?? 0}, jsonb_build_object('id', 'work', 'role', 'implementer'))`,
    `INSERT INTO workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
      VALUES (${key}, ${attempt}, 1, ${attempt}::uuid::text, 'task', 0, 1, 'person-done-work', gen_random_uuid())`,
    `INSERT INTO workflow_run_reports
      (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, pull_repository_id, pull_request_id)
      SELECT gen_random_uuid(), issue_key, ${attempt}, 1, 'Delivered the work.', 'pass', head_sha, '{}',
        jsonb_build_object('repository', repo, 'number', number), pull_repository_id, pull_request_id ${head}`,
    `INSERT INTO workflow_task_pull_requests
      (repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
      SELECT repo, number, issue_key, ${slot}, head_ref, pull_repository_id, pull_request_id ${head}`,
    `UPDATE workflow_task_slots SET attempt = ${attempt} WHERE issue_key = ${key} AND task_key = ${slot}`
  );
  const seeded = await sql(
    `SELECT count(*) FROM workflow_task_pull_requests WHERE issue_key = ${key}`,
    `SELECT count(*) FROM workflow_task_slots WHERE issue_key = ${key} AND attempt = ${attempt}`
  );
  expect(seeded.replace(/\s+/g, " "), `the delivered task of ${copy.name} is stored`).toMatch(
    /1\D+1/
  );
}

async function runDaemon(
  stage: "prepare" | "replay",
  fixture: {
    project: string;
    repo: string;
    copies: { key: string; pull: number; failure?: string }[];
  }
): Promise<string> {
  const binary = process.env.PERSONAL_DONE_DAEMON_TEST_BIN;
  const server = process.env.DISPATCH_E2E_SERVER_BIN;
  const shared = process.env.DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY;
  const dispatch = databaseUrl();
  if (
    binary === undefined ||
    !isAbsolute(binary) ||
    server === undefined ||
    !isAbsolute(server) ||
    shared === undefined ||
    shared === "" ||
    process.env.PLAYWRIGHT_BASE_URL ||
    !("path" in databaseAddress(dispatch))
  ) {
    throw new Error(
      "this spec needs harness-owned PostgreSQL, the daemon test binary (PERSONAL_DONE_DAEMON_TEST_BIN), " +
        "the Dispatch binary and DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY"
    );
  }
  const signing = createHmac("sha256", shared).update("dispatch dev sign-in").digest("base64url");
  const daemon = withDatabase(dispatch, "person_done_after_deploy");
  if (stage === "prepare") await sql("CREATE DATABASE person_done_after_deploy");
  const ran = await execFileAsync(
    binary,
    ["-test.v", "-test.run=^TestPersonDoneAfterDeployDaemon$", "-test.timeout=50s"],
    {
      env: {
        ...process.env,
        PERSONAL_DONE_STAGE: stage,
        PERSONAL_DONE_DISPATCH_DB: dispatch,
        PERSONAL_DONE_DAEMON_DB: daemon,
        PERSONAL_DONE_DISPATCH_BIN: server,
        PERSONAL_DONE_GITHUB_PORT: String(harnessPorts().fakeGithub.port),
        PERSONAL_DONE_ROOT: fileURLToPath(new URL("../../..", import.meta.url)),
        PERSON_DONE_SIGNING_KEY: signing,
        PERSON_DONE_FIXTURE: JSON.stringify({
          ...fixture,
          title: "Deliver",
          checks: production,
        }),
      },
      maxBuffer: 64 * 1024 * 1024,
      timeout: 55_000,
    }
  ).catch((error: { stdout?: string; stderr?: string }) => ({
    stdout: error.stdout ?? "",
    stderr: error.stderr ?? "",
  }));
  const failed = ran.stdout
    .split("\n")
    .filter(
      (line) =>
        /person_done_after_deploy_daemon_test\.go:\d+: /.test(line) &&
        !/answered \/healthz|prepared the repair|took each replay/.test(line)
    )
    .map((line) => line.trim())
    .join(" | ");
  expect(ran.stdout, `the daemon's ${stage} stage: ${failed || ran.stderr.slice(-2000)}`).toMatch(
    /^--- PASS: TestPersonDoneAfterDeployDaemon\b/m
  );
  return ran.stdout;
}

// SLOW(>=2s): two delivered copies, an agent, a verified close, two dashboard closes and two daemon boots with replays.
test("a person's dashboard Close records one ordinary Done on both copies while the new deployment's production results are missing, and a restarted daemon keeps it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const project = "PDONE";
  const stage = await stageProjects(
    { [project]: ["history", "fresh", "eligible"] },
    "acme/person-done-story",
    5101,
    41
  );
  const history = copyOf(stage, "history");
  const fresh = copyOf(stage, "fresh");
  const eligible = copyOf(stage, "eligible");

  await deploy(stage, history, history.merge);
  const failure = await record(history, "c-real-live", "fail", history.merge);
  for (const copy of [history, fresh]) await pending(stage, copy);
  await pending(stage, eligible);
  for (const check of production) await record(eligible, check, "pass", eligible.build(2));

  const agent = await personAgent(project);
  await test.step("the agent session acts for the person and may close an eligible issue", async () => {
    const me = await agent.send("GET", "/api/v2/me");
    expect(me.status).toBe(200);
    expect(JSON.parse(me.body)).toMatchObject({
      person,
      session: agent.session,
      project_scope: "person",
    });
    const closed = await agent.send("PATCH", `/api/v1/issues/${eligible.key}`, { status: "done" });
    expect(closed.status, closed.body).toBe(200);
    const [mark] = (await getIssueEvents(eligible.key)).filter(
      ({ type }) => type === "issue.closed"
    );
    expect(mark?.payload).toMatchObject({ close: { disposition: "ordinary", request_id: null } });
    expect(mark?.actor).toMatchObject({ kind: "session", id: agent.session });
  });

  const fixture = {
    project,
    repo: stage.repo,
    copies: [
      { key: history.key, pull: history.pull, failure },
      { key: fresh.key, pull: fresh.pull },
    ],
  };
  await test.step("record the history copy's repair and stop the first daemon", () =>
    runDaemon("prepare", fixture));

  const alice = await asUser(browser, "alice");
  try {
    const kept = new Map<string, IssueResults>();
    const lastBefore = new Map<string, number>();
    for (const copy of [history, fresh]) {
      await requireWaiting(copy);
      const read = await getIssueResults(copy.key);
      kept.set(copy.key, read);
      expect(
        read.checks?.flatMap((check) => check.results?.map((result) => result.id) ?? []).sort()
      ).toEqual([...copy.results].sort());
      const live = read.checks?.find((check) => check.block_id === "c-real-live");
      if (copy === history) {
        expect(live?.results?.find((result) => result.id === failure)).toMatchObject({
          verdict: "fail",
        });
      }
      const history_ = await getIssueEvents(copy.key);
      lastBefore.set(copy.key, Math.max(...history_.map((event) => event.seq)));

      const state = await closeState(alice, copy);
      await test.step(`the person's agent cannot close ${copy.name}`, async () => {
        const refused = await agent.send("PATCH", `/api/v1/issues/${copy.key}`, { status: "done" });
        expect(
          refused.status,
          `the agent's close of ${copy.name} is refused: ${refused.body}`
        ).toBe(409);
        expect(refused.body, `the agent's refusal of ${copy.name} names the checks`).toContain(
          "ISSUE_CHECKS_NOT_PASSING"
        );
        for (const check of production) {
          expect(refused.body).toContain(`${check} (unknown, no_result_from_deploy)`);
        }
        expect(await closeState(alice, copy)).toEqual(state);
        expect(await getIssueEvents(copy.key)).toEqual(history_);
        expect(await getIssueResults(copy.key)).toEqual(read);
      });
      await test.step(`verified close of ${copy.name} waits for both results`, async () => {
        const asked = await requestVerifiedClose(alice, copy);
        expect(asked.body).toMatchObject({ outcome: "refused", code: "CLOSE_CHECK_PENDING" });
        const after = await closeState(alice, copy);
        expect(after).toMatchObject({ state: "open", disposition: null });
        expect(after.blockers).toContainEqual(
          expect.objectContaining({
            rule: "CLOSE_CHECK_PENDING",
            keys: expect.arrayContaining([...production]),
          })
        );
        expect(await getIssueResults(copy.key)).toEqual(read);
      });
    }

    const page = await alice.newPage();
    for (const copy of [history, fresh]) {
      const answer = await closeOnDashboard(page, copy);
      expect(answer.status, `the person's Close of ${copy.name} closes it: ${answer.body}`).toBe(
        200
      );
      await expect(page.getByRole("button", { name: "Reopen" })).toBeVisible();
    }

    const readClose = async (copy: Copy) => {
      const state = await closeState(alice, copy);
      expect(state, `the close of ${copy.name} is one ordinary close`).toMatchObject({
        state: "closed",
        disposition: "ordinary",
        close_request_id: null,
      });
      expect((await getIssue(copy.key)).status).toBe("done");
      for (const [check, standing] of Object.entries(await standings(copy))) {
        if (check === unrelated) continue;
        expect(standing, `${copy.name} ${check} stays unknown on the new deployment`).toMatchObject(
          {
            answer: "unknown",
            reason: "no_result_from_deploy",
          }
        );
      }
      expect(await getIssueResults(copy.key)).toEqual(kept.get(copy.key));
      const newEvents = await getIssueEvents(copy.key, { after: lastBefore.get(copy.key) });
      const actor = { kind: "user", id: person, proven: true };
      expect(
        newEvents.filter(({ type }) => type === "issue.closed"),
        `${copy.name} holds one close by the signed-in person`
      ).toMatchObject([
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
        newEvents.filter(({ type }) =>
          ["result.recorded", "pull_request.finalized", "issue.cancelled"].includes(type)
        )
      ).toEqual([]);
      return state;
    };
    const closedStates = new Map<string, unknown>();
    for (const copy of [history, fresh]) closedStates.set(copy.key, await readClose(copy));

    await test.step("restart the daemon and replay the close, the failure and the repaired defect", () =>
      runDaemon("replay", fixture));
    for (const copy of [history, fresh]) {
      expect(await readClose(copy)).toEqual(closedStates.get(copy.key));
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): twenty-one delivered copies, a dashboard Close on each, two held commits and two verified closes.
test("a person's dashboard Close stays refused for each missing earlier pass, blocker, competing write and outsider, closes the mixed copy, and verified close and a reasoned cancellation keep their own records", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const stage = await stageProjects(
    {
      PDTRY: [
        "first",
        "withheld",
        "retracted",
        "superseded",
        "redefined",
        "otherwork",
        "never",
        "failedprev",
        "twoago",
        "mixed",
        "child",
        "defect",
        "failure",
        "unrelated",
        "unmerged",
        "unreadable",
        "racefail",
        "racedeploy",
        "stepwise",
        "cancel",
      ],
      PDPRIV: ["stranger"],
    },
    "acme/person-done-trials",
    5102,
    61
  );
  const at = (name: string) => copyOf(stage, name);

  const first = at("first");
  await deploy(stage, first, first.build(2));

  const withheld = at("withheld");
  await deploy(stage, withheld, withheld.build(1));
  await record(withheld, "c-deploy-step", "pass", withheld.build(1));
  await deploy(stage, withheld, withheld.build(2));

  const passes = new Map<string, Record<string, string>>();
  for (const name of [
    "retracted",
    "redefined",
    "otherwork",
    "child",
    "failure",
    "unrelated",
    "racefail",
    "racedeploy",
    "stepwise",
    "cancel",
    "stranger",
  ]) {
    passes.set(name, await pending(stage, at(name)));
  }
  const earlierLive = (name: string) => passes.get(name)?.["c-real-live"] ?? "";

  await retractCheckResult(
    earlierLive("retracted"),
    { reason: "The pass was read against the wrong installation." },
    seeder
  );
  const superseded = at("superseded");
  await deploy(stage, superseded, superseded.build(1));
  for (const check of production) await record(superseded, check, "pass", superseded.build(1));
  await record(superseded, "c-real-live", "fail", superseded.build(1));
  await deploy(stage, superseded, superseded.build(2));
  const redefined = at("redefined");
  await editArtifact(
    redefined.verification,
    {
      ops: [
        {
          op: "replace",
          find: "The deployed build answers c-real-live.",
          with: "The deployed build answers c-real-live with the version the workflow wrote.",
        },
      ],
    },
    seeder
  );
  await reviewArtifact(redefined.verification, { state: "approved" }, { login: "alice" });
  await sql(
    `UPDATE check_results SET commit_repo = NULL, commit_repository_id = 999999
     WHERE id = ${sqlLiteral(earlierLive("otherwork"))}`
  );

  const never = at("never");
  await deploy(stage, never, never.build(0));
  await record(never, "c-deploy-step", "pass", never.build(0));
  await deploy(stage, never, never.build(1));
  await record(never, "c-deploy-step", "pass", never.build(1));
  await deploy(stage, never, never.build(2));

  const failedprev = at("failedprev");
  await deploy(stage, failedprev, failedprev.build(1));
  await record(failedprev, "c-deploy-step", "pass", failedprev.build(1));
  await record(failedprev, "c-real-live", "fail", failedprev.build(1));
  await deploy(stage, failedprev, failedprev.build(2));

  const twoago = at("twoago");
  await deploy(stage, twoago, twoago.build(0));
  for (const check of production) await record(twoago, check, "pass", twoago.build(0));
  await deploy(stage, twoago, twoago.build(1));
  await record(twoago, "c-deploy-step", "pass", twoago.build(1));
  await deploy(stage, twoago, twoago.build(2));

  const mixed = at("mixed");
  await deploy(stage, mixed, mixed.build(1));
  await record(mixed, "c-real-live", "pass", mixed.build(1));
  await deploy(stage, mixed, mixed.build(2));
  await record(mixed, "c-deploy-step", "pass", mixed.build(2));

  const child = at("child");
  const { key: childKey } = await createIssue({
    project: child.project,
    title: "Outstanding child work",
    force: true,
    parent: child.key,
  });

  const defect = at("defect");
  await deploy(stage, defect, defect.merge);
  await record(defect, "c-real-live", "fail", defect.merge);
  await pending(stage, defect);
  await planOpenTask(defect);

  await record(at("failure"), "c-real-live", "fail", at("failure").build(2));
  await retractCheckResult(
    at("unrelated").before,
    { reason: "The head result named the wrong pull request." },
    seeder
  );

  const unmerged = at("unmerged");
  await deploy(stage, unmerged, unmerged.build(1));
  for (const check of production) await record(unmerged, check, "pass", unmerged.build(1));
  await deploy(stage, unmerged, unmerged.stray);

  const unreadable = at("unreadable");
  await failGithubCompares(stage.repo, unreadable.lone, unreadable.merge);
  await deploy(stage, unreadable, unreadable.build(1));
  for (const check of production) await record(unreadable, check, "pass", unreadable.build(1));
  await deploy(stage, unreadable, unreadable.lone);

  await sql(
    `UPDATE projects SET owner = ${sqlLiteral(person)}, visibility = 'private' WHERE key = 'PDPRIV'`
  );

  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const page = await alice.newPage();
    const waiting = "c-real-live (unknown, no_result_from_deploy)";
    const trials: [string, readonly string[], number | undefined][] = [
      ["first", ["c-deploy-step (unknown, no_result_from_deploy)", waiting], 409],
      ["withheld", [waiting], 409],
      ["retracted", [waiting], 409],
      ["superseded", [waiting], 409],
      ["redefined", [waiting], 409],
      ["otherwork", [waiting], 409],
      ["never", [waiting], 409],
      ["failedprev", [waiting], 409],
      ["twoago", [waiting], 409],
      ["child", [], 409],
      ["failure", ["c-real-live (no, fail)"], 409],
      ["unrelated", ["c-before (no, no_result)"], 409],
      ["unmerged", ["(unknown, deploy_not_merged)"], 409],
      ["unreadable", ["(unknown, read_failed)"], 503],
    ];
    for (const [name, named, status] of trials) {
      await test.step(`the person's Close of ${name} is refused`, () =>
        requireRefusedClick(page, at(name), named, status));
    }

    await test.step("an unresolved defect keeps the person's Close from closing", async () => {
      await requireWaiting(defect);
      const { blockers } = (await closeState(alice, defect)) as {
        blockers: { rule: string; keys: string[] }[];
      };
      expect(
        blockers.filter((blocker) => blocker.rule !== "CLOSE_DEFECT_OPEN"),
        `besides the open defect, ${defect.name} waits only on the new deployment's production results`
      ).toEqual([
        expect.objectContaining({ rule: "CLOSE_CHECK_PENDING", keys: [...production].sort() }),
      ]);
      const open = blockers.filter((blocker) => blocker.rule === "CLOSE_DEFECT_OPEN");
      expect(open, `the open defect of ${defect.name} is its one other blocker`).toHaveLength(1);
      expect(open[0].keys).toHaveLength(1);
      await requireRefusedClick(page, defect, [open[0].keys[0]]);
    });

    await test.step("the person's status request on the parent with an open child is refused", async () => {
      const answer = await patchAsPerson(alice, child);
      expect(
        answer.status,
        `the person's request on the parent is refused: ${answer.body}`
      ).toBeGreaterThanOrEqual(400);
      expect(answer.body, "the refusal names the open child").toContain(childKey);
      await requireStillOpen(child);
      expect((await getIssue(childKey)).status).not.toBe("done");
      await requireWaiting(child);
      const { blockers } = (await closeState(alice, child)) as {
        blockers: { rule: string; keys: string[] }[];
      };
      expect(
        blockers.filter((blocker) => !blocker.keys.includes(childKey)),
        "besides its open child, the parent waits only on the new deployment's production results"
      ).toEqual([
        expect.objectContaining({ rule: "CLOSE_CHECK_PENDING", keys: [...production].sort() }),
      ]);
      expect(
        blockers.filter((blocker) => blocker.keys.includes(childKey)),
        "the open child is the parent's one other blocker"
      ).toHaveLength(1);
    });

    await test.step("the mixed copy closes", async () => {
      const answer = await closeOnDashboard(page, mixed);
      expect(answer.status, `the person's Close of the mixed copy closes it: ${answer.body}`).toBe(
        200
      );
      expect(await closeState(alice, mixed)).toMatchObject({
        state: "closed",
        disposition: "ordinary",
        close_request_id: null,
      });
    });

    await test.step("an outsider cannot close the private copy", async () => {
      const stranger = at("stranger");
      const outsider = await bob.newPage();
      await outsider.goto(`/issues/${stranger.key}`);
      await expect(outsider.getByRole("button", { name: "Close issue", exact: true })).toHaveCount(
        0
      );
      const tried = await bob.request.patch(`/api/v1/issues/${stranger.key}`, {
        data: { status: "done" },
        headers: { Origin: dashboardOrigin },
      });
      expect(tried.status(), "the outsider's close finds no issue").toBe(404);
      await requireStillOpen(stranger);
      const answer = await closeOnDashboard(page, stranger);
      expect(
        answer.status,
        `the authorized person's Close of the private copy closes it: ${answer.body}`
      ).toBe(200);
    });

    await test.step("a failure recorded while the close waits to commit refuses it", async () => {
      const copy = at("racefail");
      const hold = await holdDeployLock(stage, copy);
      const closing = closeOnDashboard(page, copy);
      await expect.poll(hold.waiters, { timeout: 15_000 }).toBeGreaterThanOrEqual(1);
      await record(copy, "c-real-live", "fail", copy.build(2));
      await hold.release();
      const answer = await closing;
      expect(
        answer.status,
        `the close that waited on a new failure is refused: ${answer.body}`
      ).toBe(409);
      expect(answer.body).toContain("c-real-live (no, fail)");
      await requireStillOpen(copy);
    });

    await test.step("a deployment without the merge committed while the close waits refuses it", async () => {
      const copy = at("racedeploy");
      const hold = await holdDeployLock(stage, copy);
      const deploying = deploy(stage, copy, copy.stray);
      await expect.poll(hold.waiters, { timeout: 15_000 }).toBeGreaterThanOrEqual(1);
      const closing = closeOnDashboard(page, copy);
      await expect.poll(hold.waiters, { timeout: 15_000 }).toBeGreaterThanOrEqual(2);
      await hold.release();
      await deploying;
      const answer = await closing;
      expect(
        answer.status,
        `the close that waited on a deployment without the merge is refused: ${answer.body}`
      ).toBe(409);
      expect(answer.body).toContain("(unknown, deploy_not_merged)");
      await requireStillOpen(copy);
    });

    await test.step("verified close waits for each current pass", async () => {
      const copy = at("stepwise");
      await record(copy, "c-deploy-step", "pass", copy.build(2));
      const early = await requestVerifiedClose(alice, copy);
      expect(early.body, "verified close after the first pass waits").toMatchObject({
        outcome: "refused",
        code: "CLOSE_CHECK_PENDING",
      });
      await requireStillOpen(copy);
      await record(copy, "c-real-live", "pass", copy.build(2));
      const done = await requestVerifiedClose(alice, copy);
      expect(done.body).toMatchObject({ outcome: "closed" });
      expect(await closeState(alice, copy)).toMatchObject({
        state: "closed",
        disposition: "verified",
        close_request_id: done.requestId,
      });
    });

    await test.step("a reasoned cancellation keeps its reason and records no pass", async () => {
      const copy = at("cancel");
      const before = await getIssueResults(copy.key);
      const reason = "The delivered change is no longer wanted.";
      const cancelled = await requestVerifiedClose(alice, copy, reason);
      expect(cancelled.body).toMatchObject({ outcome: "closed" });
      const state = await closeState(alice, copy);
      expect(state, "the cancellation keeps its reason").toMatchObject({
        state: "closed",
        disposition: "cancelled",
        close_request_id: cancelled.requestId,
        request: expect.objectContaining({ reason }),
      });
      expect(await getIssueResults(copy.key)).toEqual(before);
    });
  } finally {
    await alice.close();
    await bob.close();
  }
});
