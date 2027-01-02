/** @stack real the attempt is the server's count of the daemon's writes, and a start written twice
 *  keeps the server's first */
import { readFileSync, writeFileSync } from "node:fs";

import { BATCH_WINDOW_MS } from "../web/src/api/event-feed";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { issueStatusWord } from "../web/src/features/issue-page/page-words";
import { listedSession, seedUnreadReply, setLiveSessions, setSessionLive } from "./agents";
import {
  baseUrl,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  e2eAgentToken,
  patchIssue,
  putStep,
  recordCheckResult,
} from "./api";
import { fakeBrokerToken, jwkThumbprint } from "./fake-broker-token";
import { recorderActor } from "./issue-page-g";
import { daemonOf, putPlan, putStepExperiment, stepRun } from "./issue-page-m";
import { expectView, openView, viewPanel } from "./issue-views";
import { expectClearPresses } from "./press-areas";
import { sql } from "./psql";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, type Response, test } from "./test";
import { asUser } from "./users";

const runDay = new Date(Date.now() + 86_400_000).toISOString().slice(0, 10);
const at = (time: string) => `${runDay}T${time}:00Z`;
const planCorpus = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/corpus/requirements-tasks-and-checks.md",
    import.meta.url
  ),
  "utf8"
);

// SLOW(>=2s): four writes of three runs through the daemon's route, two issues' Plan views read, and one
test("Plan opens only the addressed task and lists each run of its steps @phone", async ({
  page,
}, testInfo) => {
  await createProject({ key: "LEG", name: "Legion" });
  const issue = await createIssue({ project: "LEG", title: "Records its steps" });
  const never = await createIssue({ project: "LEG", title: "Never ran in Legion" });
  const { artifact } = await createIssueArtifact(issue.key, {
    name: "plan.md",
    content: planCorpus.replaceAll("CORE-1", issue.key),
  });
  await putPlan(
    issue.key,
    [
      { id: "t1", needs: [], steps: ["implementer"] },
      { id: "t2", needs: ["t1"], steps: ["planner", "implementer", "tester", "reviewer"] },
    ],
    artifact.id
  );
  const identity = (role: string, step: number, type: string) => ({
    agent: `legion-leg-${issue.key.toLowerCase()}-${role}`,
    generation: 1,
    kind: "step" as const,
    role,
    step,
    task: "t2",
    type,
  });
  const implementer = identity("implementer", 2, "implementation");
  const reviewer = identity("reviewer", 4, "review");

  const first = {
    id: crypto.randomUUID(),
    reply: "The first implementation kept the parser.",
    session: "first-implementation",
  };
  const second = {
    id: crypto.randomUUID(),
    reply: "The second implementation replaced the parser.",
    session: "second-implementation",
  };
  const missingSession = "omp:no-such-session";
  const sessionProbes: string[] = [];
  page.on("request", (request) => {
    if (decodeURIComponent(request.url()).includes(missingSession)) {
      sessionProbes.push(request.url());
    }
  });
  await setLiveSessions([
    { session_id: first.session, title: implementer.agent },
    { session_id: second.session, title: implementer.agent },
  ]);
  await seedUnreadReply(first.session, first.reply);
  await seedUnreadReply(second.session, second.reply);
  await setSessionLive(second.session, false);
  await putStep(issue.key, first.id, {
    ...implementer,
    ended_at: at("09:40"),
    model: "anthropic/claude-opus-5",
    result: "passed",
    session: first.session,
    started_at: at("09:00"),
  });
  const review = crypto.randomUUID();
  await putStep(issue.key, review, {
    ...reviewer,
    answers: [
      { calls: 41, model: "openai/gpt-6.1-sol" },
      { calls: 3, model: "anthropic/claude-opus-5" },
    ],
    ended_at: at("10:30"),
    model: "openai/gpt-6.1-sol",
    result: "failed",
    session: missingSession,
    returned_to: 2,
    set_model: "openai/gpt-6.1-sol",
    started_at: at("10:00"),
  });
  await putStep(issue.key, review, { ...reviewer, started_at: at("10:01") });
  await putStep(issue.key, second.id, {
    ...implementer,
    session: second.session,
    started_at: at("10:31"),
  });

  await page.goto(`/issues/${issue.key}/plan`);
  const plan = viewPanel(page, "Plan");
  const task = plan.locator('[data-plan-task="t2"]');
  const docs = plan.locator('[data-plan-task="t1"]');
  await expect(task).toContainText("Sort the drawn asks by urgency");
  await expect(docs).toContainText("Read the issue's open asks");
  await expect(page.getByRole("tab", { exact: true, name: "Steps" })).toHaveCount(0);
  await expect(task.getByRole("table")).toBeHidden();
  const disclosure = task.getByText("Steps and runs", { exact: true });
  await disclosure.evaluate((element) => element.scrollIntoView({ block: "end" }));
  await disclosure.click();
  await expect(task.getByRole("list", { name: "Planned steps of task t2" })).toContainText(
    "4 reviewer failed"
  );
  const table = task.getByRole("table", { name: "Steps of task t2" });
  const rows = table.locator("tbody tr");
  await expect(rows).toHaveCount(3);
  await expect(rows.first().getByRole("cell").first()).toBeInViewport({ ratio: 1 });
  await expect(rows.nth(0)).toContainText("implementer");
  await expect(rows.nth(0)).toContainText("anthropic/claude-opus-5");
  await expect(rows.nth(1).getByRole("cell").nth(8)).toHaveText("failed, returned to step 2");
  await expect(rows.nth(1).locator("time").first()).toHaveAttribute("datetime", at("10:00"));
  await expect(rows.nth(2).getByRole("cell").nth(5)).toHaveText("2");
  await expect(rows.nth(2).getByRole("cell").nth(8)).toHaveText("running");
  await expect(rows.nth(1).getByRole("cell").nth(9)).toHaveText("openai/gpt-6.1-sol");
  await expect(rows.nth(1).getByRole("cell").nth(10)).toHaveText(
    "openai/gpt-6.1-sol=41(93%),anthropic/claude-opus-5=3(7%)"
  );
  await expect(rows.nth(0).getByRole("cell").nth(9)).toHaveText("—");
  await expect(rows.nth(0).getByRole("cell").nth(10)).toHaveText("unknown");
  await expect(rows.nth(2).getByRole("cell").nth(10)).toHaveText("running");
  const href = (session: string) => `/agents/${encodeURIComponent(session)}/live`;
  const firstLink = rows.nth(0).getByRole("link", { name: implementer.agent });
  await expect(firstLink).toHaveAttribute("href", href(first.session));
  await expect(rows.nth(2).getByRole("link", { name: implementer.agent })).toHaveAttribute(
    "href",
    href(second.session)
  );
  await expect.soft(rows.nth(1).getByRole("link", { name: reviewer.agent })).toHaveCount(0, {
    timeout: 1500,
  });
  await expect(rows.nth(1)).toContainText(reviewer.agent);
  const answeredBy = rows.nth(1).getByRole("cell").nth(10);
  await answeredBy.scrollIntoViewIfNeeded();
  await expect(answeredBy).toBeInViewport({ ratio: 1 });
  await page.screenshot({
    fullPage: true,
    path: testInfo.outputPath("plan-task-runs.png"),
  });
  await firstLink.click();
  await expect(page).toHaveURL((url) => url.pathname === href(first.session));
  await expect(page.getByText(first.reply, { exact: true })).toBeVisible();
  await expect(page.getByText(second.reply, { exact: true })).toHaveCount(0);
  await page.goto(`/issues/${issue.key}/plan?task=t2`);
  await rows.nth(2).getByRole("link", { name: implementer.agent }).click();
  await expect(page.getByText(second.reply, { exact: true })).toBeVisible();
  await expect(page.getByText(first.reply, { exact: true })).toHaveCount(0);

  await page.goto(`/issues/${issue.key}/steps?task=t2#runs`);
  await expectView(page, "Plan");
  await expect(page.getByRole("tab", { exact: true, name: "Steps" })).toHaveCount(0);
  await expect(task.getByRole("table", { name: "Steps of task t2" })).toBeVisible();
  await expect(task.getByText("Steps and runs", { exact: true })).toBeInViewport();
  await expect(docs.getByRole("button", { name: "Steps and runs" })).toHaveAttribute(
    "aria-expanded",
    "false"
  );
  await expect(page).toHaveURL(`/issues/${issue.key}/plan?task=t2#runs`);

  const otherRuns = plan.getByRole("button", { exact: true, name: "Other task runs" });
  const other = plan
    .getByTestId("plan-runs")
    .filter({ has: page.getByRole("button", { exact: true, name: "Other task runs" }) });
  const otherEmpty = other.getByRole("region", { name: "Other task runs empty state" });
  await otherRuns.click();
  await expect(otherEmpty).toBeVisible();
  await expect(other.getByRole("table")).toHaveCount(0);
  await expect(task.getByRole("table", { name: "Steps of task t2" })).toBeVisible();

  let historyUnavailable = true;
  await page.route(`**/api/v1/issues/${issue.key}/steps`, (route) =>
    historyUnavailable
      ? route.fulfill({
          status: 503,
          json: { code: "UNAVAILABLE", error: "history unavailable" },
        })
      : route.fallback()
  );
  await page.goto(`/issues/${issue.key}/steps?task=old-task`);
  await expect(page).toHaveURL(/\/plan\?task=old-task$/);
  const failure = plan.getByRole("alert").filter({ hasText: "history unavailable" });
  await expect(failure).toBeVisible();
  historyUnavailable = false;
  await failure.getByRole("button", { name: "Retry" }).click();
  await expect(failure).toHaveCount(0);
  await expect(otherEmpty).toBeVisible();
  await expect(other.getByRole("table")).toHaveCount(0);

  historyUnavailable = true;
  await page.goto(`/issues/${issue.key}/steps`);
  await expect(failure).toBeVisible();
  historyUnavailable = false;
  await failure.getByRole("button", { name: "Retry" }).click();
  await expect(failure).toHaveCount(0);
  await expect(table).toBeVisible();
  await expect(docs.getByRole("button", { name: "Steps and runs" })).toHaveAttribute(
    "aria-expanded",
    "false"
  );

  await page.goto(`/issues/${never.key}/steps`);
  await expect(otherEmpty).toBeVisible();
  await expect(other.getByRole("table")).toHaveCount(0);

  await page.evaluate(() => localStorage.setItem("dispatch.issue.page:alice", "outline"));
  await page.goto(`/issues/${issue.key}/activity`);
  const outlineAgent = (run: string) => stepRun(page, run).locator('[data-step-field="agent"] dd');
  const agentLink = (run: string) =>
    outlineAgent(run).getByRole("link", { name: implementer.agent });
  await expect(agentLink(first.id)).toHaveAttribute("href", href(first.session));
  await expect(agentLink(second.id)).toHaveAttribute("href", href(second.session));
  await expect(outlineAgent(review)).toHaveText(reviewer.agent);
  await expect.soft(outlineAgent(review).getByRole("link")).toHaveCount(0, { timeout: 1500 });
  await agentLink(first.id).click();
  await expect(page.getByText(first.reply, { exact: true })).toBeVisible();
  await expect(page.getByText(second.reply, { exact: true })).toHaveCount(0);
  await page.goto(`/issues/${issue.key}/activity`);
  await agentLink(second.id).click();
  await expect(page).toHaveURL((url) => url.pathname === href(second.session));
  await expect(page.getByText(second.reply, { exact: true })).toBeVisible();
  await expect(page.getByText(first.reply, { exact: true })).toHaveCount(0);
  expect(sessionProbes).toEqual([]);
});

