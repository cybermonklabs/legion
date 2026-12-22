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

// `dispatch issue blocker add` and `dispatch issue blocker remove` over the whole path an agent
// runs them through: the real `dispatch` CLI of this checkout, run as a child process against a
// real Dispatch server of this checkout, on a database of its own. The CLI's unit rows prove the
// PATCH each command builds and the line it prints from an answer it is handed, and the server's
// own Go rows prove the merge; neither proves that the members the command sends are the members
// the server merges, or that the list the command prints is the list the server then holds.
//
// Each row makes a project and issues of its own, and sets the links it starts from with a
// person's write of blocked_by, so no row reads what another row left. The server answers an
// issue's links in `needs` once it takes that name, and in `blocked_by` while it keeps it: a row
// reads `needs` where the answer has it, requires `blocked_by` beside it to be the same list, and
// reads `blocked_by` where the answer has no `needs`.

/** The person who owns each project and issue below, as the server's header identity names
 *  them. */
const PERSON = "ada@example.com";
/** The session each command of a row that runs one acts as. */
const SESSION = "ses-blocker";
/** The row guard for a target that runs this file with Bun's default 5 s limit. */
const ROW_GUARD_MS = 120_000;

/** The links of an issue, in the member or members the server names them in. */
interface Linked {
  readonly needs?: readonly string[] | null;
  readonly blocked_by?: readonly string[] | null;
}

/** One row's issue and the three issues it can link. */
interface RowIssues {
  readonly issue: string;
  readonly a: string;
  readonly b: string;
  readonly c: string;
}

type Linkable = "a" | "b" | "c";

/**
 * The issue's links as `what` answers them: `needs` where it is there, with `blocked_by` beside
 * it required to be the same list, else `blocked_by`. A member that is there as null is no
 * links, as the CLI reads it; an answer with neither member fails the row rather than read as
 * none.
 */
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

/** A list of issue keys as the command prints it: sorted, as the server answers it, and `none`
 *  for no key. */
function printed(keys: readonly string[]): string {
  return keys.length === 0 ? "none" : [...keys].sort().join(", ");
}

/** Requires the run to have exited 0 with nothing on standard error, and the first line of its
 *  output to be `line`, then nothing or the note a session that follows none of the issue's
 *  events gets (` (not subscribed to …)`). A failure carries the whole run. */
function expectPrinted(run: DispatchRun, line: string): void {
  const shown = JSON.stringify(run);
  expect(run.code, shown).toBe(0);
  expect(run.stderr, shown).toBe("");
  const [first] = run.stdout.split("\n", 1);
  expect(first === line || first.startsWith(`${line} (not subscribed to `), shown).toBe(true);
}

// Reserved here, at the file's module scope: the file's own `afterAll` removes the stack's
// directory and the state directory once the `describe` below has ended.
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
      // The deadline of the stack's waits to come up: this hook's own timeout, below.
      useRowGuard(600_000);
      stack = await startDispatchStack({ work: directories.stack });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    const read = (issue: string) => asPerson<Linked>("GET", `/api/v1/issues/${issue}`);

    /** A project of the row's own, the issue it changes and three more, with its links set to
     *  `held` by a person's write of blocked_by, which the row reads back. */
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

    /** `dispatch issue blocker <verb> --issue <issue> --blocked-by <key>…`, run as `SESSION`, and
     *  what it ended with. */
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
