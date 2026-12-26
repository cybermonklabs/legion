import { deepStrictEqual, equal, ok } from "node:assert/strict";
import { readFileSync } from "node:fs";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { createInterface } from "node:readline";
import {
  type FinishedIssue,
  type VerifiedCloseRecord,
  type VerifiedCloseState,
  VerifiedCloseStateSchema,
} from "@legion/contracts/dispatch-api-v2";
import {
  type BrowserContext,
  chromium,
  expect,
  type Locator,
  type Page,
  type Response,
} from "@playwright/test";
import { assertProtectedPull, type ProtectedPull } from "./composed-identity-pull";
import { watchLiveSockets } from "./live-socket-watch";

type Attempt = {
  id: string;
  task_key: string;
  previous_attempt?: string;
  decision?: string;
  current: boolean;
  pass_stands: boolean;
  delivered: boolean;
  launches: { number: number; session: string }[];
  report?: { id: string; run: string; session: string; summary: string; commit: string };
};

type Receipt = NonNullable<Attempt["report"]>;

type Workflow = {
  issue: string;
  open: boolean;
  attempts: Attempt[];
  checks: {
    repository: string;
    head: string;
    current: boolean;
    checks: { id: string; state: string; reason: string }[];
  }[];
  pull_requests?: ProtectedPull[];
  children?: { task_key: string; workflow: Workflow }[];
};

type StepsRead = { issue: string; tasks: unknown[]; task_workflow?: Workflow };

type VisibleAttempts = {
  child: string;
  workTask: string;
  reviewTask: string;
  first: string;
  failed: string;
  replacement: string;
};

type PendingIdentity = VisibleAttempts & {
  parent: string;
  parentTask: string;
  workKey: string;
  repository: string;
  merge: string;
  check: string;
  close?: VerifiedCloseRecord;
  pull?: ProtectedPull;
};

type ChildLink = Pick<PendingIdentity, "parent" | "parentTask" | "child">;
type WorkerLaunch = { attempt: string; task: string; launch: number; session: string };
type LiveIdentity = ChildLink &
  Pick<PendingIdentity, "workTask" | "reviewTask" | "check"> & { original: WorkerLaunch };
type PendingReadback = Pick<PendingIdentity, "repository" | "merge" | "pull"> & {
  close: VerifiedCloseRecord;
  check_basis: {
    block_id: string;
    issue_key: string;
    pass_stands: { answer: string; reason: string };
  };
  blockers: VerifiedCloseState["blockers"];
  attempts: Attempt[];
};

type IdentityObservations = {
  first: string;
  failed: string;
  replacement: string;
  pendingReads: VerifiedCloseState[];
  pendingRequest: VerifiedCloseRecord;
  check: PendingReadback["check_basis"];
};

type DirectChild = {
  workflow: Pick<Workflow, "issue" | "open" | "attempts">;
  workTask: string;
  reviewTask: string;
  replacement: string;
};

type LegacyDelivery = {
  project: string;
  issue: string;
  title: string;
  durationSeconds: number;
  attempts: number;
  failures: number;
  fixes: number;
  rating: number;
  reason: string;
};

const legacyMismatch = "child Steps lost the canonical replacement attempt under legacy progress";

function stepsPath(issue: string): string {
  return `/api/v1/issues/${encodeURIComponent(issue)}/steps`;
}

function stepsResponse(issue: string): (response: Response) => boolean {
  return (response) =>
    new URL(response.url()).pathname === stepsPath(issue) && response.request().method() === "GET";
}

function pendingCheckBlocker(state: Pick<VerifiedCloseState, "blockers">) {
  return state.blockers.find(({ rule }) => rule === "CLOSE_CHECK_PENDING");
}

async function waitForPendingClose(page: Page, issue: string, check: string) {
  const path = `/api/v2/issues/${encodeURIComponent(issue)}/close`;
  const response = await page.waitForResponse(async (response) => {
    if (
      new URL(response.url()).pathname !== path ||
      response.request().method() !== "GET" ||
      !response.ok()
    )
      return false;
    const state = VerifiedCloseStateSchema.parse(await response.json());
    return (
      state.issue === issue &&
      state.state === "open" &&
      pendingCheckBlocker(state)?.keys.includes(check) === true
    );
  });
  return VerifiedCloseStateSchema.parse(await response.json());
}

function observePendingRefusals(page: Page, issue: string) {
  const path = `/api/v2/issues/${encodeURIComponent(issue)}/close`;
  const requests = new Map<string, VerifiedCloseRecord>();
  page.on("response", async (response) => {
    if (
      new URL(response.url()).pathname !== path ||
      response.request().method() !== "GET" ||
      !response.ok()
    )
      return;
    const parsed = VerifiedCloseStateSchema.safeParse(await response.json().catch(() => undefined));
    if (!parsed.success || parsed.data.issue !== issue || parsed.data.state !== "open") return;
    const request = parsed.data.request;
    if (
      request?.issue === issue &&
      request.outcome === "refused" &&
      request.code === "CLOSE_CHECK_PENDING"
    ) {
      requests.set(request.request_id, request);
    }
  });
  return requests;
}