// SLOW(>=2s): five writes of a finished task's runs, a recorded pass, and three pages of two issues.
test("a child whose work finished and whose production check has no pass reads unverified on its parent and its own pages", async ({
  page,
}) => {
  await createProject({ key: "VER", name: "Verified close" });
  const parent = await createIssue({ project: "VER", title: "Delegates the asks" });
  const child = await createIssue({ parent: parent.key, project: "VER", title: "Sorts the asks" });
  await patchIssue(child.key, { status: "in_progress" });
  const content = planCorpus.replaceAll("CORE-1", child.key);
  const { artifact } = await createIssueArtifact(child.key, { content, name: "plan.md" });
  await createIssueArtifact(child.key, {
    content: content.replaceAll("/plan-md#", "/verification-md#"),
    name: "verification.md",
  });
  await putPlan(
    child.key,
    [
      { id: "t1", needs: [], steps: ["implementer"] },
      { id: "t2", needs: ["t1"], steps: ["implementer", "reviewer"] },
    ],
    artifact.id
  );
  const agent = `legion-ver-${child.key.toLowerCase()}`;
  const implementer = {
    agent: `${agent}-implementer`,
    generation: 1,
    kind: "step" as const,
    model: "anthropic/claude-opus-5",
    role: "implementer",
    step: 1,
    task: "t2",
    type: "implementation",
  };
  const reviewer = { ...implementer, agent: `${agent}-reviewer`, role: "reviewer", step: 2 };
  for (const [record, started, ended, result] of [
    [{ ...implementer, task: "t1" }, "08:00", "08:40", "passed"],
    [implementer, "09:00", "09:40", "passed"],
    [{ ...reviewer, type: "review" }, "10:00", "10:30", "failed"],
    [implementer, "10:31", "11:00", "passed"],
    [{ ...reviewer, type: "review" }, "11:01", "11:20", "passed"],
  ] as const) {
    await putStep(child.key, crypto.randomUUID(), {
      ...record,
      ended_at: at(ended),
      result,
      ...(result === "failed" ? { returned_to: 1 } : {}),
      started_at: at(started),
    });
  }
  await recordCheckResult(
    child.key,
    {
      check: "k1",
      commit: "a".repeat(40),
      negative_control: "Drew the asks unsorted and the run failed.",
      observed: "The open asks are drawn most urgent first.",
      verdict: "pass",
    },
    { actor: recorderActor, as: "agent" }
  );

  await page.goto(`/issues/${parent.key}/children`);
  await expect(page.getByTestId("issue-progress-children")).toHaveText("0/1 child");
  const childItem = page
    .getByRole("tabpanel", { name: "Children" })
    .getByRole("listitem")
    .filter({ hasText: child.key });
  await expect(childItem).toContainText("In progress");
  await expect(childItem).toContainText("0/1 done");
  await childItem.getByRole("link", { name: `${child.key} · ${child.title}` }).click();
  await expect(page).toHaveURL(new RegExp(`/issues/${child.key}(?:/[a-z]+)?$`));

  await page.goto(`/issues/${child.key}/steps?task=t2#runs`);
  const task = viewPanel(page, "Plan").locator('[data-plan-task="t2"]');
  const rows = task.getByRole("table", { name: "Steps of task t2" }).locator("tbody tr");
  await expect(rows).toHaveCount(4);
  await expect(rows.nth(1).getByRole("cell").nth(8)).toHaveText("failed, returned to step 1");
  for (const index of [2, 3]) {
    await expect(rows.nth(index).getByRole("cell").nth(5)).toHaveText("2");
    await expect(rows.nth(index).getByRole("cell").nth(8)).toHaveText("passed");
  }
  await expect(task.getByRole("list", { name: "Planned steps of task t2" })).toContainText(
    "2 reviewer passed"
  );

  await openView(page, "Verification");
  const checks = page.getByTestId("verification-check");
  await expect(checks).toHaveCount(2);
  const before = checks.filter({ hasText: "the most urgent first" });
  const production = checks.filter({ hasText: "No answered ask is drawn" });
  await expect(before.getByTestId("verification-result-verdict")).toHaveText("Pass");
  await expect(before).toHaveAttribute("data-pass-stands", "no");
  await expect(production).toHaveAttribute("data-pass-stands", "no");
  await expect(production.getByTestId("verification-check-no-results")).toBeVisible();
});

