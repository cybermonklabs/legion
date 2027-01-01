import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const directories = useDispatchCliDirectories();
const session = "session-milestone";

describe.skipIf(!dispatchStackEnabled)("dispatch milestone against a running Dispatch", () => {
  let stack: DispatchStack | undefined;
  const { asPerson, createIssue, runAs, upload } = dispatchCliLive({
    stack: () => stack,
    session,
    person: "ada@example.com",
    spec: "# A plan to release an evaluation\n",
    directories,
  });
  beforeAll(async () => {
    useRowGuard(600_000);
    stack = await startDispatchStack({ work: directories.stack });
    await asPerson("POST", "/api/v2/projects", { key: "MILE", name: "Milestones" });
  }, 600_000);
  afterAll(async () => {
    await stack?.stop();
  }, 60_000);

  test("list, set, done, due and remove print the stored result", async () => {
    useRowGuard(120_000);
    const { key } = await createIssue("MILE", "Publish an evaluation");
    await upload(
      key,
      "plan.md",
      ":::plan_task{#evaluate}\nRun the evaluation.\n:::\n\n" +
        ":::plan_task{#review}\nReview its results.\n:::\n\n" +
        ":::plan_task{#publish}\nPublish the evaluation.\n:::\n"
    );
    const run = (verb: string, ...flags: string[]) =>
      runAs(session, "milestone", [verb, "--issue", key, ...flags]);
    const id = ["--id", "first-eval"];
    async function prints(verb: string, what: string, ...flags: string[]) {
      const result = await run(verb, ...flags);
      expect(result.code, JSON.stringify(result)).toBe(0);
      expect(result.stdout).toContain(what);
      return result.stdout;
    }
    await prints("list", "No milestones");
    const badTask = await run("set", ...id, "--name", "First evaluation", "--task", "typo");
    expect(badTask.code).not.toBe(0);
    expect(badTask.stdout + badTask.stderr, JSON.stringify(badTask)).toContain(
      "Current task keys: evaluate"
    );
    await prints(
      "set",
      "Created first-eval First evaluation",
      ...id,
      "--name",
      "First evaluation",
      "--task",
      "evaluate",
      "--task",
      "review",
      "--task",
      "publish"
    );
    const handoff = ["--id", "handoff", "--name", "Evaluation handoff", "--task", "review"];
    const conflict = await run("set", ...handoff);
    expect(conflict.code).toBe(1);
    expect(conflict.stdout + conflict.stderr).toContain(
      "First set that milestone's --task list without it"
    );
    const updated = await prints("set", "Updated first-eval", ...id, "--task", "evaluate");
    expect(updated).toContain("dropped: review, publish");
    await prints("set", "Created handoff Evaluation handoff", ...handoff);
    const replaced = await asPerson<{ milestones: { id: string; tasks: string[] }[] }>(
      "GET",
      `/api/v2/issues/${key}?include=milestones`
    );
    expect(replaced.milestones.find((row) => row.id === "first-eval")?.tasks).toEqual(["evaluate"]);
    await prints("done", "done", ...id);
    await prints("due", "2030-04-05", ...id, "--due-date", "2030-04-05");
    const listed = await prints("list", "first-eval");
    expect(listed).toContain("First evaluation");
    expect(listed).toContain("2030-04-05");
    expect(listed).toContain("evaluate");
    await prints("remove", "Removed first-eval First evaluation", ...id);
    await prints("remove", "Removed handoff Evaluation handoff", "--id", "handoff");
    await prints("list", "No milestones");
    const remaining = await asPerson<{ milestones: unknown[] }>(
      "GET",
      `/api/v2/issues/${key}?include=milestones`
    );
    expect(remaining.milestones).toEqual([]);
  }, 120_000);

  test("reopen clears a milestone's completion", async () => {
    useRowGuard(120_000);
    const { key } = await createIssue("MILE", "Recheck an evaluation");
    const target = ["--issue", key, "--id", "first-eval"];
    const run = (verb: string, ...flags: string[]) =>
      runAs(session, "milestone", [verb, ...target, ...flags]);
    const created = await run("set", "--name", "First evaluation");
    expect(created.code, JSON.stringify(created)).toBe(0);
    const done = await run("done");
    expect(done.code, JSON.stringify(done)).toBe(0);
    expect(done.stdout).toContain("done at");
    const reopened = await run("reopen");
    expect(reopened.code, JSON.stringify(reopened)).toBe(0);
    expect(reopened.stdout).toContain("· open");
    const stored = await asPerson<{ milestones: { id: string; done_at: string | null }[] }>(
      "GET",
      `/api/v2/issues/${key}?include=milestones`
    );
    expect(stored.milestones.find((row) => row.id === "first-eval")?.done_at).toBeNull();
  }, 120_000);

  test("a missing milestone names the existing IDs and how to create one", async () => {
    useRowGuard(120_000);
    const { key } = await createIssue("MILE", "Check milestone spellings");
    const run = (verb: string, ...flags: string[]) =>
      runAs(session, "milestone", [verb, "--issue", key, ...flags]);
    const seeded = await run("set", "--id", "first-eval", "--name", "First evaluation");
    expect(seeded.code, JSON.stringify(seeded)).toBe(0);
    const refused = await run("set", "--id", "first-eva", "--order", "3");
    expect(refused.code).toBe(1);
    expect(refused.stdout).toContain('no milestone "first-eva"');
    expect(refused.stdout).toContain("Existing milestone IDs: first-eval");
    expect(refused.stdout).toContain("--name");
    const remove = await run("remove", "--id", "first-eva");
    expect(remove.code).toBe(1);
    expect(remove.stdout).toContain("Existing milestone IDs: first-eval");
    expect(remove.stdout).not.toContain("--name");
    const created = await run("set", "--id", "first-eva", "--name", "Another evaluation");
    expect(created.code, JSON.stringify(created)).toBe(0);
    expect(created.stdout).toContain("Created first-eva Another evaluation");
  }, 120_000);

  test("a cleared deadline has no deadline setter line", async () => {
    useRowGuard(120_000);
    const { key } = await createIssue("MILE", "Clear a milestone deadline");
    const run = (verb: string, ...flags: string[]) =>
      runAs(session, "milestone", [verb, "--issue", key, "--id", "first-eval", ...flags]);
    const seeded = await run("set", "--name", "First evaluation");
    expect(seeded.code, JSON.stringify(seeded)).toBe(0);
    const due = await run("due", "--due-date", "2030-04-05");
    expect(due.code, JSON.stringify(due)).toBe(0);
    expect(due.stdout).toContain("deadline set by");
    const cleared = await run("due", "--due-date", "");
    expect(cleared.code, JSON.stringify(cleared)).toBe(0);
    expect(cleared.stdout).not.toContain("deadline set by");
  }, 120_000);
});