async function verifyDisplayedRefusal(
  card: Locator,
  expected: VerifiedCloseRecord,
  requests: ReadonlyMap<string, VerifiedCloseRecord>,
  check: string
) {
  const latest = card.getByRole("region", { name: "Latest close request", exact: true });
  await expect(latest).toContainText("Refused");
  await expect(latest).toContainText("CLOSE_CHECK_PENDING");
  let displayed: VerifiedCloseRecord | undefined;
  await expect
    .poll(async () => {
      const text = (await latest.textContent()) ?? "";
      displayed = [...requests.values()].find(
        (request) =>
          request.actor.kind === expected.actor.kind &&
          request.actor.id === expected.actor.id &&
          request.reason.includes(check) &&
          text.includes(request.request_id) &&
          text.includes(`Revision ${request.revision} (expected ${request.expected_revision})`) &&
          text.includes(request.reason)
      );
      return displayed?.request_id;
    })
    .toBeTruthy();
  ok(displayed, "the card must render a pending refusal from its own authorized close response");
  return displayed;
}

async function readSteps(response: Response, issue: string): Promise<StepsRead> {
  if (!response.ok()) throw new Error(`${stepsPath(issue)} returned ${response.status()}`);
  const read: StepsRead = await response.json();
  equal(read.issue, issue);
  ok(Array.isArray(read.tasks), `missing legacy task list for ${issue}`);
  return read;
}

function attemptOf(workflow: Pick<Workflow, "issue" | "attempts">, id: string) {
  const rows = workflow.attempts.filter((attempt) => attempt.id === id);
  equal(rows.length, 1, `expected one attempt ${id} in ${workflow.issue}`);
  const attempt = rows[0];
  ok(attempt);
  return attempt;
}

function readAttempt(workflow: Pick<Workflow, "issue" | "attempts">, id: string) {
  const attempt = attemptOf(workflow, id);
  ok(attempt?.report, `attempt ${id} has no recorded report`);
  equal(attempt.report.run, id);
  equal(attempt.launches.length, 1, `attempt ${id} must identify one confirmed launch`);
  equal(attempt.launches[0]?.session, attempt.report.session);
  return { ...attempt, report: attempt.report };
}