interface NativeCaller {
  readonly key: CryptoKey;
  readonly publicJwk: JsonWebKey;
  readonly session: string;
  readonly token: string;
}

interface NativeAttempt {
  readonly decision?: string;
  readonly id: string;
  readonly inputs: readonly unknown[];
  readonly launches: readonly { readonly retired: boolean; readonly session?: string }[];
  readonly report?: { readonly id: string };
  readonly started_at?: string;
  readonly task: string;
  readonly team_issue?: string;
}

interface NativeWorkflow {
  readonly attempts: readonly NativeAttempt[];
  readonly failure_rounds?: readonly {
    readonly failed: readonly string[];
    readonly superseded?: boolean;
  }[];
  readonly tasks: readonly {
    readonly attempt?: string;
    readonly dependency_inputs?: readonly unknown[];
    readonly id: string;
    readonly key: string;
    readonly readiness_revision: number;
    readonly team_run?: string;
  }[];
}

async function nativeCaller(
  session: string,
  project: string,
  scope: string
): Promise<NativeCaller> {
  const pair = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, true, [
    "sign",
    "verify",
  ]);
  const { crv, kty, x, y } = await crypto.subtle.exportKey("jwk", pair.publicKey);
  const publicJwk = { crv, kty, x, y };
  const token = fakeBrokerToken({
    active: true,
    client_id: "dispatch-token-exchange",
    exp: Math.floor(Date.now() / 1000) + 3600,
    jkt: await jwkThumbprint(publicJwk),
    person: "alice",
    project_scope: "named",
    projects: [project],
    scope,
    session,
    valid_for: 6,
  });
  return { key: pair.privateKey, publicJwk, session, token };
}

async function nativeCall<T>(
  caller: NativeCaller,
  method: string,
  path: string,
  body?: object,
  headers: Record<string, string> = {}
): Promise<T> {
  const url = new URL(path, baseUrl);
  const encoded = (text: string | ArrayBuffer) =>
    Buffer.from(typeof text === "string" ? text : new Uint8Array(text)).toString("base64url");
  const signing = [
    { alg: "ES256", jwk: caller.publicJwk, typ: "dpop+jwt" },
    {
      ath: encoded(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(caller.token))),
      htm: method,
      htu: `${url.origin}${url.pathname}`,
      iat: Math.floor(Date.now() / 1000),
      jti: crypto.randomUUID(),
    },
  ]
    .map((part) => encoded(JSON.stringify(part)))
    .join(".");
  const signature = await crypto.subtle.sign(
    { hash: "SHA-256", name: "ECDSA" },
    caller.key,
    new TextEncoder().encode(signing)
  );
  const response = await fetch(url, {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: {
      Authorization: `DPoP ${caller.token}`,
      DPoP: `${signing}.${encoded(signature)}`,
      "Legion-Task-Return": "grouped",
      ...(body === undefined ? {} : { "Content-Type": "application/json" }),
      ...headers,
    },
    method,
  });
  if (!response.ok) {
    throw new Error(
      `${method} ${path} as ${caller.session}: ${response.status} ${await response.text()}`
    );
  }
  return (await response.json()) as T;
}

function nativeWork(issue: string, project: string) {
  const team = crypto.randomUUID();
  const path = `/api/v2/issues/${issue}`;
  const daemon = nativeCaller(`legion-daemon:${project}`, project, "legion-status");
  const workflow = async () => nativeCall<NativeWorkflow>(await daemon, "GET", `${path}/workflow`);
  const launch = async (attempt: string, session: string) => {
    const slot = (await workflow()).tasks.find((one) => one.attempt === attempt);
    const binding = crypto.randomUUID();
    await nativeCall(
      await daemon,
      "PUT",
      `${path}/runs/${attempt}/launches/1?report_write_route=reports`,
      {
        binding_id: binding,
        readiness_revision: slot?.readiness_revision,
        session,
        team_run: slot?.team_run ?? team,
      }
    );
    const worker = await nativeCaller(session, project, "dispatch.write");
    return {
      attempt,
      report: (facts: object) =>
        nativeCall<{ id: string }>(
          worker,
          "PUT",
          `${path}/runs/${attempt}/reports`,
          { binding_id: binding, body: "{}", launch: 1, ...facts },
          { "Idempotency-Key": crypto.randomUUID() }
        ),
    };
  };
  return {
    async plan(tasks: readonly object[]) {
      await nativeCall(await daemon, "PUT", `${path}/plans/${crypto.randomUUID()}`, {
        generation: 1,
        source: "default",
        tasks,
      });
    },
    async retry(
      task: string,
      session: string,
      failed: { attempt: string; receipt: string },
      findings: readonly string[]
    ) {
      const view = await workflow();
      const slot = view.tasks.find((one) => one.id === task);
      const source = view.attempts.find((one) => one.id === failed.attempt);
      const { attempt } = await nativeCall<{ attempt: string }>(
        await daemon,
        "POST",
        `${path}/tasks/${encodeURIComponent(slot?.key ?? task)}/take?return=true`,
        {
          dependency_inputs: slot?.dependency_inputs,
          readiness_revision: slot?.readiness_revision,
          request_id: crypto.randomUUID(),
          retry: {
            attempt: failed.attempt,
            ci: [],
            findings,
            inputs: source?.inputs ?? [],
            receipt: failed.receipt,
            round: view.failure_rounds?.find(
              (one) => one.superseded !== true && one.failed.includes(failed.attempt)
            ),
          },
          team_issue: source?.team_issue,
          team_run: slot?.team_run ?? team,
        }
      );
      return launch(attempt, session);
    },
    async start(task: string, session: string) {
      const slot = (await workflow()).tasks.find((one) => one.id === task);
      const { attempt } = await nativeCall<{ attempt: string }>(
        await daemon,
        "POST",
        `${path}/tasks/${task}/take`,
        {
          readiness_revision: slot?.readiness_revision,
          request_id: crypto.randomUUID(),
          team_run: team,
        }
      );
      return launch(attempt, session);
    },
    workflow,
  };
}

const viewedTasks = ["build", "inspect"] as const;
const timelineTasks: Readonly<Record<string, string>> = { implement: "build", review: "inspect" };

function runLine(
  task: string,
  attempt: string,
  session: string,
  state: string,
  started: string | number | undefined
) {
  const from =
    started === undefined || started === "" ? "no start" : new Date(started).toISOString();
  return `${task} attempt ${attempt} in ${session} ${state} from ${from}`;
}

function recordedRuns(view: NativeWorkflow): string[] {
  return viewedTasks
    .flatMap((task) =>
      view.attempts
        .filter((attempt) => attempt.task === task)
        .map((attempt, index) => {
          const launch = attempt.launches.at(-1);
          const state =
            attempt.decision === "pass"
              ? "passed"
              : attempt.decision === "fail"
                ? "failed"
                : attempt.report !== undefined
                  ? "ended"
                  : launch?.retired === true
                    ? "stopped"
                    : "open";
          return runLine(task, String(index + 1), launch?.session ?? "", state, attempt.started_at);
        })
    )
    .sort();
}

