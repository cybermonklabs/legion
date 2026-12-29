import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("dispatch-due-date");

const TOKEN = fixtureSecret("dsp");

const DUE = "2026-12-03";

const dueDateRefusal = (value: string) =>
  `due_date must be a calendar day "YYYY-MM-DD" from 0001-01-01 to 9999-12-31 (got ${JSON.stringify(value)})`;

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: Record<string, unknown>;
}

function issueRecord(key: string, title: string, dueDate: string | null) {
  return {
    key,
    project: "ACME",
    number: Number(key.split("-")[1]),
    title,
    status: "todo",
    priority: null,
    labels: [],
    parent: null,
    blocked_by: [],
    advances: [],
    advances_revision: 0,
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    external_links: [],
    route: null,
    repo: null,
    resolved_repo: "acme/widgets",
    due_date: dueDate,
    last_seq: 0,
  };
}

type IssueRecord = ReturnType<typeof issueRecord>;

function heldIssues(): Map<string, IssueRecord> {
  return new Map([
    ["ACME-1", issueRecord("ACME-1", "Draw the chart", DUE)],
    ["ACME-2", issueRecord("ACME-2", "Ship the importer", null)],
  ]);
}

const isDay = (value: unknown) => typeof value === "string" && /^\d{4}-\d{2}-\d{2}$/.test(value);

function stubDispatch(reads: boolean, writes = reads) {
  const requests: Recorded[] = [];
  let issues = heldIssues();
  const answered = <T extends { readonly due_date?: unknown }>(knows: boolean, issue: T) => {
    if (knows) return issue;
    const { due_date: _, ...withoutDueDate } = issue;
    return withoutDueDate;
  };
  const refused = (body: Record<string, unknown>) =>
    writes && typeof body.due_date === "string" && !isDay(body.due_date)
      ? Response.json(
          { code: "DUE_DATE_INPUT", error: dueDateRefusal(body.due_date) },
          { status: 400 }
        )
      : undefined;
  const server = Bun.serve({
    port: 0,
    fetch: keyedLayer(async (request: Request) => {
      const { pathname } = new URL(request.url);
      if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
      const text = await request.text();
      const body = (text === "" ? {} : JSON.parse(text)) as Record<string, unknown>;
      requests.push({ method: request.method, path: pathname, body });
      if (pathname === "/api/v1/issues" && request.method === "POST") {
        const refusal = refused(body);
        if (refusal !== undefined) return refusal;
        const held = typeof body.external === "string" ? issues.get("ACME-1") : undefined;
        if (held !== undefined) {
          return Response.json(answered(writes, routeAnswer("POST /api/v1/issues", held, 200)));
        }
        const created = issueRecord(
          `ACME-${issues.size + 1}`,
          String(body.title),
          writes && isDay(body.due_date) ? (body.due_date as string) : null
        );
        issues.set(created.key, created);
        return Response.json(answered(writes, routeAnswer("POST /api/v1/issues", created, 201)), {
          status: 201,
        });
      }
      if (pathname === "/api/v1/projects/ACME/architecture-sources") return Response.json([]);
      if (pathname === "/api/v1/references") {
        return Response.json({ node: { kind: "issue", id: "ACME-1" }, edges: [], members: [] });
      }
      const [, key, part] = pathname.match(/^\/api\/v1\/issues\/(ACME-\d+)(\/[a-z]+)?$/) ?? [];
      const issue = key === undefined ? undefined : issues.get(key);
      if (issue === undefined) {
        return Response.json(
          { error: `unexpected ${request.method} ${pathname}` },
          { status: 500 }
        );
      }
      if (part === undefined && request.method === "GET") {
        return Response.json({ ...answered(reads, issue), artifacts: [], open_asks: [] });
      }
      if (part === undefined && request.method === "PATCH") {
        const refusal = refused(body);
        if (refusal !== undefined) return refusal;
        const stored = {
          ...issue,
          ...Object.fromEntries(
            Object.entries(body).filter(
              ([field]) => field in issue && (writes || field !== "due_date")
            )
          ),
        } as IssueRecord;
        issues.set(stored.key, stored);
        return Response.json(answered(writes, routeAnswer("PATCH /api/v1/issues/{key}", stored)));
      }
      if (part === "/events") return Response.json([]);
      if (part === "/coverage") return Response.json({ gaps: [] });
      if (part === "/references") {
        return Response.json({ node: { kind: "issue", id: key }, edges: [], members: [] });
      }
      return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
    }),
  });
  afterAll(() => server.stop(true));
  return {
    requests,
    url: () => `http://127.0.0.1:${server.port}`,
    reset() {
      requests.length = 0;
      issues = heldIssues();
    },
    calls: () => requests.map((recorded) => `${recorded.method} ${recorded.path}`),
    sent(method: "POST" | "PATCH"): Record<string, unknown> {
      const writes = requests.filter((recorded) => recorded.method === method);
      if (writes.length !== 1) throw new Error(`${writes.length} ${method} requests were sent`);
      return writes[0]?.body ?? {};
    },
  };
}

