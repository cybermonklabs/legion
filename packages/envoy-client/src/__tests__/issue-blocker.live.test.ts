import { afterAll, beforeAll, describe, expect, test } from "bun:test";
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

    const { asPerson, createIssue, runAs } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: "# Design\n\nThe design, as it stands.\n",
      directories,
    });

    beforeAll(async () => {
      useRowGuard(600_000);
      stack = await startDispatchStack({ work: directories.stack });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    const read = (issue: string) => asPerson<Linked>("GET", `/api/v1/issues/${issue}`);

    async function rowIssues(project: string, held: readonly Linkable[]): Promise<RowIssues> {
      await asPerson("POST", "/api/v1/projects", { key: project, name: `${project} project` });
      const issue = (await createIssue(project, "The issue whose links change")).key;
      const a = (await createIssue(project, "Blocker A")).key;
      const b = (await createIssue(project, "Blocker B")).key;
      const c = (await createIssue(project, "Blocker C")).key;
      const issues = { issue, a, b, c };
      const links = held.map((name) => issues[name]);
      await asPerson("PATCH", `/api/v1/issues/${issue}`, { blocked_by: links });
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
  }
);