async function parentTimelineRuns(page: Page, child: string): Promise<string[]> {
  const marks = await page
    .locator(`section[data-timeline] [data-timeline-child="${child}"] [data-timeline-run]`)
    .evaluateAll((all) =>
      all.map((mark) => [
        mark.getAttribute("data-timeline-run") ?? "",
        mark.getAttribute("aria-label") ?? "",
      ])
    );
  return marks
    .map(([id = "", words = ""]) => {
      const [role = "", attempt = "", session = "", from = ""] = id.split(" ");
      const last = words.split(", ").at(-1) ?? "";
      const state =
        last === "passed" || last === "stopped"
          ? last
          : last === "failed" || last === "sent back"
            ? "failed"
            : last === "still running"
              ? "open"
              : "ended";
      return runLine(timelineTasks[role] ?? role, attempt, session, state, Number(from));
    })
    .sort();
}

async function childStepRuns(page: Page): Promise<string[]> {
  const panel = viewPanel(page, "Plan");
  const fold = panel.getByRole("button", { name: "Other task runs" });
  if ((await fold.count()) === 1 && (await fold.getAttribute("aria-expanded")) === "false") {
    await fold.click();
  }
  const runs: string[] = [];
  for (const task of viewedTasks) {
    const rows = await panel
      .getByRole("table", { name: `Steps of task ${task}` })
      .locator("tbody tr")
      .evaluateAll((all) =>
        all.map((row) => {
          const cells = row.querySelectorAll(":scope > td");
          const agent = cells[3];
          return {
            attempt: cells[5]?.textContent?.trim() ?? "",
            ended: cells[7]?.querySelector("time") !== null,
            result: cells[8]?.textContent?.trim() ?? "",
            session:
              agent?.querySelector("[title]")?.getAttribute("title") ??
              agent?.textContent?.trim() ??
              "",
            started: cells[6]?.querySelector("time")?.getAttribute("datetime") ?? "",
          };
        })
      );
    for (const row of rows) {
      const shown = row.result.split(",")[0] ?? "";
      const state = ["passed", "failed", "stopped"].includes(shown)
        ? shown
        : row.ended
          ? "ended"
          : "open";
      runs.push(runLine(task, row.attempt, row.session, state, row.started));
    }
  }
  return runs.sort();
}

// SLOW(>=2s): drives a child's work, its failing review, the replacement and its passing review through the daemon's routes while the parent's timeline and the child's steps stay open.
test("a child's work, its failed review and the one replacement read the same on the parent's timeline and the child's steps as they happen, and the production check stays pending", async ({
  context,
  page: parent,
}, testInfo) => {
  test.setTimeout(60_000);
  await createProject({ key: "VWS", name: "Workflow views" });
  const release = await createIssue({ project: "VWS", title: "Parser release" });
  const work = await createIssue({ parent: release.key, project: "VWS", title: "Parser work" });
  await patchIssue(work.key, { status: "in_progress" });
  await createIssueArtifact(work.key, {
    content:
      ':::check{#parser-production when="after_merge"}\nThe deployed parser returns the corrected output.\n:::\n',
    name: "verification.md",
  });
  const native = nativeWork(work.key, "VWS");
  await native.plan([
    { id: "build", needs: [], role: "implementer" },
    { attests: ["build"], id: "inspect", needs: [], role: "reviewer" },
  ]);
  const builder = `ses_vws_build_${work.key.toLowerCase()}`;
  const inspector = `ses_vws_inspect_${work.key.toLowerCase()}`;
  const first = await native.start("build", builder);

  const timelinePath = `${presetPath(release.key, "plan")}?issue_page=new`;
  await parent.goto(timelinePath);
  const childRow = parent.locator(`section[data-timeline] [data-timeline-child="${work.key}"]`);
  await expect(childRow.locator("a[data-timeline-issue]")).toHaveText(work.title);
  const child = await context.newPage();
  await child.goto(timelinePath);
  await child.locator(`[data-timeline-child="${work.key}"] a[data-timeline-issue]`).click();
  await expect(child).toHaveURL(new RegExp(`/${work.key}(?:[/?#]|$)`));
  await navigateInApp(child, `/issues/${work.key}/steps`);
  for (const page of [parent, child]) {
    await page.evaluate(() => {
      (window as unknown as { stayed?: boolean }).stayed = true;
    });
  }

  const reading = async (phase: string) => {
    const view = await native.workflow();
    const recorded = recordedRuns(view);
    await expect
      .poll(async () => ({
        child: await childStepRuns(child),
        parent: await parentTimelineRuns(parent, work.key),
      }))
      .toEqual({ child: recorded, parent: recorded });
    writeFileSync(
      testInfo.outputPath(`${phase}-attempts.json`),
      JSON.stringify({ attempts: view.attempts, recorded }, null, 2)
    );
    for (const [side, page] of [
      ["parent", parent],
      ["child", child],
    ] as const) {
      await page.screenshot({ fullPage: true, path: testInfo.outputPath(`${phase}-${side}.png`) });
    }
  };

  const built = await first.report({ commit: "a".repeat(40), summary: "First parser revision" });
  const review = await native.start("inspect", inspector);
  const failure = await review.report({
    commit: "a".repeat(40),
    failed_tasks: ["build"],
    summary: "The parser output is wrong",
    verdict: "fail",
  });
  await reading("failure");
  const replacement = await native.retry(
    "build",
    builder,
    { attempt: first.attempt, receipt: built.id },
    [failure.id]
  );
  await reading("replacement");
  await replacement.report({ commit: "b".repeat(40), summary: "Corrected parser output" });
  const second = await native.start("inspect", inspector);
  await second.report({
    commit: "b".repeat(40),
    summary: "The replacement passes",
    verdict: "pass",
  });
  await reading("pending");

  expect(
    (await native.workflow()).attempts.filter((one) => one.task === "build").map((one) => one.id)
  ).toEqual([first.attempt, replacement.attempt]);
  expect(
    await Promise.all(
      [parent, child].map((page) =>
        page.evaluate(() => (window as unknown as { stayed?: boolean }).stayed)
      )
    )
  ).toEqual([true, true]);
  await expect(childRow.locator("[data-timeline-status]")).not.toHaveText(
    new RegExp(`^${issueStatusWord("done")}\\b`)
  );
  await openView(child, "Verification");
  const production = child
    .getByTestId("verification-check")
    .filter({ hasText: "The deployed parser returns the corrected output." });
  await expect(production).toHaveAttribute("data-pass-stands", "no");
  await expect(production.getByTestId("verification-check-no-results")).toBeVisible();
  await child.screenshot({
    fullPage: true,
    path: testInfo.outputPath("pending-child-verification.png"),
  });
});

test("History uses readable conversations for standalone handoffs", async ({ page }) => {
  await createProject({ key: "HANDOFFS", name: "Recorded handoffs" });
  const issue = await createIssue({
    project: "HANDOFFS",
    title: "The handoffs outlived their runs",
  });
  const recorded = "handoff-conversation";
  const missing = "omp:missing-handoff-session";
  const reply = "The archived handoff kept this conversation.";
  const probes: string[] = [];
  page.on("request", (request) => {
    if (decodeURIComponent(request.url()).includes(missing)) probes.push(request.url());
  });
  await setLiveSessions([{ session_id: recorded, title: "Handoff worker" }]);
  await seedUnreadReply(recorded, reply);
  await setSessionLive(recorded, false);
  await sql(`insert into handoffs (issue_key, phase, version, body, author, step_session)
    values ('${issue.key}', 'implement', 1, '{"summary":"First recorded handoff"}',
            '{"kind":"session","id":"legion-daemon:HANDOFFS","proven":true}', '${recorded}'),
           ('${issue.key}', 'test', 1, '{"summary":"Later recorded handoff"}',
            '{"kind":"session","id":"legion-daemon:HANDOFFS","proven":true}', '${missing}')`);

  await page.addInitScript(() => localStorage.setItem("dispatch.issue.page:alice", "outline"));
  await page.goto(`/issues/${issue.key}/activity`);
  const lost = page.locator(`[data-handoff-step-session="${missing}"]`);
  await expect.soft(lost.getByRole("link")).toHaveCount(0, { timeout: 1500 });
  await expect.soft(lost).toContainText(missing);
  const href = `/agents/${encodeURIComponent(recorded)}/live`;
  const saved = page.locator(`[data-handoff-step-session="${recorded}"]`).getByRole("link");
  await expect(saved).toHaveAttribute("href", href);
  await saved.click();
  await expect(page).toHaveURL((url) => url.pathname === href);
  await expect(page.getByText(reply, { exact: true })).toBeVisible();
  expect(probes).toEqual([]);
});