type Stub = ReturnType<typeof stubDispatch>;

const current = stubDispatch(true);
const older = stubDispatch(false);
const rolling = stubDispatch(true, false);

let stateDir = "";
beforeEach(() => {
  current.reset();
  older.reset();
  rolling.reset();
  stateDir = makeDirectory();
  resetAdviceMemory();
});

async function run(
  stub: Stub,
  argv: readonly string[]
): Promise<{ code: number; stdout: string; stderr: string }> {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_URL: stub.url(),
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: () => "",
      cwd: stateDir,
    }
  );
  return { code, stdout, stderr };
}

function sentDueDate(body: Record<string, unknown>): unknown {
  return "due_date" in body ? body.due_date : undefined;
}

const create = (...flags: string[]) => [
  "issue",
  "--project",
  "ACME",
  "--title",
  "Plan the release",
  ...flags,
];

describe("dispatch issue and dispatch issue-update write the due date", () => {
  test("--due-date sends the day on dispatch issue and on dispatch issue-update", async () => {
    const created = await run(current, create("--due-date", DUE));
    expect(created.code, `${created.stderr}${created.stdout}`).toBe(0);
    expect(sentDueDate(current.sent("POST"))).toBe(DUE);

    current.reset();
    const updated = await run(current, ["issue-update", "--issue", "ACME-2", "--due-date", DUE]);
    expect(updated.code, `${updated.stderr}${updated.stdout}`).toBe(0);
    expect(current.calls()).toEqual(["GET /api/v1/issues/ACME-2", "PATCH /api/v1/issues/ACME-2"]);
    const patched = current.sent("PATCH");
    expect(Object.keys(patched).sort()).toEqual(["actor", "due_date"]);
    expect(sentDueDate(patched)).toBe(DUE);
  });

  test("--clear-due-date sends null on both commands, and an empty --due-date clears on issue-update", async () => {
    const created = await run(current, create("--clear-due-date"));
    expect(created.code, `${created.stderr}${created.stdout}`).toBe(0);
    expect(sentDueDate(current.sent("POST"))).toBeNull();

    for (const flags of [["--clear-due-date"], ["--due-date", ""]]) {
      current.reset();
      const what = flags.join(" ");
      const cleared = await run(current, ["issue-update", "--issue", "ACME-1", ...flags]);
      expect(cleared.code, `${what}: ${cleared.stderr}${cleared.stdout}`).toBe(0);
      expect(sentDueDate(current.sent("PATCH")), what).toBeNull();
    }
  });

  test("an empty create due date is sent once and the server detail appears with read-back", async () => {
    const { code, stdout } = await run(current, create("--due-date", ""));

    expect(code, stdout).toBe(1);
    expect(sentDueDate(current.sent("POST"))).toBe("");
    expect(current.calls().filter((call) => call.startsWith("POST "))).toEqual([
      "POST /api/v1/issues",
    ]);
    expect(stdout).toContain(`HTTP 400 DUE_DATE_INPUT: ${dueDateRefusal("")}`);
    expect(stdout).toContain("The issue creation may have taken effect.");
    expect(stdout).toContain('dispatch api --path "/api/v1/issues?project=ACME"');
  });

  // If this test fails because it is brittle, delete it.
  test("issue-update says the due date it set and that it cleared it", async () => {
    const set = await run(current, [
      "issue-update",
      "--issue",
      "ACME-2",
      "--due-date",
      "2026-12-10",
    ]);
    expect(set.code, `${set.stderr}${set.stdout}`).toBe(0);
    expect(set.stdout.split("\n")[0]).toBe("ACME-2: due date -> 2026-12-10");

    const cleared = await run(current, ["issue-update", "--issue", "ACME-1", "--clear-due-date"]);
    expect(cleared.code, `${cleared.stderr}${cleared.stdout}`).toBe(0);
    expect(cleared.stdout.split("\n")[0]).toBe("ACME-1: due date cleared");
  });
});