async function openChild(parent: Page, fixture: ChildLink): Promise<StepsRead> {
  const workflow = parent.getByRole("region", { name: `Workflow ${fixture.parent}`, exact: true });
  const boundTask = workflow.getByRole("region", {
    name: `Task ${fixture.parentTask}`,
    exact: true,
  });
  const child = `/issues/${encodeURIComponent(fixture.child)}/steps`;
  const link = boundTask.getByRole("link", { name: `Open ${fixture.child} Steps`, exact: true });
  await expect(link).toHaveAttribute("href", child);
  const [response] = await Promise.all([
    parent.waitForResponse(stepsResponse(fixture.child)),
    link.click(),
  ]);
  await expect(parent).toHaveURL((url) => url.pathname === child);
  await expect(parent.getByRole("tab", { name: "Steps", exact: true })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  return readSteps(response, fixture.child);
}

function checkPending(workflow: Workflow, fixture: PendingIdentity) {
  const checks = workflow.checks
    .filter(
      ({ head, repository, current }) =>
        current && head === fixture.merge && repository === fixture.repository
    )
    .flatMap((set) => set.checks)
    .filter((check) => check.id === fixture.check);
  equal(checks.length, 1, `expected one current ${fixture.check} result at ${fixture.merge}`);
  equal(checks[0]?.state, "no");
  equal(checks[0]?.reason, "no_result");
  return checks[0];
}

async function verifyChild(
  page: Page,
  fixture: PendingIdentity,
  received: StepsRead,
  expected: Workflow
) {
  const workflow = page.getByRole("region", { name: `Workflow ${fixture.child}`, exact: true });
  const replacement = readAttempt(expected, fixture.replacement);
  await expect(
    workflow.getByRole("article", { name: `Attempt ${replacement.id}`, exact: true }),
    legacyMismatch
  ).toBeVisible();
  const actual = received.task_workflow;
  ok(actual, "child Steps did not read the canonical workflow");
  equal(actual.issue, fixture.child);
  equal(actual.open, expected.open);
  for (const id of [fixture.first, fixture.failed, fixture.replacement]) {
    deepStrictEqual(readAttempt(actual, id), readAttempt(expected, id));
  }
  if (fixture.close === undefined) {
    deepStrictEqual(checkPending(actual, fixture), checkPending(expected, fixture));
  }
  await verifyVisibleWorkflow(page, fixture, actual);
}

async function verifyVisibleReceipt(attempt: Locator, report: Receipt) {
  const receipt = attempt.getByRole("article", { name: `Report ${report.id}`, exact: true });
  await expect(receipt).toContainText(report.summary);
  await expect(receipt.getByTitle(report.commit, { exact: true })).toBeVisible();
}

async function verifyVisibleAttempts(
  page: Page,
  fixture: VisibleAttempts,
  workflow: Pick<Workflow, "issue" | "attempts">,
  closed = false
) {
  const source = page.getByRole("region", { name: `Workflow ${fixture.child}`, exact: true });
  const work = source.getByRole("region", { name: `Task ${fixture.workTask}`, exact: true });
  const review = source.getByRole("region", { name: `Task ${fixture.reviewTask}`, exact: true });
  const first = work.getByRole("article", { name: `Attempt ${fixture.first}`, exact: true });
  const failed = review.getByRole("article", { name: `Attempt ${fixture.failed}`, exact: true });
  const replacement = work.getByRole("article", {
    name: `Attempt ${fixture.replacement}`,
    exact: true,
  });
  // A later refresh can retire the launch after the response that first showed the close.
  const replacementLabel = closed ? /^(Current|Earlier) attempt$/u : "Current attempt";
  for (const [locator, id, label] of [
    [first, fixture.first, "Replaced attempt"],
    [failed, fixture.failed, "Failed"],
    [replacement, fixture.replacement, replacementLabel],
  ] as const) {
    const { report } = readAttempt(workflow, id);
    await expect(locator.getByText(label, { exact: true })).toBeVisible();
    await verifyVisibleReceipt(locator, report);
  }
  if (!closed) {
    await expect(work.getByText("Work ready", { exact: true })).toBeVisible();
  }
  return { source, replacement };
}

async function verifyVisibleWorkflow(page: Page, fixture: PendingIdentity, workflow: Workflow) {
  const { source, replacement } = await verifyVisibleAttempts(page, fixture, workflow);
  await expect(replacement.getByText("Delivered", { exact: true })).toBeVisible();
  const evidence = source.locator("details").filter({
    has: page.getByText("Checks and delivery", { exact: true }),
  });
  await evidence.getByText("Checks and delivery", { exact: true }).click();
  if (fixture.pull !== undefined) {
    const pull = fixture.pull;
    assertProtectedPull(workflow.pull_requests ?? [], pull);
    const delivery = evidence.getByRole("listitem").filter({
      has: page.getByRole("link", { name: `${pull.repository}#${pull.number}`, exact: true }),
    });
    await expect(delivery).toHaveCount(1);
    await expect(delivery).toContainText("merged");
    await expect(delivery.getByTitle(pull.head, { exact: true }).first()).toBeVisible();
    await expect(delivery.getByTitle(pull.merge, { exact: true }).last()).toBeVisible();
    return;
  }
  const check = evidence.getByRole("listitem").filter({
    has: page.getByTitle(fixture.merge, { exact: true }),
    hasText: fixture.check,
  });
  await expect(check).toHaveCount(1);
  await expect(check).toContainText("no (no_result)");
}

async function verifyCloseCard(
  page: Page,
  fixture: PendingIdentity,
  issue: "parent" | "child",
  parentOpen = true
) {
  const request = fixture.close;
  if (request === undefined) return;
  const closed = request.outcome === "closed";
  const card = page.getByRole("region", { name: "Verified close", exact: true });
  if (issue === "parent") {
    const status = parentOpen ? /^Open$/u : /^Closed(?: with(?:out)? verification)?$/u;
    await expect(card.getByText(status)).toBeVisible();
    const blocker = card.getByRole("listitem").filter({ hasText: /CLOSE_CHILD_OPEN/u });
    if (closed) await expect(blocker).toHaveCount(0);
    else await expect(blocker).toContainText(fixture.child);
    if (!closed) {
      const nested = page.getByRole("region", { name: `Workflow ${fixture.child}`, exact: true });
      const pending = nested.getByRole("region", { name: "Verification pending", exact: true });
      await expect(pending.getByText(fixture.check, { exact: true })).toBeVisible();
      await expect(pending.getByRole("listitem")).toHaveCount(1);
      await expect(card.getByText(fixture.check)).toHaveCount(0);
    }
    return;
  }
  await expect(
    card.getByText(closed ? "Closed with verification" : "Open", { exact: true })
  ).toBeVisible();
  const latest = card.getByRole("region", { name: "Latest close request", exact: true });
  await expect(latest).toContainText(request.request_id);
  await expect(latest).toContainText(
    `Revision ${request.revision} (expected ${request.expected_revision})`
  );
  if (closed) {
    await expect(latest.getByText("Accepted", { exact: true })).toBeVisible();
  } else {
    await expect(latest).toContainText("Refused");
    await expect(latest).toContainText("CLOSE_CHECK_PENDING");
    await expect(latest).toContainText(request.reason);
    await expect(
      card.getByRole("listitem").filter({ hasText: /CLOSE_CHECK_PENDING/u })
    ).toContainText(fixture.check);
  }
}

async function run(base: string, fixture: PendingIdentity, output: string, storageState?: string) {
  ok(fixture.parent && fixture.child && fixture.parent !== fixture.child);
  ok(fixture.parentTask && fixture.workTask && fixture.reviewTask && fixture.workKey);
  ok(fixture.first && fixture.failed && fixture.replacement && fixture.check);
  ok(fixture.repository && /^[0-9a-f]{40}$/u.test(fixture.merge));
  equal(new Set([fixture.first, fixture.failed, fixture.replacement]).size, 3);
  const closed = fixture.close?.outcome === "closed";
  if (fixture.close !== undefined) {
    equal(fixture.close.issue, fixture.child);
    ok(fixture.close.request_id && (closed || fixture.close.outcome === "refused"));
    ok(fixture.pull?.protected && fixture.pull.state === "merged");
    equal(fixture.pull.repository, fixture.repository);
    equal(fixture.pull.merge, fixture.merge);
  }
  const origin = new URL(base);
  const contextOptions = storageState
    ? { storageState }
    : { extraHTTPHeaders: { "X-Dispatch-User": "smoke" } };
  if (!storageState)
    equal(origin.hostname, "127.0.0.1", "use a browser storage-state file for a preview");
  await mkdir(output, { recursive: true });
  const browser = await chromium.launch();
  try {
    const context = await browser.newContext({ baseURL: origin.origin, ...contextOptions });
    const page = await context.newPage();
    const [parentRead] = await Promise.all([
      page.waitForResponse(stepsResponse(fixture.parent)),
      page.goto(`/issues/${encodeURIComponent(fixture.parent)}/steps`),
    ]);
    const parent = (await readSteps(parentRead, fixture.parent)).task_workflow;
    ok(parent && parent.issue === fixture.parent);
    if (!closed) equal(parent.open, true);
    const children = parent.children ?? [];
    equal(children.length, 1);
    const expected = children[0]?.workflow;
    ok(expected && expected.issue === fixture.child);
    equal(expected.open, !closed);
    const first = readAttempt(expected, fixture.first);
    const failed = readAttempt(expected, fixture.failed);
    const replacement = readAttempt(expected, fixture.replacement);
    equal(first.task_key, fixture.workKey);
    equal(replacement.task_key, fixture.workKey);
    equal(replacement.previous_attempt, first.id);
    equal(failed.decision, "fail");
    equal(first.current, false);
    ok(replacement.current && replacement.pass_stands && replacement.delivered);
    const pending = fixture.close === undefined ? checkPending(expected, fixture) : undefined;
    await verifyVisibleWorkflow(page, fixture, expected);
    await verifyCloseCard(page, fixture, "parent", parent.open);
    const suffix = closed ? "-verified" : "";
    await page.screenshot({ path: join(output, `identity-parent${suffix}.png`), fullPage: true });

    const rejectedLegacy = closed
      ? undefined
      : await checkLegacyChild(context, fixture, expected, output);

    await verifyChild(page, fixture, await openChild(page, fixture), expected);
    await verifyCloseCard(page, fixture, "child");
    await page.screenshot({ path: join(output, `identity-child${suffix}.png`), fullPage: true });
    console.log(
      JSON.stringify({
        parent: fixture.parent,
        child: fixture.child,
        first,
        failed,
        replacement,
        repository: fixture.repository,
        merge: fixture.merge,
        pending,
        close: fixture.close,
        rejectedLegacy,
      })
    );
  } finally {
    await browser.close();
  }
}

async function nextObservation<T>(input: AsyncIterator<string>): Promise<T> {
  const line = await input.next();
  ok(!line.done, "the real Dispatch driver ended before the next write");
  return JSON.parse(line.value);
}

function workflowFor(read: StepsRead, child: string) {
  const workflow = read.task_workflow;
  if (read.issue === child) return workflow;
  return workflow?.children?.find(({ workflow }) => workflow?.issue === child)?.workflow;
}

async function waitForWorkflow(
  page: Page,
  issue: string,
  child: string,
  matches: (workflow: Workflow) => boolean
) {
  const response = await page.waitForResponse(async (response) => {
    if (!stepsResponse(issue)(response)) return false;
    const workflow = workflowFor(await readSteps(response, issue), child);
    return workflow?.issue === child && matches(workflow);
  });
  const read = await readSteps(response, issue);
  const workflow = workflowFor(read, child);
  ok(workflow);
  return { read, workflow };
}

function visibleAttempt(page: Page, child: string, task: string, attempt: string) {
  return page
    .getByRole("region", { name: `Workflow ${child}`, exact: true })
    .getByRole("region", { name: `Task ${task}`, exact: true })
    .getByRole("article", { name: `Attempt ${attempt}`, exact: true });
}

function verifyLaunch(workflow: Workflow, launch: WorkerLaunch) {
  const attempt = attemptOf(workflow, launch.attempt);
  ok(attempt.current);
  equal(attempt.task_key, launch.task);
  equal(attempt.launches.length, 1);
  equal(attempt.launches[0]?.number, launch.launch);
  equal(attempt.launches[0]?.session, launch.session);
  return attempt;
}

async function runLiveIdentity(
  base: string,
  initial: LiveIdentity,
  output: string,
  input: AsyncIterator<string>
) {
  const origin = new URL(base);
  equal(origin.hostname, "127.0.0.1", "live identity uses the scratch Dispatch");
  await mkdir(output, { recursive: true });
  const browser = await chromium.launch();
  try {
    const context = await browser.newContext({
      baseURL: origin.origin,
      extraHTTPHeaders: { "X-Dispatch-User": "smoke" },
    });
    const parent = await context.newPage();
    const child = await context.newPage();
    const pendingRefusals = observePendingRefusals(child, initial.child);
    const sides = [
      { page: parent, name: "parent" },
      { page: child, name: "child" },
    ];
    const parentPath = `/issues/${encodeURIComponent(initial.parent)}/steps`;
    const parentLive = watchLiveSockets(parent);
    const [parentResponse] = await Promise.all([
      parent.waitForResponse(stepsResponse(initial.parent)),
      expect.poll(() => parentLive.received).toContain("events_start"),
      parent.goto(parentPath),
    ]);
    const linkSourceLive = watchLiveSockets(child);
    await child.goto(parentPath);
    await expect.poll(() => linkSourceLive.received).toContain("events_start");
    const childLive = watchLiveSockets(child);
    const [childRead] = await Promise.all([
      openChild(child, initial),
      expect.poll(() => childLive.received).toContain("events_start"),
    ]);
    const parentRead = await readSteps(parentResponse, initial.parent);
    equal(parentRead.task_workflow?.children?.length, 1);
    for (const read of [parentRead, childRead]) {
      const workflow = workflowFor(read, initial.child);
      ok(workflow?.open && workflow.issue === initial.child);
      equal(verifyLaunch(workflow, initial.original).report, undefined);
      ok(!workflow.attempts.some(({ decision }) => decision === "fail"));
    }
    let navigations = 0;
    for (const { page } of sides) {
      page.on("framenavigated", (frame) => {
        if (frame === page.mainFrame()) navigations++;
      });
      const original = visibleAttempt(
        page,
        initial.child,
        initial.workTask,
        initial.original.attempt
      );
      await expect(original.getByText("Current attempt", { exact: true })).toBeVisible();
    }

    const watch = (matches: (workflow: Workflow) => boolean) =>
      Promise.all([
        waitForWorkflow(parent, initial.parent, initial.child, matches),
        waitForWorkflow(child, initial.child, initial.child, matches),
      ]);
    const first = initial.original.attempt;
    const failedReads = watch((workflow) =>
      workflow.attempts.some(({ decision }) => decision === "fail")
    );
    const replacementReads = watch((workflow) =>
      workflow.attempts.some((attempt) => attempt.previous_attempt === first && attempt.current)
    );
    console.log(JSON.stringify({ phase: "opened" }));
    const [failure, failures] = await Promise.all([nextObservation<Receipt>(input), failedReads]);
    for (const [index, { page, name }] of sides.entries()) {
      const read = failures[index];
      ok(read);
      const observed = readAttempt(read.workflow, failure.run);
      equal(observed.decision, "fail");
      verifyReceipt(observed.report, failure);
      const attempt = visibleAttempt(page, initial.child, initial.reviewTask, failure.run);
      await expect(attempt.getByText("Failed", { exact: true })).toBeVisible();
      await verifyVisibleReceipt(attempt, failure);
      await page.screenshot({ path: join(output, `identity-${name}-failed.png`), fullPage: true });
    }
    console.log(JSON.stringify({ phase: "failed" }));

    const [replacement, replacements] = await Promise.all([
      nextObservation<WorkerLaunch>(input),
      replacementReads,
    ]);
    equal(replacement.task, initial.original.task);
    for (const [index, { page, name }] of sides.entries()) {
      const read = replacements[index];
      ok(read);
      const attempt = attemptOf(read.workflow, replacement.attempt);
      ok(attempt.current);
      equal(attempt.task_key, replacement.task);
      equal(attempt.previous_attempt, first);
      equal(attempt.report, undefined);
      equal(attemptOf(read.workflow, first).current, false);
      const visible = visibleAttempt(page, initial.child, initial.workTask, replacement.attempt);
      await expect(visible.getByText("Current attempt", { exact: true })).toBeVisible();
      await expect(visible.getByText("Delivered", { exact: true })).toHaveCount(0);
      const original = visibleAttempt(page, initial.child, initial.workTask, first);
      await expect(original.getByText("Replaced attempt", { exact: true })).toBeVisible();
      await page.screenshot({
        path: join(output, `identity-${name}-replacement.png`),
        fullPage: true,
      });
    }

    const deliveredReads = watch((workflow) =>
      workflow.attempts.some(({ id, delivered }) => id === replacement.attempt && delivered)
    );
    const pendingReads = Promise.all(
      sides.map(({ page }) => waitForPendingClose(page, initial.child, initial.check))
    );
    console.log(JSON.stringify({ phase: "replacement" }));
    const [pending, [nested, direct], closeReads] = await Promise.all([
      nextObservation<PendingReadback>(input),
      deliveredReads,
      pendingReads,
    ]);
    const fixture: PendingIdentity = {
      ...initial,
      ...pending,
      workKey: replacement.task,
      first,
      failed: failure.run,
      replacement: replacement.attempt,
    };
    ok(/^[0-9a-f]{40}$/u.test(fixture.merge));
    equal(fixture.pull?.repository, fixture.repository);
    equal(fixture.pull?.merge, fixture.merge);
    equal(pending.close.issue, fixture.child);
    equal(new Set([fixture.first, fixture.failed, fixture.replacement]).size, 3);
    const blocker = pendingCheckBlocker(pending);
    deepStrictEqual(blocker?.keys, [fixture.check]);
    equal(pending.check_basis.block_id, fixture.check);
    equal(pending.check_basis.issue_key, fixture.child);
    equal(pending.check_basis.pass_stands.answer, "unknown");
    equal(pending.check_basis.pass_stands.reason, "no_result_from_deploy");
    for (const close of closeReads) deepStrictEqual(pendingCheckBlocker(close), blocker);
    equal(pending.close.outcome, "refused");
    equal(pending.close.code, "CLOSE_CHECK_PENDING");

    await verifyVisibleWorkflow(parent, fixture, nested.workflow);
    await verifyChild(child, fixture, direct.read, nested.workflow);
    await verifyCloseCard(parent, fixture, "parent", nested.read.task_workflow?.open);
    const childClose = child.getByRole("region", { name: "Verified close", exact: true });
    await expect(childClose.getByText("Open", { exact: true })).toBeVisible();
    await expect(
      childClose.getByRole("listitem").filter({
        hasText: `CLOSE_CHECK_PENDING · Count 1 · ${fixture.check}`,
      })
    ).toBeVisible();
    const pendingRequest = await verifyDisplayedRefusal(
      childClose,
      pending.close,
      pendingRefusals,
      fixture.check
    );
    for (const [page, workflow] of [
      [parent, nested.workflow],
      [child, direct.workflow],
    ] as const) {
      await verifySignedAttempts(page, workflow, pending.attempts);
    }
    for (const { page, name } of sides) {
      await page.screenshot({ path: join(output, `identity-${name}.png`), fullPage: true });
    }
    await checkLegacyChild(context, fixture, nested.workflow, output);
    await observeLiveClose(
      parent,
      child,
      fixture,
      nested.workflow,
      output,
      input,
      () => navigations,
      {
        first,
        failed: failure.run,
        replacement: replacement.attempt,
        pendingReads: closeReads,
        pendingRequest,
        check: pending.check_basis,
      }
    );
  } finally {
    await browser.close();
  }
}

function verifyReceipt(observed: Receipt, expected: Receipt) {
  for (const field of ["id", "run", "session", "summary", "commit"] as const) {
    equal(observed[field], expected[field]);
  }
}

async function verifySignedAttempts(page: Page, workflow: Workflow, expected: Attempt[]) {
  equal(expected.length, 4);
  const keys = new Set(expected.map(({ task_key }) => task_key));
  equal(workflow.attempts.filter(({ task_key }) => keys.has(task_key)).length, expected.length);
  const issue = workflow.issue;
  const source = page.getByRole("region", { name: `Workflow ${issue}`, exact: true });
  for (const recorded of expected) {
    const observed = readAttempt(workflow, recorded.id);
    const authored = readAttempt({ issue, attempts: expected }, recorded.id);
    equal(observed.task_key, authored.task_key);
    equal(observed.previous_attempt ?? "", authored.previous_attempt ?? "");
    verifyReceipt(observed.report, authored.report);
    const match = { name: `Attempt ${recorded.id}`, exact: true };
    await expect(page.getByRole("article", match)).toHaveCount(1);
    await verifyVisibleReceipt(source.getByRole("article", match), authored.report);
  }
}

async function observeLiveClose(
  parent: Page,
  child: Page,
  fixture: PendingIdentity,
  expected: Workflow,
  output: string,
  input: AsyncIterator<string>,
  navigationCount: () => number,
  observations: IdentityObservations
) {
  const parentRefresh = waitForWorkflow(parent, fixture.parent, fixture.child, ({ open }) => !open);
  const childRefresh = waitForWorkflow(child, fixture.child, fixture.child, ({ open }) => !open);
  console.log(JSON.stringify({ phase: "pending" }));

  const refused = await nextObservation<VerifiedCloseRecord>(input);
  equal(refused.issue, fixture.child);
  equal(refused.code, "CLOSE_CHECK_PENDING");
  ok(refused.request_id !== observations.pendingRequest.request_id);
  await child.evaluate(() =>
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }))
  );
  const closeCard = child.getByRole("region", { name: "Verified close", exact: true });
  const requestCard = closeCard.getByRole("region", { name: "Latest close request", exact: true });
  await expect(
    requestCard,
    "an open Steps page must show the second refusal before any new check result"
  ).toContainText(refused.request_id);
  await verifyCloseCard(child, { ...fixture, close: refused }, "child");
  equal(navigationCount(), 0);
  await writeFile(
    join(output, "identity-refusal-refreshed.json"),
    JSON.stringify({ request: refused, navigations: navigationCount() })
  );
  console.log(JSON.stringify({ phase: "refusal" }));

  const [closed, { workflow: parentView }, { workflow: childView }] = await Promise.all([
    nextObservation<{ close: VerifiedCloseRecord; result_id: string; parent_open: boolean }>(input),
    parentRefresh,
    childRefresh,
  ]);
  ok(closed.result_id);
  equal(closed.close.issue, fixture.child);
  equal(closed.close.outcome, "closed");
  const verified = { ...fixture, close: closed.close };
  const workKeys = new Set([fixture.workKey, readAttempt(expected, fixture.failed).task_key]);
  const originals = expected.attempts.filter((attempt) => workKeys.has(attempt.task_key));
  equal(originals.length, 4);
  for (const view of [parentView, childView]) {
    equal(
      view.attempts.filter((attempt) => workKeys.has(attempt.task_key)).length,
      originals.length
    );
    for (const original of originals) {
      const observed = readAttempt(view, original.id);
      ok(original.current || !observed.current, `closed work made ${original.id} current again`);
      deepStrictEqual({ ...observed, current: original.current }, original);
    }
  }
  await verifyCloseCard(parent, verified, "parent", closed.parent_open);
  const binding = parent
    .getByRole("region", { name: `Workflow ${fixture.parent}`, exact: true })
    .getByRole("region", { name: `Task ${fixture.parentTask}`, exact: true });
  await expect(
    binding.getByText(`Verified child close · ${fixture.child}`, { exact: true })
  ).toBeVisible();
  await expect(
    binding.getByRole("region", { name: "Verification pending", exact: true })
  ).toHaveCount(0);
  await verifyCloseCard(child, verified, "child");
  await expect(child.getByRole("listitem").filter({ hasText: "CLOSE_CHECK_PENDING" })).toHaveCount(
    0
  );
  const parentAttempts = await verifyVisibleAttempts(parent, verified, parentView, true);
  const childAttempts = await verifyVisibleAttempts(child, verified, childView, true);
  for (const { replacement } of [parentAttempts, childAttempts]) {
    await expect(replacement.getByText("Delivered", { exact: true })).toBeVisible();
  }
  const navigations = navigationCount();
  equal(navigations, 0, "a page navigated after the original observation");
  await parent.screenshot({ path: join(output, "identity-parent-verified.png"), fullPage: true });
  await child.screenshot({ path: join(output, "identity-child-verified.png"), fullPage: true });
  await writeFile(
    join(output, "identity-live-close-browser.json"),
    JSON.stringify(
      {
        parent: fixture.parent,
        child: fixture.child,
        navigations,
        result: closed.result_id,
        pending: fixture.close,
        observations,
        accepted: closed.close,
      },
      null,
      2
    )
  );
  console.log(JSON.stringify({ phase: "closed" }));
}

