/** @stack real Dispatch commits the attempt and report that both existing issue tabs read. */
import { execFile } from "node:child_process";
import { mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { dirname } from "node:path";
import { promisify } from "node:util";
import { baseUrl, createIssue, createProject } from "./api";
import { sql } from "./psql";
import { expect, test } from "./test";

const run = promisify(execFile);
const broker = "e2e/acceptance/broker-session.ts";

test.afterEach(async ({ context: _context }, testInfo) => {
  for (const name of ["daemon", "work-views-implementer"]) {
    await rm(testInfo.outputPath(`${name}.key`), { force: true });
    await rm(testInfo.outputPath(`${name}.token`), { force: true });
  }
});

// SLOW(>=2s): real brokered writes on the Dispatch server, two live views and their screenshots.
test("parent Plan and child Steps track the same workflow and its attempts", async ({
  page,
  context,
}, testInfo) => {
  await createProject({ key: "WORK", name: "Engine work" });
  const parent = await createIssue({ project: "WORK", title: "Parent plan" });
  const child = await createIssue({ project: "WORK", title: "Child workflow", parent: parent.key });
  const subOwnerRequest = crypto.randomUUID();
  const request = crypto.randomUUID();
  const first = crypto.randomUUID();
  const second = crypto.randomUUID();
  await sql(
    `update issues set mode = 'a2', status = 'in_progress' where key in ('${parent.key}', '${child.key}')`,
    `insert into work_records (issue_key, record_revision) values ('${parent.key}', 1), ('${child.key}', 1)`,
    `insert into work_tasks (issue_key, task_id) values ('${parent.key}', 'subsystem'), ('${child.key}', 'original-build')`,
    `insert into work_session_requests (request_id, issue_key, task_id, role, sub_owner_issue) values
      ('${subOwnerRequest}', '${parent.key}', 'subsystem', 'architect', '${child.key}'),
      ('${request}', '${child.key}', 'original-build', 'implementer', null)`
  );

  const worker = "work-views-implementer";
  const credentials = new Map<string, [string, string]>();
  for (const actor of ["daemon", worker]) {
    const key = testInfo.outputPath(`${actor}.key`);
    const token = testInfo.outputPath(`${actor}.token`);
    await mkdir(dirname(key), { recursive: true });
    const mint =
      actor === "daemon"
        ? ["e2e/acceptance/writer-refusals-broker.ts", key, "WORK", "alice"]
        : [broker, "mint-named", key, actor, "alice", "WORK"];
    const { stdout } = await run("bun", mint);
    await writeFile(token, stdout, { mode: 0o600 });
    credentials.set(actor, [key, token]);
  }
  const revision = { run_epoch: 1, mode_epoch: 1, expected_revision: 1, authority_epoch: null };
  const send = async (actor: string, endpoint: string, input: object) => {
    const credential = credentials.get(actor);
    if (credential === undefined) throw new Error(`No fixture credential for ${actor}`);
    const out = testInfo.outputPath(`${crypto.randomUUID()}.response.json`);
    const { stdout } = await run("bun", [
      broker,
      "send",
      ...credential,
      "POST",
      `${baseUrl}/api/v2/issues/${child.key}/${endpoint}`,
      out,
      JSON.stringify(input),
    ]);
    expect(stdout.trim(), await readFile(out, "utf8")).toBe("200");
  };
  const fact = async (attempt: string, state: string) => {
    await send("daemon", "session-facts", {
      request_id: crypto.randomUUID(),
      ...revision,
      request_id_of_session: request,
      session_attempt: attempt,
      role: "implementer",
      state,
      session_id: worker,
      agent_key: "shared",
      cause: state,
      obligation: null,
    });
  };
  await fact(first, "running");
  await fact(first, "failed");
  await page.goto(`/issues/${parent.key}/plan`);
  const parentWork = page.getByRole("region", { name: `${parent.key} work record` });
  const parentView = parentWork.getByRole("region", { name: `${child.key} work record` });
  await expect(parentView.getByText(first, { exact: true })).toBeVisible();
  await expect(parentView.getByText("failed", { exact: true })).toBeVisible();
  const childPage = await context.newPage();
  await childPage.goto(`/issues/${parent.key}/plan`);
  await childPage.getByRole("link", { name: child.key, exact: true }).click();
  await expect(childPage).toHaveURL(new RegExp(`/issues/${child.key}/steps$`));
  const childView = childPage.getByRole("region", { name: `${child.key} work record` });
  await expect(childView.getByText(first, { exact: true })).toBeVisible();
  await fact(second, "running");
  await send(worker, "work-record/reports", {
    request_id: crypto.randomUUID(),
    ...revision,
    session_request_id: request,
    session_attempt: second,
    work_round: 1,
    outcome: "pass",
    round_id: null,
    summary: "The retry passed",
    attests: [],
    failed_tasks: [],
    rating: null,
    evidence: { start_commit: null, end_commit: null, link: null, pull_requests: [] },
  });
  for (const view of [parentView, childView]) {
    await expect(view.getByText("original-build", { exact: true })).toHaveCount(1);
    await expect(view.getByText(first, { exact: true })).toHaveCount(1);
    await expect(view.getByText(second, { exact: true })).toHaveCount(1);
    await expect(view.getByText("pass", { exact: true })).toBeVisible();
    await expect(view.getByText("No verification result recorded", { exact: true })).toBeVisible();
  }
  await page.screenshot({ path: testInfo.outputPath("parent-plan.png") });
  await childPage.screenshot({ path: testInfo.outputPath("child-steps.png") });
});
