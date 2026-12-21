import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { until } from "@legion/test-fixtures/wait";
import type { SQL } from "bun";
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
//
// The race row holds the dependency lock of its issue's project in a transaction of its own on
// the stack's database, with the statement lockProjectIssueDependencies runs, and starts three
// commands at once. It ends that transaction only once pg_locks shows the three writes queued
// behind it, so each write takes the lock after all three reached it, and a server that read the
// links before the lock would merge each write into the same list and keep one write's change.
// The waiters are matched to the three commands' requests, not counted: the server runs with
// DISPATCH_TEST_HOOKS=1, under which writeIssue, the PATCH's write core, names each of its
// transactions `dispatch-issue-patch` in pg_stat_activity (api.IssuePatchApplicationName), so a
// waiter of that name is a PATCH of an issue, never the server's background work; the lock's key
// is the project the row made, which no other row writes; no backend waits on it before the
// commands start; no other request of the row is open while it counts; and none of the three
// commands has exited when it reads the three waiters.

/** The person who owns each project and issue below, as the server's header identity names
 *  them. */
const PERSON = "ada@example.com";
/** The session each command of a row that runs one acts as. */
const SESSION = "ses-blocker";
/** The application_name each transaction of writeIssue shows under DISPATCH_TEST_HOOKS
 *  (api.IssuePatchApplicationName). */
const ISSUE_PATCH = "dispatch-issue-patch";
/**
 * The guard of each row and of the race row's hook: Bun's kill of it (the last argument of `test`
 * and `beforeAll`), and the race row's deadline for its wait (`useRowGuard`). Its target,
 * //packages/envoy-client:bun_test_issue_blocker, runs this file with a bare `bun test <file>`,
 * whose own guard is Bun's 5 s default, which a row's issues and its child CLI exceed, so each row
 * and hook names its own, as the other live files do. The package's bunfig.toml preloads the
 * row-deadline marks, so a wait counts its deadline from the row's start, and `useRowGuard` gives
 * the race row's wait this guard from there. The race row makes its issues in a hook, so the time
 * their writes take comes out of the hook's guard, not out of the deadline of the row's wait.
 */
const ROW_GUARD_MS = 120_000;

/** The links of an issue, of an update's answer or of an issue event's payload, in the member or
 *  members the server names them in. */
interface Linked {
  readonly needs?: readonly string[] | null;
  readonly blocked_by?: readonly string[] | null;
}

/** An issue as GET /api/v1/issues/{key} answers it, the fields a row reads. */
interface IssueRead extends Linked {
  readonly last_seq: number;
}

/** One event of an issue's log as GET /api/v1/issues/{key}/events answers it, the fields a row
 *  reads. */
interface IssueEvent {
  readonly seq: number;
  readonly type: string;
  readonly actor: { readonly kind: string; readonly id: string };
  readonly payload: Linked & { readonly changed?: readonly string[] };
}

/** A backend of the stack's database whose request for a project's dependency lock is not
 *  granted, with the name and statement pg_stat_activity shows for it. */
interface DependencyWaiter {
  readonly pid: number;
  readonly application_name: string | null;
  readonly query: string | null;
  /** Whether the row's holding transaction blocks it (pg_blocking_pids). */
  readonly behind_holder: boolean;
}

/** One row's project, the issue whose links the row changes, and the four issues it can link. */
interface RowIssues {
  readonly project: string;
  readonly issue: string;
  readonly a: string;
  readonly b: string;
  readonly c: string;
  readonly d: string;
}

type Linkable = "a" | "b" | "c" | "d";

/** One command of the race row: the session it acts as, and the link it adds or removes. */
interface RaceWrite {
  readonly session: string;
  readonly verb: "add" | "remove";
  readonly key: string;
}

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

/** The backends of `database` whose request for `project`'s dependency lock is not granted, and
 *  whether `holder`'s transaction blocks each. Read on a connection outside that transaction: a
 *  transaction's first read of pg_stat_activity freezes that view for the rest of it. */