async function checkLegacyChild(
  context: BrowserContext,
  fixture: PendingIdentity,
  expected: Workflow,
  output: string
) {
  const page = await context.newPage();
  try {
    await page.route(
      (url) => url.pathname === stepsPath(fixture.child),
      async (route) => {
        const response = await route.fetch();
        const actual: StepsRead = await response.json();
        equal(actual.issue, fixture.child);
        ok(actual.task_workflow?.attempts.some((attempt) => attempt.id === fixture.replacement));
        await route.fulfill({ response, json: { issue: actual.issue, tasks: actual.tasks } });
      }
    );
    await page.goto(`/issues/${encodeURIComponent(fixture.parent)}/steps`);
    const legacy = await openChild(page, fixture);
    let rejected = false;
    try {
      await verifyChild(page, fixture, legacy, expected);
    } catch (error) {
      if (!(error instanceof Error) || !error.message.includes(legacyMismatch)) throw error;
      rejected = true;
    }
    ok(rejected, "the legacy child response passed the canonical attempt assertion");
    equal(legacy.task_workflow, undefined);
    await expect(
      page.getByRole("article", { name: `Attempt ${fixture.replacement}`, exact: true })
    ).toHaveCount(0);
    await expect(
      page.getByRole("region", { name: "Verification pending", exact: true })
    ).toHaveCount(0);
    await page.screenshot({ path: join(output, "identity-legacy-child.png"), fullPage: true });
    return rejected;
  } finally {
    await page.close();
  }
}