test("a visible run loses its conversation link when the private grant is revoked", async ({
  browser,
}) => {
  const session = "recorded-private-conversation";
  const name = "implementation-worker";
  const body = "Only the private project can read this conversation.";
  await setLiveSessions([listedSession(session, name)]);
  await createProject({ key: "STEPS", name: "Visible steps" });
  await createProject({ key: "VAULT", name: "Private conversations" });
  const issue = await createIssue({ project: "STEPS", title: "Visible step record" });
  const privateIssue = await createIssue({ project: "VAULT", title: "Conversation source" });
  await createMessage(privateIssue.key, { body, delivery: "aside", target: `session:${session}` });
  await setSessionLive(session, false);
  await sql(
    "update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'",
    "insert into access_groups (name, owner) values ('conversation-readers', 'alice')",
    "insert into access_group_members (group_name, person) values ('conversation-readers', 'bob')",
    `insert into project_access (project_key, principal_kind, principal, added_by)
     values ('VAULT', 'group', 'conversation-readers', '{"kind":"user","id":"alice"}')`,
    "insert into session_projects_filled default values on conflict do nothing",
    `insert into session_projects (session_id, project_key) values ('${session}', 'VAULT')`
  );
  await createIssueArtifact(issue.key, {
    name: "plan.md",
    content: planCorpus.replaceAll("CORE-1", issue.key),
  });
  await putPlan(issue.key, [{ id: "t2", needs: [], steps: ["implementer"] }]);
  await putStep(issue.key, crypto.randomUUID(), {
    agent: name,
    generation: 1,
    kind: "step",
    role: "implementer",
    session,
    started_at: at("09:00"),
    step: 1,
    task: "t2",
  });

  const owner = await asUser(browser, "alice");
  const reader = await asUser(browser, "bob");
  try {
    const ownerPage = await owner.newPage();
    await ownerPage.goto(`/issues/${issue.key}/plan?task=t2`);
    await ownerPage
      .getByRole("table", { name: "Steps of task t2" })
      .getByRole("link", { name })
      .click();
    await expect(ownerPage.getByText(body, { exact: true })).toBeVisible();

    const page = await reader.newPage();
    await page.clock.install();
    const feed: string[] = [];
    const staleAnswer = Promise.withResolvers<unknown>();
    const releaseStale = Promise.withResolvers<void>();
    const stepsPath = `/api/v1/issues/${issue.key}/steps`;
    await page.route(
      `**${stepsPath}`,
      async (route) => {
        const response = await route.fetch();
        staleAnswer.resolve(await response.json());
        await releaseStale.promise;
        await route.fulfill({ response });
      },
      { times: 1 }
    );
    page.on("websocket", (socket) => {
      if (new URL(socket.url()).pathname !== "/ws/live") return;
      socket.on("framereceived", ({ payload }) => {
        const { type } = JSON.parse(String(payload)) as { type: string };
        if (type === "events_start" || type === "ended") feed.push(type);
      });
    });
    const requests: string[] = [];
    page.on("request", (request) => {
      if (request.url().includes(session)) requests.push(request.url());
    });
    await page.goto("/");
    await expect.poll(() => feed).toEqual(["events_start"]);
    await page.clock.runFor(BATCH_WINDOW_MS * 2 + 1);
    await navigateInApp(page, `/issues/${issue.key}/plan?task=t2`);
    const table = page.getByRole("table", { name: "Steps of task t2" });
    expect(await staleAnswer.promise).toMatchObject({ conversation_sessions: [session] });
    await page.clock.pauseAt((await page.evaluate(() => Date.now())) + 250);
    const stale = page.waitForResponse(async (response) => {
      if (new URL(response.url()).pathname !== stepsPath || !response.ok()) return false;
      const result = await response.json();
      return (result.conversation_sessions ?? []).includes(session);
    });
    const refreshed = page.waitForResponse(
      async (response) => {
        if (new URL(response.url()).pathname !== stepsPath) return false;
        if (!response.ok()) return false;
        const result = await response.json();
        return !(result.conversation_sessions ?? []).includes(session);
      },
      { timeout: 8_000 }
    );
    await sql(
      "begin",
      "delete from access_group_members where group_name = 'conversation-readers' and person = 'bob'",
      `with changed as (
         insert into events (seq, type, actor, payload, notify)
         values (0, 'access_group.changed', '{"kind":"user","id":"alice"}',
                 '{"name":"conversation-readers","change":"updated"}', false)
         returning id
       )
       insert into event_delivery_state (id, published_at) select id, now() from changed`,
      "select pg_notify('dispatch_access_changed', '')",
      "commit"
    );
    await expect.poll(() => feed).toEqual(["events_start", "ended", "events_start"]);
    await page.clock.runFor(BATCH_WINDOW_MS + 1);
    releaseStale.resolve();
    await (await stale).finished();
    await page.clock.runFor(MIN_REFETCH_INTERVAL_MS + 50);
    await refreshed;
    // The page tells its views of an answer on a zero-delay timer (TanStack's notify scheduler),
    // which the paused clock holds when the answer lands after the run above ends. So the clock
    // moves on 1 ms at a time until the page draws the answer.
    await expect
      .poll(
        async () => {
          await page.clock.runFor(1);
          return table.getByText(name, { exact: true }).isVisible();
        },
        { message: "the page never drew the refreshed steps answer" }
      )
      .toBe(true);
    expect(feed).toEqual(["events_start", "ended", "events_start"]);
    await expect(table.getByText(name, { exact: true })).toBeVisible();
    await expect(table.getByRole("link", { name })).toHaveCount(0);
    expect(requests).toEqual([]);
  } finally {
    await reader.close();
    await owner.close();
  }
});

async function putFinishedRecord(path: string, body: object): Promise<void> {
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify({ actor: daemonOf("HISTORY").actor, ...body }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "PUT",
  });
  if (!response.ok) {
    throw new Error(`PUT ${path} returned ${response.status}: ${await response.text()}`);
  }
}