describe("dispatch read prints the due date", () => {
  // If this test fails because it is brittle, delete it.
  test(`dispatch read prints Due date: ${DUE} under Repository, and Due date: none for an issue without one`, async () => {
    for (const [key, line] of [
      ["ACME-1", `Due date: ${DUE}`],
      ["ACME-2", "Due date: none"],
    ] as const) {
      const { code, stdout, stderr } = await run(current, ["read", "--issue", key]);

      expect(stderr, key).toBe("");
      expect(code, key).toBe(0);
      expect(stdout, key).toContain(
        `\nRepository: acme/widgets (inherited or project default)\n${line}\n`
      );
    }
  });
});

describe("against a Dispatch that predates due dates", () => {
  // If this test fails because it is brittle, delete it.
  test("an issue-update naming the due date against a Dispatch whose read has no due_date sends nothing", async () => {
    for (const flags of [
      ["--due-date", "2026-12-10"],
      ["--clear-due-date"],
      [
        "--due-date",
        "2026-12-10",
        "--title",
        "Renamed",
        "--status",
        "done",
        "--reason",
        "Shipped.",
      ],
    ]) {
      older.reset();
      const what = flags.join(" ");

      const { code, stdout } = await run(older, ["issue-update", "--issue", "ACME-1", ...flags]);

      expect(code, `${what}: ${stdout}`).toBe(1);
      expect(stdout, what).toBe(
        "Dispatch read ACME-1 without its due date: this Dispatch server predates due dates, so nothing was sent; upgrade the server\n"
      );
      expect(older.calls(), what).toEqual(["GET /api/v1/issues/ACME-1"]);
    }
  });

  test("an issue-update naming no due date is sent to a Dispatch whose read has no due_date", async () => {
    const { code, stdout, stderr } = await run(older, [
      "issue-update",
      "--issue",
      "ACME-1",
      "--title",
      "Renamed",
    ]);

    expect(code, `${stderr}${stdout}`).toBe(0);
    expect(older.calls()).toEqual(["GET /api/v1/issues/ACME-1", "PATCH /api/v1/issues/ACME-1"]);
    expect(stdout.split("\n")[0]).toBe('ACME-1: title "Renamed"');
  });

  // If this test fails because it is brittle, delete it.
  test("an issue-update whose read carries due_date and whose answer does not says the due date was not saved", async () => {
    for (const [key, flags, lost] of [
      ["ACME-2", ["--due-date", DUE], `${DUE} was not saved`],
      ["ACME-1", ["--clear-due-date"], "the due date was not cleared"],
      ["ACME-1", ["--due-date", ""], "the due date was not cleared"],
    ] as const) {
      rolling.reset();
      const what = flags.join(" ");

      const { code, stdout } = await run(rolling, ["issue-update", "--issue", key, ...flags]);

      expect(code, `${what}: ${stdout}`).toBe(1);
      expect(stdout, what).toBe(
        `Dispatch updated ${key} without its due date: this Dispatch server predates due dates, so ${lost}; upgrade the server\n`
      );
      expect(rolling.calls(), what).toEqual([
        `GET /api/v1/issues/${key}`,
        `PATCH /api/v1/issues/${key}`,
      ]);
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a dispatch issue naming a due date answered without due_date says the due date was not saved", async () => {
    const created = await run(older, create("--due-date", DUE));
    expect(created.code, created.stdout).toBe(1);
    expect(created.stdout).toBe(
      `Dispatch created ACME-3 without its due date: this Dispatch server predates due dates, so ${DUE} was not saved; upgrade the server\n`
    );
    expect(sentDueDate(older.sent("POST"))).toBe(DUE);

    older.reset();
    const held = await run(older, create("--due-date", DUE, "--external", "acme/widgets#7"));
    expect(held.code, held.stdout).toBe(1);
    expect(held.stdout).toBe(
      `Dispatch already holds ACME-1 without its due date: this Dispatch server predates due dates, so ${DUE} was not saved; upgrade the server\n`
    );
  });

  test("a dispatch issue with --clear-due-date answered without due_date reports nothing of the due date", async () => {
    const { code, stdout, stderr } = await run(older, create("--clear-due-date"));

    expect(stderr).toBe("");
    expect(code, stdout).toBe(0);
    expect(sentDueDate(older.sent("POST"))).toBeNull();
    expect(stdout.split("\n")[0]).toStartWith("Created ACME-3: Plan the release → ");
    expect(stdout).not.toContain("due date");
  });
});
