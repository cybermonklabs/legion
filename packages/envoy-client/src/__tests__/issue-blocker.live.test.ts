import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  type DispatchRun,
  dispatchCliLive,
  useDispatchCliDirectories,
} from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PERSON = "ada@example.com";
const SESSION = "ses-blocker";
const ROW_GUARD_MS = 120_000;

interface Linked {
  readonly needs?: readonly string[] | null;
  readonly blocked_by?: readonly string[] | null;
}

interface RowIssues {
  readonly issue: string;
  readonly a: string;
  readonly b: string;
  readonly c: string;
}

type Linkable = "a" | "b" | "c";

function linksOf(what: string, linked: Linked): readonly string[] {
  const { needs, blocked_by } = linked;
  if (needs !== undefined && blocked_by !== undefined) {
    expect(blocked_by ?? [], `${what}: blocked_by beside needs`).toEqual(needs ?? []);
  }
  const links = needs === undefined ? blocked_by : needs;
  if (links === undefined) {
    throw new Error(`${what} carries neither needs nor blocked_by: ${JSON.stringify(linked)}`);
  }
  return links ?? [];
}

function printed(keys: readonly string[]): string {
  return keys.length === 0 ? "none" : [...keys].sort().join(", ");
}

function expectPrinted(run: DispatchRun, line: string): void {
  const shown = JSON.stringify(run);
  expect(run.code, shown).toBe(0);
  expect(run.stderr, shown).toBe("");
  const [first] = run.stdout.split("\n", 1);
  expect(first === line || first.startsWith(`${line} (not subscribed to `), shown).toBe(true);
}

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "dispatch issue blocker add and remove, run by the real CLI against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;

    const { asPerson, createIssue, runAs, upload } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: "# Design\n\nThe design, as it stands.\n",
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

    const read = (issue: string) => asPerson<Linked>("GET", `/api/v1/issues/${issue}`);

    async function rowIssues(project: string, held: readonly Linkable[]): Promise<RowIssues> {
      await asPerson("POST", "/api/v2/projects", { key: project, name: `${project} project` });
      const issue = (await createIssue(project, "The issue whose links change")).key;
      const a = (await createIssue(project, "Blocker A")).key;
      const b = (await createIssue(project, "Blocker B")).key;
      const c = (await createIssue(project, "Blocker C")).key;
      const issues = { issue, a, b, c };
      const links = held.map((name) => issues[name]);
      await asPerson("PATCH", `/api/v2/issues/${issue}`, { blocked_by: links });
      expect(linksOf(`${issue} as set up`, await read(issue))).toEqual([...links].sort());
      return issues;
    }

    function blocker(
      verb: "add" | "remove",
      issue: string,
      keys: readonly string[]
    ): Promise<DispatchRun> {
      const flags = keys.flatMap((key) => ["--blocked-by", key]);
      return runAs(SESSION, "issue", ["blocker", verb, "--issue", issue, ...flags]);
    }

    describe("dispatch issue blocker add on issue X blocked by A and B", () => {
      test(
        "add --blocked-by C exits 0, prints the list A, B, C and names C as added, and GET /api/v1/issues/X then gives the list A, B, C",
        async () => {
          const { issue: x, a, b, c } = await rowIssues("ADDC", ["a", "b"]);

          const run = await blocker("add", x, [c]);

          expectPrinted(run, `${x}: blocked by ${printed([a, b, c])}; added ${c}`);
          expect(linksOf(`GET ${x}`, await read(x))).toEqual([a, b, c].sort());
        },
        ROW_GUARD_MS
      );
    });

    describe("dispatch issue blocker remove on issue Y blocked by A, B and C", () => {
      test(
        "remove --blocked-by B exits 0, prints the list A, C and names B as removed, and GET /api/v1/issues/Y then gives the list A, C",
        async () => {
          const { issue: y, a, b, c } = await rowIssues("REMB", ["a", "b", "c"]);

          const run = await blocker("remove", y, [b]);

          expectPrinted(run, `${y}: blocked by ${printed([a, c])}; removed ${b}`);
          expect(linksOf(`GET ${y}`, await read(y))).toEqual([a, c].sort());
        },
        ROW_GUARD_MS
      );

      test(
        "remove --blocked-by A leaves no link",
        async () => {
          const { issue: y, a } = await rowIssues("REMA", ["a"]);

          const run = await blocker("remove", y, [a]);

          expect(run.code, JSON.stringify(run)).toBe(0);
          expect(linksOf(`GET ${y}`, await read(y))).toEqual([]);
        },
        ROW_GUARD_MS
      );
    });

    describe("dispatch milestone against a running Dispatch", () => {
      interface MilestoneState {
        readonly milestones: readonly MilestoneRead[];
      }

      const run = (key: string, verb: string, ...flags: string[]) =>
        runAs(SESSION, "milestone", [verb, "--issue", key, ...flags]);
      const id = ["--id", "first-eval"];
      const read = (key: string) =>
        asPerson<MilestoneState>("GET", `/api/v2/issues/${key}?include=milestones`);
      const seed = (
        key: string,
        milestones: Record<
          string,
          { name: string; tasks?: string[]; done?: boolean; due_date?: string }
        >
      ) => asPerson<MilestoneState>("PATCH", `/api/v2/issues/${key}`, { milestones });

      async function prints(key: string, verb: string, what: string, ...flags: string[]) {
        const result = await run(key, verb, ...flags);
        expect(result.code, JSON.stringify(result)).toBe(0);
        expect(result.stdout).toContain(what);
        return result.stdout;
      }

      test("list and set print the stored milestones and reject unknown or shared tasks", async () => {
        const { key } = await createIssue("MILE", "Publish an evaluation");
        await upload(
          key,
          "plan.md",
          ":::plan_task{#evaluate}\nRun the evaluation.\n:::\n\n" +
            ":::plan_task{#review}\nReview its results.\n:::\n\n" +
            ":::plan_task{#publish}\nPublish the evaluation.\n:::\n"
        );
        await prints(key, "list", "No milestones");
        const badTask = await run(
          key,
          "set",
          ...id,
          "--name",
          "First evaluation",
          "--task",
          "typo"
        );
        expect(badTask.code).not.toBe(0);
        expect(badTask.stdout + badTask.stderr, JSON.stringify(badTask)).toContain(
          "Current task keys: evaluate"
        );
        await prints(
          key,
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
        const conflict = await run(key, "set", ...handoff);
        expect(conflict.code).toBe(1);
        expect(conflict.stdout + conflict.stderr).toContain(
          "First set that milestone's --task list without it"
        );
        const updated = await prints(key, "set", "Updated first-eval", ...id, "--task", "evaluate");
        expect(updated).toContain("dropped: review, publish");
        await prints(key, "set", "Created handoff Evaluation handoff", ...handoff);
        const listed = await prints(key, "list", "first-eval");
        expect(listed).toContain("First evaluation");
        expect(listed).toContain("evaluate");
        expect((await read(key)).milestones.find((row) => row.id === "first-eval")?.tasks).toEqual([
          "evaluate",
        ]);
      }, 5_000);

      test("done, due and remove print the stored result", async () => {
        const { key } = await createIssue("MILE", "Finish an evaluation");
        await upload(key, "plan.md", ":::plan_task{#evaluate}\nRun the evaluation.\n:::\n");
        await seed(key, {
          "first-eval": { name: "First evaluation", tasks: ["evaluate"] },
          handoff: { name: "Evaluation handoff" },
        });
        await prints(key, "done", "done at", ...id);
        const due = await prints(key, "due", "2030-04-05", ...id, "--due-date", "2030-04-05");
        expect(due).toContain("deadline set by");
        const listed = await prints(key, "list", "first-eval");
        expect(listed).toContain("First evaluation");
        expect(listed).toContain("2030-04-05");
        expect(listed).toContain("evaluate");
        await prints(key, "remove", "Removed first-eval First evaluation", ...id);
        await prints(key, "remove", "Removed handoff Evaluation handoff", "--id", "handoff");
        await prints(key, "list", "No milestones");
        expect((await read(key)).milestones).toEqual([]);
      }, 5_000);

      test("reopen clears a milestone's completion", async () => {
        const { key } = await createIssue("MILE", "Recheck an evaluation");
        const seeded = await seed(key, { "first-eval": { name: "First evaluation", done: true } });
        expect(seeded.milestones.find((row) => row.id === "first-eval")?.done_at).toEqual(
          expect.any(String)
        );
        await prints(key, "reopen", "· open", ...id);
        expect(
          (await read(key)).milestones.find((row) => row.id === "first-eval")?.done_at
        ).toBeNull();
      }, 5_000);

      test("a missing milestone names the existing IDs and how to create one", async () => {
        const { key } = await createIssue("MILE", "Check milestone spellings");
        await seed(key, { "first-eval": { name: "First evaluation" } });
        const refused = await run(key, "set", "--id", "first-eva", "--order", "3");
        expect(refused.code).toBe(1);
        expect(refused.stdout).toContain('no milestone "first-eva"');
        expect(refused.stdout).toContain("Existing milestone IDs: first-eval");
        expect(refused.stdout).toContain("--name");
        const remove = await run(key, "remove", "--id", "first-eva");
        expect(remove.code).toBe(1);
        expect(remove.stdout).toContain("Existing milestone IDs: first-eval");
        expect(remove.stdout).not.toContain("--name");
        await prints(
          key,
          "set",
          "Created first-eva Another evaluation",
          "--id",
          "first-eva",
          "--name",
          "Another evaluation"
        );
      }, 5_000);

      test("a cleared deadline has no deadline setter line", async () => {
        const { key } = await createIssue("MILE", "Clear a milestone deadline");
        await seed(key, { "first-eval": { name: "First evaluation" } });
        await prints(key, "due", "deadline set by", ...id, "--due-date", "2030-04-05");
        const cleared = await run(key, "due", ...id, "--due-date", "");
        expect(cleared.code).toBe(0);
        expect(cleared.stdout).not.toContain("deadline set by");
      }, 5_000);

      test("set and list print member issues and milestone, issue and ask waits", async () => {
        await asPerson("POST", "/api/v2/projects", { key: "CROSS", name: "Cross-project work" });
        const { key } = await createIssue("MILE", "Publish a guide");
        const { key: member } = await createIssue("CROSS", "Review the guide");
        const question = "Can we publish the guide?";
        const ask = await asPerson<{ id: string }>("POST", `/api/v1/issues/${member}/asks`, {
          question,
          options: [{ label: "Yes" }, { label: "No" }],
        });
        await seed(key, { prototype: { name: "Prototype" } });
        const saved = await prints(
          key,
          "set",
          `issues ${member}`,
          ...id,
          "--name",
          "First evaluation",
          "--issue-member",
          member,
          "--wait-for-milestone",
          "prototype",
          "--wait-for-issue",
          member,
          "--wait-for-ask",
          ask.id
        );
        expect(saved).toContain("waits for milestones prototype");
        expect(saved).toContain(`waits for issues ${member}`);
        expect(saved).toContain(`waits for asks ${ask.id}`);
        const listed = await prints(key, "list", `issues ${member}`);
        expect(listed).toContain("waits for milestones prototype");
        expect(listed).toContain(`waits for issues ${member}`);
        expect(listed).toContain(`waits for asks ${ask.id}`);
        const stored = (await read(key)).milestones.find((row) => row.id === "first-eval");
        expect(stored?.issues).toEqual([member]);
        expect(stored?.waits_for).toMatchObject({
          milestones: ["prototype"],
          issues: [member],
          asks: [ask.id],
        });
        expect(stored?.ask_details).toMatchObject([
          { id: ask.id, title: question, state: "open", issue_key: member },
        ]);
        await prints(key, "set", "Updated first-eval", ...id, "--clear-issues", "--clear-waits");
        const cleared = (await read(key)).milestones.find((row) => row.id === "first-eval");
        expect(cleared?.issues).toEqual([]);
        expect(cleared?.waits_for).toMatchObject({ milestones: [], issues: [], asks: [] });
        expect(cleared?.ask_details).toEqual([]);
      }, 5_000);

      test("set, list, move and clear an expected delivery time", async () => {
        const { key } = await createIssue("MILE", "Estimate delivery of an evaluation");
        const firstEstimate = "2030-04-05T12:00:00Z";
        const movedEstimate = "2030-04-06T12:00:00Z";
        const dueDate = "2030-04-07";
        await seed(key, { "first-eval": { name: "First evaluation", due_date: dueDate } });

        await prints(
          key,
          "set",
          `expected delivery ${firstEstimate}`,
          ...id,
          "--expected-at",
          firstEstimate
        );
        const listed = await prints(key, "list", `expected delivery ${firstEstimate}`);
        expect(listed).not.toContain("first estimate");
        expect(listed).toContain(`estimate set by ${SESSION} at `);
        expect(listed).toContain(`due ${dueDate}`);

        const moved = await prints(
          key,
          "set",
          `expected delivery ${movedEstimate}`,
          ...id,
          "--expected-at",
          movedEstimate
        );
        expect(moved).toContain(`first estimate ${firstEstimate}`);
        const stored = (await read(key)).milestones.find((row) => row.id === "first-eval");
        expect(stored).toMatchObject({
          expected_at: movedEstimate,
          expected_first_at: firstEstimate,
          expected_set_by: { id: SESSION, kind: "session" },
          due_date: dueDate,
        });
        expect(typeof stored?.expected_set_at).toBe("string");
        expect(moved).toContain(`estimate set by ${SESSION} at ${stored?.expected_set_at}`);

        const cleared = await prints(key, "set", `due ${dueDate}`, ...id, "--clear-expected");
        expect(cleared).not.toContain("expected delivery");
        expect(cleared).not.toContain("first estimate");
        expect(cleared).not.toContain("estimate set");
        expect((await read(key)).milestones.find((row) => row.id === "first-eval")).toMatchObject({
          expected_at: null,
          expected_first_at: null,
          expected_set_at: null,
          expected_set_by: null,
          due_date: dueDate,
        });
      }, 5_000);

      test("set, list and clear a blocked milestone status", async () => {
        const { key } = await createIssue("MILE", "Get a guide reviewed");
        const note = "Waiting for review";
        await prints(
          key,
          "set",
          note,
          ...id,
          "--name",
          "Publish the guide",
          "--status",
          "blocked",
          "--status-note",
          note
        );
        const listed = await prints(key, "list", "blocked");
        expect(listed).toContain(note);
        expect((await read(key)).milestones).toMatchObject([
          {
            id: "first-eval",
            status: "blocked",
            status_note: note,
            status_set_by: { id: SESSION },
          },
        ]);
        await prints(key, "set", "open", ...id, "--clear-status");
        expect((await read(key)).milestones).toMatchObject([
          {
            id: "first-eval",
            status: null,
            status_note: null,
            status_set_at: null,
            status_set_by: null,
          },
        ]);
      }, 5_000);
    });
  }
);