// SLOW(>=2s): real plan and run writes, then the page opened and pressed at two widths.
test("the address of Finished opens Done, which shows an issue's plans, failure and rating, and its tasks and the reason at a press", async ({
  browser,
}) => {
  await createProject({ key: "HISTORY", name: "Finished work" });
  await createProject({ key: "HIDDEN", name: "Hidden work" });
  const hidden = await createIssue({ project: "HIDDEN", title: "A private finished issue" });
  await patchIssue(hidden.key, { status: "done" });
  const earlier = await createIssue({ project: "HISTORY", title: "Earlier finished issue" });
  const newer = await createIssue({ project: "HISTORY", title: "Newer finished issue" });
  const earlierPath = `/api/v1/issues/${earlier.key}`;
  const olderPlan = crypto.randomUUID();
  const currentPlan = crypto.randomUUID();
  const longTask = "wholecommand".repeat(5);
  for (const [id, generation, task] of [
    [olderPlan, 1, longTask],
    [currentPlan, 2, "verify"],
  ] as const) {
    await putFinishedRecord(`${earlierPath}/plans/${id}`, {
      artifact_id: crypto.randomUUID(),
      generation,
      source: "owner",
      tasks: [{ id: task, needs: [], steps: ["implementer", "tester"] }],
      version: 1,
    });
  }
  const implementation = {
    generation: 2,
    kind: "step" as const,
    role: "implementer",
    step: 1,
    task: "verify",
  };
  await putStep(earlier.key, crypto.randomUUID(), {
    ...implementation,
    ended_at: at("09:10"),
    result: "failed",
    started_at: at("09:00"),
  });
  const fix = crypto.randomUUID();
  await putStep(earlier.key, fix, {
    ...implementation,
    ended_at: at("09:20"),
    result: "passed",
    started_at: at("09:10"),
  });
  await putFinishedRecord(`${earlierPath}/steps/${fix}/commit-set`, {
    ...implementation,
    fix_check: "build",
  });
  const retro = crypto.randomUUID();
  const reason = `The plan explained the retry. ${"TestOfTheRetry".repeat(5)} was found late.`;
  await putFinishedRecord(`${earlierPath}/steps/${retro}/rating`, {
    ended_at: at("09:30"),
    generation: 2,
    kind: "retro",
    rating: 4,
    rating_reason: reason,
    result: "passed",
    role: "retro",
    started_at: at("09:20"),
    step: 0,
    task: "verify",
  });
  await patchIssue(earlier.key, { status: "done" });
  await patchIssue(newer.key, { status: "done" });
  await sql(
    `update issues set closed_at = '${at("09:40")}' where key = '${earlier.key}'`,
    `update issues set closed_at = '${at("09:50")}' where key = '${newer.key}'`,
    `update projects set owner = 'alice', visibility = 'private' where key = 'HIDDEN'`,
    // Seed a child reference retained on an earlier plan without changing the current plan.
    `update workflow_nodes set attributes = jsonb_set(
       attributes, '{tasks,0,child_issue}', to_jsonb('${hidden.key}'::text)
     ) where kind = 'plan' and id = '${olderPlan}'`
  );
  const reading = (response: Response) => {
    const url = new URL(response.url());
    return (
      url.pathname === "/api/v2/issues" && url.searchParams.getAll("include").includes("plan_facts")
    );
  };
  const pastItsEdge = (panel: Locator) =>
    panel.evaluate(({ clientWidth, scrollWidth }) => scrollWidth - clientWidth);
  for (const width of [1440, 390]) {
    const reader = await asUser(browser, "bob", { viewport: { height: 900, width } });
    try {
      const page = await reader.newPage();
      const read = page.waitForResponse(reading);
      await page.goto("/projects/HISTORY/finished");
      await expect(page).toHaveURL("/projects/HISTORY/issues?view=done");
      await expect(page.getByRole("tab", { name: "Done 2" })).toHaveAttribute(
        "aria-selected",
        "true"
      );
      const answer = await (await read).text();
      expect(answer).toContain(earlier.key);
      expect(answer).not.toContain(hidden.key);

      const table = page.getByRole("table", { name: "Done issues table" });
      const rows = table.locator("tr[data-issue-row]");
      await expect(rows.getByRole("link", { name: /^HISTORY-\d+ / })).toHaveText([
        newer.title,
        earlier.title,
      ]);
      const row = table.locator(`tr[data-issue-row="${earlier.key}"]`);
      const cell = async (column: string) => {
        const place = await table
          .locator(`th[data-column="${column}"]`)
          .evaluate((header: HTMLTableCellElement) => header.cellIndex);
        return row.locator("td").nth(place);
      };
      await expect(await cell("duration")).toHaveText("30m");
      await expect(await cell("attempts")).toHaveText("3");
      await expect(await cell("failures")).toHaveText("1");
      await expect(await cell("fixes")).toHaveText("1");
      await expect(await cell("plan")).toContainText("Owner, 1 task, 2 runs");
      await expect(await cell("retro")).toContainText("4/5");

      await row.getByRole("button", { name: `The plan of ${earlier.key}` }).click();
      const plan = page.getByRole("dialog", { name: `The plan of ${earlier.key}` });
      await expect(plan).toContainText("Owner plan · run 2 · version 1");
      await expect(plan).toContainText("verify: implementer, tester");
      await expect(plan).toContainText("Owner plan · run 1 · version 1");
      await expect(plan).toContainText(`${longTask}: implementer, tester`);
      expect(await pastItsEdge(plan), "a long task runs out of the plan's panel").toBe(0);
      await page.keyboard.press("Escape");
      await expect(plan).toHaveCount(0);

      await row.getByRole("button", { name: `The rating of ${earlier.key}` }).click();
      const rating = page.getByRole("dialog", { name: `The rating of ${earlier.key}` });
      await expect(rating).toContainText(`4/5 ${reason}`);
      expect(await pastItsEdge(rating), "a long word runs out of the rating's panel").toBe(0);
      await expect(page.getByText(hidden.title, { exact: true })).toHaveCount(0);
    } finally {
      await reader.close();
    }
  }
});

test("Done clears an idle page when its sole group grant is revoked", async ({ browser }) => {
  await createProject({ key: "GROUPED", name: "Group work" });
  const issue = await createIssue({ project: "GROUPED", title: "Private finished work" });
  await patchIssue(issue.key, { status: "done" });
  await sql(
    "update projects set owner = 'alice', visibility = 'private' where key = 'GROUPED'",
    "insert into access_groups (name, owner) values ('finish-readers', 'alice')",
    "insert into access_group_members (group_name, person) values ('finish-readers', 'bob')",
    `insert into project_access (project_key, principal_kind, principal, added_by)
     values ('GROUPED', 'group', 'finish-readers', '{"kind":"user","id":"alice"}')`
  );
  const reader = await asUser(browser, "bob");
  try {
    const page = await reader.newPage();
    const signals: string[] = [];
    page.on("websocket", (socket) => {
      if (new URL(socket.url()).pathname !== "/ws/live") return;
      socket.on("framereceived", ({ payload }) => {
        const frame = JSON.parse(String(payload)) as {
          type: string;
          event?: { type: string; payload: { name?: string } };
        };
        if (frame.type === "events_start") signals.push(frame.type);
        if (isAccessSignal(frame) || frame.event?.payload.name === "finish-readers") {
          signals.push("told");
        }
      });
    });
    await page.goto("/projects/GROUPED/issues?view=done");
    await expect(
      page.getByRole("table", { name: "Done issues table" }).getByRole("link", {
        name: `${issue.key} ${issue.title}`,
      })
    ).toBeVisible();
    await expect.poll(() => signals).toContain("events_start");

    // The same stored event and access notification that PutGroup commits after removing a member.
    await sql(
      "begin",
      "delete from access_group_members where group_name = 'finish-readers' and person = 'bob'",
      `with changed as (
         insert into events (seq, type, actor, payload, notify)
         values (0, 'access_group.changed', '{"kind":"user","id":"alice"}',
                 '{"name":"finish-readers","change":"updated"}', false)
         returning id
       )
       insert into event_delivery_state (id, published_at) select id, now() from changed`,
      "select pg_notify('dispatch_access_changed', '')",
      "commit"
    );
    await expect.poll(() => signals).toContain("told");
    await expectProjectDenied(reader.request, "GROUPED", issue.title);
    await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
    await expect(page.getByRole("table", { name: "Done issues table" })).toHaveCount(0);
    await expect(page.getByText("Group work", { exact: true })).toHaveCount(0);
    await expect(page.getByText(issue.title, { exact: true })).toHaveCount(0);
  } finally {
    await reader.close();
  }
});