async function runDirectChild(page: Page, expected: DirectChild, output: string) {
  const child = expected.workflow.issue;
  const replacement = readAttempt(expected.workflow, expected.replacement);
  ok(child && replacement.previous_attempt && replacement.current && replacement.pass_stands);
  equal(replacement.delivered, false);
  const failures = expected.workflow.attempts.filter((attempt) => attempt.decision === "fail");
  equal(failures.length, 1);
  const failed = failures[0];
  ok(failed);
  const fixture = {
    child,
    workTask: expected.workTask,
    reviewTask: expected.reviewTask,
    first: replacement.previous_attempt,
    failed: failed.id,
    replacement: replacement.id,
  };
  const [response] = await Promise.all([
    page.waitForResponse(stepsResponse(child)),
    page.goto(`/issues/${encodeURIComponent(child)}/steps`),
  ]);
  const actual = (await readSteps(response, child)).task_workflow;
  ok(actual?.open && actual.issue === child);
  equal(actual.attempts.length, 3);
  for (const want of expected.workflow.attempts) {
    const observed = readAttempt(actual, want.id);
    const authored = readAttempt(expected.workflow, want.id);
    equal(observed.task_key, authored.task_key);
    equal(observed.previous_attempt ?? "", authored.previous_attempt ?? "");
    equal(observed.current, authored.current);
    equal(observed.decision ?? "", authored.decision ?? "");
    equal(observed.pass_stands, authored.pass_stands);
    equal(observed.delivered, authored.delivered);
    for (const field of ["id", "run", "session", "summary", "commit"] as const) {
      equal(observed.report[field], authored.report[field]);
    }
  }
  await expect(page.getByRole("tab", { name: "Steps", exact: true })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  const source = page.getByRole("region", { name: `Workflow ${child}`, exact: true });
  await expect(source.getByRole("article", { name: /^Attempt /u })).toHaveCount(3);
  const visible = await verifyVisibleAttempts(page, fixture, expected.workflow);
  await expect(visible.replacement.getByText("Delivered", { exact: true })).toHaveCount(0);
  await page.screenshot({ path: join(output, "identity-direct-child.png"), fullPage: true });
  await writeFile(
    join(output, "identity-direct-child-browser.json"),
    JSON.stringify({ issue: child, attempts: actual.attempts }, null, 2)
  );
  console.log(`Read ${actual.attempts.length} attempts in Chromium on ${child}`);
}

async function runLegacyDelivery(page: Page, expected: LegacyDelivery, output: string) {
  const project = encodeURIComponent(expected.project);
  const [response] = await Promise.all([
    page.waitForResponse(
      (answer) =>
        new URL(answer.url()).pathname === `/api/v2/projects/${project}/plans` &&
        answer.request().method() === "GET"
    ),
    page.goto(`/projects/${project}/delivery`),
  ]);
  ok(response.ok(), `project plans returned ${response.status()}`);
  const { items }: { items: FinishedIssue[] } = await response.json();
  equal(items.length, 1, "expected the one legacy issue walked to done");
  const row = items[0];
  ok(row);
  equal(row.issue, expected.issue);
  equal(row.title, expected.title);
  ok(row.closed_at && row.started_at && row.ended_at);
  equal(row.duration_seconds, expected.durationSeconds);
  equal(row.attempts, expected.attempts);
  equal(row.failures, expected.failures);
  equal(row.fixes, expected.fixes);
  const plan = row.plan;
  ok(plan);
  equal(plan.source, "default");
  ok(Array.isArray(plan.tasks));
  equal(plan.tasks.length, 1);
  const [task] = plan.tasks;
  ok(task?.steps?.length);
  ok(row.ratings);
  equal(row.ratings.length, 1);
  const [rating] = row.ratings;
  ok(rating);
  equal(rating.rating, expected.rating);
  equal(rating.reason, expected.reason);

  const table = page.getByRole("table", { name: "Finished issues", exact: true });
  const linkName = `${expected.issue} ${expected.title}`;
  const link = table.getByRole("link", { name: linkName, exact: true });
  const finished = table.getByRole("row").filter({
    has: page.getByRole("link", { name: linkName, exact: true }),
  });
  await expect(finished).toHaveCount(1);
  await expect(link).toHaveAttribute("href", `/issues/${encodeURIComponent(expected.issue)}`);
  const cells = finished.getByRole("cell");
  await expect(cells.nth(1)).toContainText("Default plan");
  await expect(cells.nth(1)).toContainText(`${task.id} (${task.steps.join(", ")})`);
  await expect(cells.nth(2)).toHaveText(/\d/u);
  await expect(cells.nth(3)).toHaveText(String(expected.attempts));
  await expect(cells.nth(4)).toHaveText(String(expected.failures));
  await expect(cells.nth(5)).toHaveText(String(expected.fixes));
  await expect(cells.nth(6)).toContainText(`${expected.rating}/5`);
  await expect(cells.nth(6)).toContainText(expected.reason);
  await page.screenshot({ path: join(output, "identity-legacy-delivery.png"), fullPage: true });
  await writeFile(
    join(output, "identity-legacy-delivery-browser.json"),
    JSON.stringify(row, null, 2)
  );
  console.log(
    `Read finished legacy issue ${expected.issue} in Chromium on ${expected.project} Delivery`
  );
}

async function runScratchBrowser(
  mode: "--direct-child" | "--legacy-delivery",
  base: string,
  output: string
) {
  const origin = new URL(base);
  equal(origin.hostname, "127.0.0.1", "the early readback uses the scratch Dispatch");
  const input = JSON.parse(readFileSync(0, "utf8"));
  await mkdir(output, { recursive: true });
  const browser = await chromium.launch();
  try {
    const page = await browser.newPage({
      baseURL: origin.origin,
      extraHTTPHeaders: { "X-Dispatch-User": "smoke" },
    });
    if (mode === "--direct-child") await runDirectChild(page, input, output);
    else await runLegacyDelivery(page, input, output);
  } finally {
    await browser.close();
  }
}

const [firstArg, secondArg, output, storageState] = process.argv.slice(2);
if (!firstArg || !secondArg || !output) {
  throw new Error(
    "usage: bun e2e/composed-identity.ts ORIGIN PENDING-IDENTITY.json EVIDENCE-DIR [STORAGE-STATE.json]"
  );
}
if (firstArg === "--direct-child" || firstArg === "--legacy-delivery") {
  await runScratchBrowser(firstArg, secondArg, output);
} else if (firstArg === "--verified-close") {
  const input: PendingIdentity = JSON.parse(readFileSync(0, "utf8"));
  ok(input.close, "verified close replay requires the request read from Dispatch");
  await run(secondArg, input, output);
} else if (firstArg === "--live-verified-close") {
  const lines = createInterface({ input: process.stdin });
  try {
    const iterator = lines[Symbol.asyncIterator]();
    const initial = await nextObservation<LiveIdentity>(iterator);
    await runLiveIdentity(secondArg, initial, output, iterator);
  } finally {
    lines.close();
  }
} else {
  await run(firstArg, JSON.parse(await readFile(secondArg, "utf8")), output, storageState);
}