function waitersOn(database: SQL, project: string, holder: number) {
  return database<DependencyWaiter[]>`
    select l.pid, a.application_name, a.query,
           ${holder}::int = any(pg_blocking_pids(l.pid)) as behind_holder
    from pg_locks l
    left join pg_stat_activity a on a.pid = l.pid
    where l.locktype = 'advisory' and not l.granted and l.objsubid = 2
      and l.database = (select oid from pg_database where datname = current_database())
      and l.classid = hashtext('dispatch-issue-dependencies')::oid
      and l.objid = hashtext(${project})::oid
    order by l.pid`;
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
      stack = await startDispatchStack({
        work: directories.stack,
        env: { DISPATCH_TEST_HOOKS: "1" },
      });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    const read = (issue: string) => asPerson<IssueRead>("GET", `/api/v1/issues/${issue}`);

    /** A project of the row's own, the issue the row changes and four more, and the issue's links
     *  set to `held` by a person's write of blocked_by, which the row reads back. */
    async function rowIssues(project: string, held: readonly Linkable[]): Promise<RowIssues> {
      await asPerson("POST", "/api/v1/projects", { key: project, name: `${project} project` });
      const issue = (await createIssue(project, "The issue whose links change")).key;
      const a = (await createIssue(project, "Blocker A")).key;
      const b = (await createIssue(project, "Blocker B")).key;
      const c = (await createIssue(project, "Blocker C")).key;
      const d = (await createIssue(project, "Blocker D")).key;
      const issues = { project, issue, a, b, c, d };
      const links = held.map((name) => issues[name]);
      await asPerson("PATCH", `/api/v1/issues/${issue}`, { blocked_by: links });
      expect(linksOf(`${issue} as set up`, await read(issue))).toEqual([...links].sort());
      return issues;
    }

    /** `dispatch issue blocker <verb> --issue <issue> --blocked-by <key>…`, run as `session`, and
     *  what it ended with: `runAs` spawns the child before its first await. */
    function blocker(
      session: string,
      verb: "add" | "remove",
      issue: string,
      keys: readonly string[]
    ): Promise<DispatchRun> {
      const flags = keys.flatMap((key) => ["--blocked-by", key]);
      return runAs(session, "issue", ["blocker", verb, "--issue", issue, ...flags]);
    }

    /**
     * Starts `writes` at once on `issue` while a transaction of the row's own holds the dependency
     * lock of `project`, ends that transaction once pg_locks shows each write's PATCH queued
     * behind it, and answers what each command ended with, in the order of `writes`. A failure
     * carries the waiters last read, and each command's exit status and both streams.
     */
    async function raceBehindHold(
      running: DispatchStack,
      project: string,
      issue: string,
      writes: readonly RaceWrite[]
    ): Promise<(RaceWrite & { readonly run: DispatchRun })[]> {
      let runs: Promise<DispatchRun>[] = [];
      let anyEnded = false;
      let seen: readonly DependencyWaiter[] = [];
      let failure: unknown;
      try {
        await running.readDatabase(async (database) => {
          await database.begin(async (tx) => {
            await tx`select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext(${project}))`;
            const [holder] = await tx<{ pid: number }[]>`select pg_backend_pid() as pid`;
            if (holder === undefined) throw new Error("pg_backend_pid answered no row");
            seen = await waitersOn(database, project, holder.pid);
            if (seen.length > 0) throw new Error("a backend waited before any command started");
            runs = writes.map(({ session, verb, key }) =>
              blocker(session, verb, issue, [key]).finally(() => {
                anyEnded = true;
              })
            );
            const what = `each command's PATCH of ${issue} to queue behind backend ${holder.pid}`;
            await until(what, async () => {
              if (anyEnded) throw new Error("a command ended before every write queued");
              seen = await waitersOn(database, project, holder.pid);
              const queued = seen.filter(
                (each) => each.application_name === ISSUE_PATCH && each.behind_holder
              );
              return seen.length === writes.length && queued.length === writes.length;
            });
            // The line the run prints is the queue the row ended its hold on.
            console.log(
              `${project}'s lock, held by backend ${holder.pid}, queued ${JSON.stringify(seen)}`
            );
          });
        });
      } catch (error) {
        failure = error;
      }
      // The transaction has ended, committed or rolled back, so each queued write goes on.
      const outcomes = await Promise.allSettled(runs);
      const report = [
        `pg_locks waiters last read: ${JSON.stringify(seen)}`,
        ...writes.map(({ session }, index) => `${session}: ${Bun.inspect(outcomes[index])}`),
      ].join("\n");
      console.log(report);
      if (failure !== undefined) {
        const reason = failure instanceof Error ? failure.message : String(failure);
        throw new Error(`${reason}\n${report}`, { cause: failure });
      }
      return writes.map((write, index) => {
        const outcome = outcomes[index];
        if (outcome.status !== "fulfilled") {
          throw new Error(`${write.session} did not run\n${report}`);
        }
        expect(outcome.value.code, report).toBe(0);
        expect(outcome.value.stderr, report).toBe("");
        return { ...write, run: outcome.value };
      });
    }

    describe("dispatch issue blocker add on issue X blocked by A and B", () => {
      test(
        "add --blocked-by C exits 0, prints the list A, B, C and names C as added, and GET /api/v1/issues/X then gives the list A, B, C",
        async () => {
          const { issue: x, a, b, c } = await rowIssues("ADDC", ["a", "b"]);

          const run = await blocker(SESSION, "add", x, [c]);

          expectPrinted(run, `${x}: blocked by ${printed([a, b, c])}; added ${c}`);
          expect(linksOf(`GET ${x}`, await read(x))).toEqual([a, b, c].sort());
        },
        ROW_GUARD_MS
      );

      test(
        "add --blocked-by B --blocked-by D exits 0, names D as added and B as there already, and leaves A, B, C, D",
        async () => {
          const { issue: x, a, b, c, d } = await rowIssues("ADDBD", ["a", "b", "c"]);

          const run = await blocker(SESSION, "add", x, [b, d]);

          expectPrinted(
            run,
            `${x}: blocked by ${printed([a, b, c, d])}; added ${d}; already blocked by ${b}`
          );
          expect(linksOf(`GET ${x}`, await read(x))).toEqual([a, b, c, d].sort());
        },
        ROW_GUARD_MS
      );

      test(
        "add --blocked-by B exits 0 and leaves the list and the last_seq of X as they were",
        async () => {
          const { issue: x, b } = await rowIssues("ADDB", ["a", "b", "c", "d"]);
          const before = await read(x);

          const run = await blocker(SESSION, "add", x, [b]);

          expect(run.code, JSON.stringify(run)).toBe(0);
          const after = await read(x);
          expect(linksOf(`GET ${x} after`, after)).toEqual(linksOf(`GET ${x} before`, before));
          expect(after.last_seq).toBe(before.last_seq);
        },
        ROW_GUARD_MS
      );

      test(
        "add --blocked-by X exits 1 and leaves the list as it was",
        async () => {
          const { issue: x } = await rowIssues("ADDX", ["a", "b", "c", "d"]);
          const before = linksOf(`GET ${x} before`, await read(x));

          const run = await blocker(SESSION, "add", x, [x]);

          expect(run.code, JSON.stringify(run)).toBe(1);
          expect(linksOf(`GET ${x} after`, await read(x))).toEqual(before);
        },
        ROW_GUARD_MS
      );
    });

    describe("dispatch issue blocker remove on issue Y blocked by A, B and C", () => {
      test(
        "remove --blocked-by B exits 0, prints the list A, C and names B as removed, and GET /api/v1/issues/Y then gives the list A, C",
        async () => {
          const { issue: y, a, b, c } = await rowIssues("REMB", ["a", "b", "c"]);

          const run = await blocker(SESSION, "remove", y, [b]);

          expectPrinted(run, `${y}: blocked by ${printed([a, c])}; removed ${b}`);
          expect(linksOf(`GET ${y}`, await read(y))).toEqual([a, c].sort());
        },
        ROW_GUARD_MS
      );

      test(
        "remove --blocked-by B --blocked-by C exits 0, names C as removed and B as not there, and leaves A",
        async () => {
          const { issue: y, a, b, c } = await rowIssues("REMBC", ["a", "c"]);

          const run = await blocker(SESSION, "remove", y, [b, c]);

          expectPrinted(run, `${y}: blocked by ${a}; removed ${c}; not blocked by ${b}`);
          expect(linksOf(`GET ${y}`, await read(y))).toEqual([a]);
        },
        ROW_GUARD_MS
      );

      test(
        "remove --blocked-by B exits 0 and leaves the list and the last_seq of Y as they were",
        async () => {
          const { issue: y, b } = await rowIssues("REMNONE", ["a"]);
          const before = await read(y);

          const run = await blocker(SESSION, "remove", y, [b]);

          expect(run.code, JSON.stringify(run)).toBe(0);
          const after = await read(y);
          expect(linksOf(`GET ${y} after`, after)).toEqual(linksOf(`GET ${y} before`, before));
          expect(after.last_seq).toBe(before.last_seq);
        },
        ROW_GUARD_MS
      );

      test(
        "remove --blocked-by A leaves no link",
        async () => {
          const { issue: y, a } = await rowIssues("REMA", ["a"]);

          const run = await blocker(SESSION, "remove", y, [a]);

          expect(run.code, JSON.stringify(run)).toBe(0);
          expect(linksOf(`GET ${y}`, await read(y))).toEqual([]);
        },
        ROW_GUARD_MS
      );
    });

    describe("three dispatch processes that change different links of issue Z at the same time", () => {
      let race: RowIssues | undefined;

      beforeAll(async () => {
        race = await rowIssues("RACE", ["a", "b"]);
      }, ROW_GUARD_MS);

      test(
        "add C, add D and remove A, queued together behind the dependency lock of Z's project, each exit 0, Z ends blocked by B, C and D, and each of their three issue.updated events holds the whole list after its write and names blocked_by in changed",
        async () => {
          useRowGuard(ROW_GUARD_MS);
          if (stack === undefined) throw new Error("the Dispatch stack did not start");
          if (race === undefined) throw new Error("the race row's issues were not made");
          const { project, issue: z, a, b, c, d } = race;
          const before = await read(z);
          const start = linksOf(`GET ${z} before`, before);
          expect(start).toEqual([a, b].sort());
          // Each command acts as a session of its own, so each event's actor names the command
          // whose write it records.
          const writes: readonly RaceWrite[] = [
            { session: "ses-blocker-add-c", verb: "add", key: c },
            { session: "ses-blocker-add-d", verb: "add", key: d },
            { session: "ses-blocker-remove-a", verb: "remove", key: a },
          ];

          const raced = await raceBehindHold(stack, project, z, writes);

          expect(linksOf(`GET ${z} after`, await read(z))).toEqual([b, c, d].sort());
          // The events appended since the read before the hold, oldest first.
          const events = await asPerson<IssueEvent[]>(
            "GET",
            `/api/v1/issues/${z}/events?after=${before.last_seq}`
          );
          const updates = events.filter((event) => event.type === "issue.updated");
          expect(updates, JSON.stringify(events)).toHaveLength(writes.length);
          let links = start;
          const recorded = new Set<string>();
          for (const event of updates) {
            const shown = JSON.stringify(event);
            const write = raced.find((each) => each.session === event.actor.id);
            if (write === undefined || recorded.has(write.session)) {
              throw new Error(`${shown} is not one more command's write`);
            }
            recorded.add(write.session);
            expect(event.actor.kind, shown).toBe("session");
            // The list after this write is the list after the write before it with this write's
            // change alone: a write merged into a list read before the lock drops another's
            // change.
            const after =
              write.verb === "add"
                ? [...links, write.key].sort()
                : links.filter((key) => key !== write.key);
            expect(linksOf(`event ${event.seq}`, event.payload), shown).toEqual(after);
            expect(event.payload.changed ?? [], shown).toContain("blocked_by");
            // The command printed the list its own write left, and the key it changed.
            const change = write.verb === "add" ? "added" : "removed";
            expectPrinted(write.run, `${z}: blocked by ${printed(after)}; ${change} ${write.key}`);
            links = after;
          }
          expect(links).toEqual([b, c, d].sort());
        },
        ROW_GUARD_MS
      );
    });
  }
);