test("Done clears an idle page when the owner removes its direct grant", async ({ browser }) => {
  await createProject({ key: "DIRECT", name: "Directly shared work" });
  const issue = await createIssue({ project: "DIRECT", title: "Directly shared finished work" });
  await patchIssue(issue.key, { status: "done" });
  const login = "direct-reader@example.com";
  await sql(
    "update projects set owner = 'alice', visibility = 'private' where key = 'DIRECT'",
    `insert into project_access (project_key, principal_kind, principal, added_by)
     values ('DIRECT', 'person', '${login}', '{"kind":"user","id":"alice"}')`
  );
  const owner = await asUser(browser, "alice");
  const reader = await asUser(browser, login);
  try {
    const page = await reader.newPage();
    const signals: string[] = [];
    page.on("websocket", (socket) => {
      if (new URL(socket.url()).pathname !== "/ws/live") return;
      socket.on("framereceived", ({ payload }) => {
        const frame = JSON.parse(String(payload)) as {
          type: string;
          event?: { type: string; project?: string; payload: { project?: string } };
        };
        if (frame.type === "events_start") signals.push(frame.type);
        const event = frame.event;
        const named = event !== undefined && (event.payload.project ?? event.project) === "DIRECT";
        if (isAccessSignal(frame) || named) signals.push("told");
      });
    });
    const heading = page.getByRole("heading", { name: "Directly shared work" });
    await page.goto("/projects/DIRECT/issues?view=done");
    await expect(heading).toBeVisible();
    await expect(
      page.getByRole("table", { name: "Done issues table" }).getByRole("link", {
        name: `${issue.key} ${issue.title}`,
      })
    ).toBeVisible();
    await expect.poll(() => signals).toContain("events_start");
    const origin = new URL(page.url()).origin;
    const removed = await owner.request.delete(
      `/api/v2/projects/DIRECT/access/persons/${encodeURIComponent(login)}`,
      { headers: { Origin: origin } }
    );
    expect(removed.status(), await removed.text()).toBe(200);
    await expect.poll(() => signals).toContain("told");
    await expectProjectDenied(reader.request, "DIRECT", issue.title);
    await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
    await expect(heading).toHaveCount(0);
    await expect(page.getByRole("table", { name: "Done issues table" })).toHaveCount(0);
    await expect(page.getByText("Directly shared work", { exact: true })).toHaveCount(0);
    await expect(page.getByText(issue.title, { exact: true })).toHaveCount(0);
  } finally {
    await Promise.all([owner.close(), reader.close()]);
  }
});

async function expectProjectDenied(
  request: Page["request"],
  project: string,
  title: string
): Promise<void> {
  const named = await request.get(`/api/v2/projects/${project}/issues`);
  expect(named.status()).toBe(404);
  expect(await named.text()).not.toContain(title);
  const listed = await request.get(`/api/v2/issues?project=${project}&include=plan_facts`);
  expect(listed.status()).toBe(200);
  expect(await listed.json()).toMatchObject({ items: [] });
}

// A reader who loses a project gets no event that names it: the server ends the feed.
function isAccessSignal(frame: { type: string }): boolean {
  return frame.type === "ended";
}

async function historicalTask(steps = ["reviewer"]) {
  await createProject({ key: "HIST", name: "Historical runs" });
  const issue = await createIssue({ project: "HIST", title: "A task left the current Plan" });
  const { artifact } = await createIssueArtifact(issue.key, {
    name: "plan.md",
    content: planCorpus.replaceAll("CORE-1", issue.key),
  });
  await putPlan(issue.key, [{ id: "old-task", needs: [], steps: ["implementer"] }]);
  const run = {
    agent: `legion-hist-${issue.key.toLowerCase()}-implementer`,
    generation: 1,
    kind: "step" as const,
    result: "passed" as const,
    role: "implementer",
    step: 1,
    type: "implementation",
  };
  await putStep(issue.key, crypto.randomUUID(), {
    ...run,
    ended_at: "2026-11-16T09:40:00Z",
    started_at: "2026-11-16T09:00:00Z",
    task: "old-task",
  });
  await putPlan(
    issue.key,
    [
      { id: "t1", needs: [], steps: ["implementer"] },
      { id: "t2", needs: ["t1"], steps },
    ],
    artifact.id
  );
  return { issue, run };
}

async function holdPlanText(page: Page) {
  const text = Promise.withResolvers<void>();
  let reads = 0;
  await page.route("**/api/v1/artifacts/*/text", async (route) => {
    reads += 1;
    await text.promise;
    await route.continue();
  });
  return { reads: () => reads, release: text.resolve };
}

// SLOW(>=2s): Opens both generations of a Plan and waits for the historical document.
test("a saved Steps link opens a historical task instead of the newest run @phone", async ({
  page,
}) => {
  const { issue, run } = await historicalTask();
  const plan = viewPanel(page, "Plan");
  const old = plan.getByRole("table", { name: "Steps of task old-task" });
  const current = plan.getByRole("table", { name: "Steps of task t1" });
  await page.goto(`/issues/${issue.key}/steps`);
  await expect(old).toBeVisible();
  await putStep(issue.key, crypto.randomUUID(), {
    ...run,
    ended_at: at("10:50"),
    started_at: at("10:45"),
    task: "t1",
  });
  await page.goto(`/issues/${issue.key}/steps`);
  await expect(current).toBeVisible();
  await expect(old).toBeHidden();

  const text = await holdPlanText(page);
  try {
    await page.goto(`/issues/${issue.key}/steps?task=old-task`);
    await expect(old).toBeVisible();
    await expect.poll(text.reads).toBeGreaterThan(0);
  } finally {
    text.release();
  }
  await expect(page).toHaveURL(/\/plan\?task=old-task$/);
  await expectView(page, "Plan");
  await expect(plan.locator('[data-plan-task="old-task"]')).toHaveCount(0);
  await expect(plan.getByText("Other task runs", { exact: true })).toBeVisible();
  await expect(old).toBeVisible();
  await expect(old.locator("tbody tr")).toHaveCount(1);
  await expect(old.locator("tbody tr")).toContainText("passed");
  await expect(old.locator("time").first()).toHaveAttribute("datetime", "2026-11-16T09:00:00Z");
  const history = plan.getByTestId("plan-runs").filter({
    has: page.getByRole("button", { exact: true, expanded: true, name: "Other task runs" }),
  });
  const saved = history.getByRole("table", { name: "Steps of task old-task" });
  const editor = plan.getByRole("article", { name: "Document", exact: true });
  await expect(editor).toContainText("No answered ask is drawn");
  await expect(saved.locator("tbody tr").getByRole("cell").first()).toBeInViewport({ ratio: 1 });
  await expect(current).toBeHidden();
  await expect(
    plan.locator("[data-plan-task]").getByRole("button", { expanded: true, name: "Steps and runs" })
  ).toHaveCount(0);
});

for (const [width, height] of [
  [1280, 28],
  [820, 28],
  [390, 36],
] as const) {
  // SLOW(>=2s): a plan with an older task's run and an issue with no plan, folds read on four pages.
  test(`by touch at ${width} px each fold of a plan's runs and of an issue's references is ${height} px high with its triangle first, and takes a press of 44 px over nothing`, async ({
    browser,
  }) => {
    const { issue, run } = await historicalTask();
    await putStep(issue.key, crypto.randomUUID(), {
      ...run,
      ended_at: at("10:50"),
      started_at: at("10:45"),
      task: "t1",
    });
    const linked = await createIssue({ project: issue.project, title: "Linked both ways" });
    await createMessage(issue.key, { body: `Waits for dispatch://${linked.key}.` });
    await createMessage(linked.key, { body: `Follows dispatch://${issue.key}.` });
    const unplanned = await createIssue({ project: issue.project, title: "Ran with no plan" });
    const trial = crypto.randomUUID();
    await putStep(unplanned.key, trial, {
      ...run,
      ended_at: at("10:50"),
      started_at: at("10:45"),
      task: "t1",
    });
    await putStepExperiment(unplanned.key, trial, { experiment: "planning", variant: "b" });
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      const page = await context.newPage();
      const ofTask = /^Steps and runs · ./;
      for (const [path, words] of [
        [`/issues/${issue.key}/plan`, ["Steps and runs", "Steps and runs", "Other task runs"]],
        [`/issues/${issue.key}/plan?issue_page=new`, [ofTask, ofTask, "Other task runs"]],
        [`/issues/${issue.key}/artifacts`, ["References (1)", "Referenced by (1)"]],
      ] as const) {
        await page.goto(path);
        if (path.endsWith("=new")) {
          await page.getByRole("button", { exact: true, name: "Tasks" }).tap();
        }
        const folds = page.getByTestId("main-content").getByRole("button", {
          name: /^(Steps and runs|Other task runs|References \(|Referenced by \()/,
        });
        for (const turn of ["none", "90deg"]) {
          await expect(folds, `the folds of ${path}`).toHaveText([...words]);
          for (const fold of await folds.all()) {
            const where = `${await fold.textContent()} on ${path} at ${width} px, turned ${turn}`;
            await expect(fold.locator("svg"), where).toHaveCSS("rotate", turn);
            const face = await fold.boundingBox();
            const mark = await fold.locator("svg").boundingBox();
            const label = fold.locator("> span");
            const lines = (await label.count()) === 0 ? null : await label.boundingBox();
            expect(face?.height, where).toBeCloseTo(Math.max(height, lines?.height ?? 0), 1);
            expect((mark?.x ?? 0) - (face?.x ?? 0), `the triangle of ${where}`).toBeCloseTo(0, 1);
          }
          await expectClearPresses(folds, `on ${path} at ${width} px, turned ${turn}`);
          if (turn === "none") for (const fold of await folds.all()) await fold.tap();
        }
      }
      await page.goto(`/issues/${unplanned.key}/plan`);
      const runs = page.getByRole("button", { exact: true, name: "Other task runs" });
      await runs.tap();
      const line = page.getByText("Experiment planning: variant b", { exact: true });
      await expect
        .poll(async () => {
          const [words, fold] = [await line.boundingBox(), await runs.boundingBox()];
          return (fold?.y ?? 0) - (words?.y ?? 0) - (words?.height ?? 0);
        }, `px from the experiment's line to the fold under it at ${width} px`)
        .toBeCloseTo(16, 1);
    } finally {
      await context.close();
    }
  });
}

for (const action of ["scrolls away", "goes Back to Plan"]) {
  // SLOW(>=2s): Hold the document until the saved run opens and the reader leaves it.
  test(`a late Plan document keeps the reader's place after the reader ${action} @phone`, async ({
    page,
  }) => {
    const { issue } = await historicalTask();
    const width = page.viewportSize()?.width ?? 1280;
    await page.setViewportSize({ width, height: 480 });
    const plan = viewPanel(page, "Plan");
    const title = page.getByRole("heading", { name: issue.title, exact: true });
    const old = plan.getByRole("table", { name: "Steps of task old-task" });
    const text = await holdPlanText(page);
    try {
      await page.goto(`/issues/${issue.key}/plan`);
      await expect.poll(text.reads).toBeGreaterThan(0);
      await expect(title).toBeInViewport();
      if (action === "goes Back to Plan") {
        // Browser restoration could put the title back after an unwanted scroll.
        await page.evaluate(() => {
          history.scrollRestoration = "manual";
        });
      }
      await navigateInApp(page, `/issues/${issue.key}/plan?task=old-task`);
      await expect(old).toBeInViewport();
      await expect(title).not.toBeInViewport();
      await page.mouse.move(width / 2, 300);
      await page.mouse.wheel(0, -2000);
      await expect(title).toBeInViewport();
      if (action === "goes Back to Plan") {
        await page.goBack();
        await expect(page).toHaveURL(/\/plan$/);
        await expect(old).toBeVisible();
        await expect.soft(title, "Back scrolled to the unaddressed disclosure").toBeInViewport();
      } else {
        await expect(page).toHaveURL(/\/plan\?task=old-task$/);
      }
    } finally {
      text.release();
    }
    const editor = plan.getByRole("article", { name: "Document", exact: true });
    await expect(editor).toContainText("No answered ask is drawn");
    await expect(old).toBeVisible();
    await expect(title, "the late document scrolled away from the title").toBeInViewport();
    await expect(old).not.toBeInViewport();
  });
}

async function delayedCurrentSteps(page: Page, action: "back" | "scroll" | "stay") {
  // Wrap the planned steps so the first row needs the final scroll even on a phone.
  const { issue, run } = await historicalTask(
    action === "stay" ? ["reviewer", "implementer", "tester", "reviewer", "merger"] : undefined
  );
  await putStep(issue.key, crypto.randomUUID(), {
    ...run,
    ended_at: at("10:50"),
    role: "reviewer",
    started_at: at("10:45"),
    task: "t2",
    type: "review",
  });
  const steps = Promise.withResolvers<void>();
  let reads = 0;
  await page.route(`**/api/v1/issues/${issue.key}/steps`, async (route) => {
    reads += 1;
    await steps.promise;
    await route.continue();
  });
  const plan = viewPanel(page, "Plan");
  const task = plan.locator('[data-plan-task="t2"]');
  const loading = task.getByText("Loading steps…", { exact: true });
  const title = page.getByRole("heading", { name: issue.title, exact: true });
  const edit = page.getByRole("button", { name: "Edit title", exact: true });
  try {
    await page.goto(`/issues/${issue.key}/plan`);
    const editor = plan.getByRole("article", { name: "Document", exact: true });
    await expect(editor).toContainText("No answered ask is drawn");
    await expect(title).toBeInViewport({ ratio: 1 });
    await page.evaluate(() => {
      history.scrollRestoration = "manual";
    });
    await navigateInApp(page, `/issues/${issue.key}/plan?task=t2`);
    await expect(page).toHaveURL(/\/plan\?task=t2$/);
    await expect.poll(() => reads).toBeGreaterThan(0);
    await expect(loading).toBeVisible();
    await expect(task.getByText("Steps and runs", { exact: true })).toBeInViewport();
    await expect(title).not.toBeInViewport();
    if (action === "back") {
      await page.goBack();
      await expect(page).toHaveURL(/\/plan$/);
      await expect(loading).toBeVisible();
    }
    if (action !== "stay") {
      await page.mouse.move((page.viewportSize()?.width ?? 1280) / 2, 300);
      await page.mouse.wheel(0, -5000);
      await expect(title).toBeInViewport({ ratio: 1 });
      await edit.focus();
      await page.keyboard.press("Tab");
      await expect(edit).not.toBeFocused();
      await page.keyboard.press("Shift+Tab");
      await expect(edit).toBeFocused();
      await expect(loading).toBeVisible();
    }
  } finally {
    steps.resolve();
  }
  const table = task.getByRole("table", { name: "Steps of task t2" });
  await expect(table).toContainText("reviewer");
  await expect(page).toHaveURL(action === "back" ? /\/plan$/ : /\/plan\?task=t2$/);
  if (action === "stay") {
    await expect(table.locator("tbody tr").getByRole("cell").first()).toBeInViewport({ ratio: 1 });
    await expect(title).not.toBeInViewport();
    return;
  }
  await expect(edit).toBeFocused();
  await expect(title, "late Steps moved the reader away from the title").toBeInViewport({
    ratio: 1,
  });
  await expect(table).not.toBeInViewport();
}

// SLOW(>=2s): Wait for the Plan document and hold the current task's Steps across browser Back.
test("Back to Plan keeps the title in view when the current task's steps arrive @phone", async ({
  page,
}) => {
  await delayedCurrentSteps(page, "back");
});

// SLOW(>=2s): Hold the current task's Steps while the reader scrolls back to the title.
test("Late Steps keep the title in view when the reader scrolls away from t2 @phone", async ({
  page,
}) => {
  await delayedCurrentSteps(page, "scroll");
});

// SLOW(>=2s): Load the whole document before revealing the current task's delayed run.
test("Late Steps reveal the first cell when the reader stays on t2 @phone", async ({ page }) => {
  await delayedCurrentSteps(page, "stay");
});
