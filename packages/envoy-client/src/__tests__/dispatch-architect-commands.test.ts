import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";

const makeDirectory = temporaryDirectories("dispatch-architect");

const TOKEN = fixtureSecret("dsp");
const DOCUMENT = "0b9a6a0e-6c5b-4b6b-9a51-2f6f0b6f7d11";
const FIRST_PLAN = "ee8ca4e5-7ee2-55e3-9524-5bd132156485";
const HELD_PLAN = "11111111-2222-4333-8444-555555555555";
const LATER_PLAN = "66666666-7777-4888-9999-aaaaaaaaaaaa";
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

const WORKFLOW = "/api/v2/issues/ACME-1/workflow";
const CLOSE = "/api/v2/issues/ACME-1/close";
const TAKE = "/api/v2/issues/ACME-2/tasks/%40plan/take";
const WORK_KEY = "ACME-2/plan-md#work@1";
const TAKE_WORK = "/api/v2/issues/ACME-2/tasks/ACME-2%2Fplan-md%23work%401/take";

interface Sent {
  readonly method: string;
  readonly path: string;
  readonly body: Record<string, unknown> | undefined;
  readonly authorization: string | null;
}

interface Plan {
  readonly id: string;
  readonly generation: number;
  readonly plan_group?: string;
  readonly artifact_id: string;
  readonly version: number;
  readonly tasks: readonly Record<string, unknown>[];
}

const sent: Sent[] = [];
const routes = new Map<string, (call: Sent) => Response>();

const server = Bun.serve({
  port: 0,
  hostname: "127.0.0.1",
  async fetch(request) {
    const { pathname } = new URL(request.url);
    const text = await request.text();
    const call = {
      method: request.method,
      path: pathname,
      body: text === "" ? undefined : JSON.parse(text),
      authorization: request.headers.get("authorization"),
    };
    sent.push(call);
    return (
      routes.get(`${call.method} ${call.path}`)?.(call) ??
      refusal(404, "TEST_NO_ROUTE", `no answer for ${call.method} ${call.path}`)
    );
  },
});

afterAll(() => server.stop(true));

let home = "";
beforeEach(() => {
  sent.length = 0;
  routes.clear();
  home = makeDirectory();
});

function refusal(status: number, code: string, error: string): Response {
  return Response.json({ code, error }, { status });
}

function writes(): { readonly method: string; readonly path: string; readonly body: unknown }[] {
  return sent
    .filter(({ method }) => method !== "GET")
    .map(({ method, path, body }) => ({ method, path, body }));
}

async function run(
  argv: readonly string[],
  env: Record<string, string> = {
    DISPATCH_URL: `http://127.0.0.1:${server.port}`,
    DISPATCH_TOKEN: TOKEN,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: "ses-architect",
  }
): Promise<{ code: number; out: string; err: string }> {
  let out = "";
  let err = "";
  const code = await runDispatchCli(
    argv,
    { HOME: home, DISPATCH_STATE_DIR: home, ...env },
    {
      stdout: (text) => {
        out += text;
      },
      stderr: (text) => {
        err += text;
      },
      readText: () => "",
      cwd: home,
    }
  );
  return { code, out, err };
}

function plan(fields: Partial<Plan> = {}): Plan {
  return {
    id: HELD_PLAN,
    generation: 1,
    plan_group: "owner",
    artifact_id: DOCUMENT,
    version: 1,
    tasks: [],
    ...fields,
  };
}

function dispatchHolds(held: Plan | null): { selected: Plan | null } {
  const state = { selected: held };
  routes.set(`GET ${WORKFLOW}`, () => Response.json({ issue: "ACME-1", plan: state.selected }));
  return state;
}

function dispatchRegisters(
  id: string,
  state: { selected: Plan | null },
  tasks: readonly Record<string, unknown>[] = []
): void {
  routes.set(`PUT /api/v2/issues/ACME-1/plans/${id}`, ({ body }) => {
    const { generation, plan_group, artifact_id, version } = body as unknown as Plan;
    state.selected = {
      id,
      generation,
      ...(plan_group === undefined ? {} : { plan_group }),
      artifact_id,
      version,
      tasks,
    };
    return Response.json(state.selected);
  });
}

function closesAt(...revisions: readonly number[]): void {
  let read = 0;
  routes.set(`GET ${CLOSE}`, () =>
    closeState("open", revisions[Math.min(read++, revisions.length - 1)])
  );
}

function closeState(state: "open" | "closed", revision = 7): Response {
  return Response.json({
    issue: "ACME-1",
    revision,
    state,
    blockers: [],
    disposition: null,
    close_request_id: null,
    request: null,
  });
}

function closeRecord(call: Sent, outcome: "closed" | "already_closed"): Response {
  return Response.json({
    issue: "ACME-1",
    request_id: call.body?.["request_id"],
    expected_revision: call.body?.["expected_revision"],
    actor: { kind: "session", id: "ses-architect" },
    outcome,
    code: null,
    reason: "",
    revision: 8,
    answered_at: "2027-01-02T09:00:00Z",
  });
}

const REGISTER = ["plan", "register", "--issue", "ACME-1", "--document", DOCUMENT, "--version"];
const REGISTER_3 = [...REGISTER, "3"];
const TAKE_PLAN = ["task", "take", "--issue", "ACME-2", "--task", "@plan"];
const CLOSE_1 = ["issue", "close", "--issue", "ACME-1", "--reason", "All its work is merged."];

const registration = {
  source: "owner",
  generation: 1,
  plan_group: "owner",
  artifact_id: DOCUMENT,
  version: 3,
  tasks: null,
  tasks_from_document: true,
};

describe("dispatch plan register", () => {
  test("the first plan of an issue goes to the plan ID that the Legion daemon gives it", async () => {
    dispatchRegisters(FIRST_PLAN, dispatchHolds(null), [
      { id: "build", block_id: "b-1", role: "implementer", needs: null, state: "ready" },
      { id: "test", block_id: "b-2", role: "tester", needs: ["build"], state: "waiting" },
    ]);
    const ran = await run(REGISTER_3);
    expect(ran).toMatchObject({ code: 0, err: "" });
    expect(writes()).toEqual([
      { method: "PUT", path: `/api/v2/issues/ACME-1/plans/${FIRST_PLAN}`, body: registration },
    ]);
    const [says = "", ...printed] = ran.out.split("\n");
    expect(says).toBe("Version 3 of the plan of ACME-1 is registered.");
    expect(JSON.parse(printed.join("\n"))).toEqual({
      version: 3,
      added: ["build", "test"],
      tasks: [
        { id: "build", role: "implementer", needs: [] },
        { id: "test", role: "tester", needs: ["build"] },
      ],
    });
  });

  for (const group of ["research", undefined]) {
    test(`a later version keeps the plan's ID, generation and group ${group}, and prints the tasks it adds`, async () => {
      const grouped = group === undefined ? {} : { plan_group: group };
      const { plan_group: _, ...ungrouped } = plan({ generation: 4 });
      const held = { ...ungrouped, ...grouped, tasks: [{ id: "a", block_id: "b-1", needs: [] }] };
      dispatchRegisters(HELD_PLAN, dispatchHolds(held), [
        { id: "renamed", block_id: "b-1", needs: [] },
        { id: "new", block_id: "b-2", needs: [] },
      ]);
      const ran = await run(REGISTER_3);
      expect(ran).toMatchObject({ code: 0, err: "" });
      const { plan_group: __, ...rest } = registration;
      expect(writes()).toEqual([
        {
          method: "PUT",
          path: `/api/v2/issues/ACME-1/plans/${HELD_PLAN}`,
          body: { ...rest, ...grouped, generation: 4 },
        },
      ]);
      expect(JSON.parse(ran.out.slice(ran.out.indexOf("{")))).toMatchObject({ added: ["new"] });
    });
  }

  test("a plan that Dispatch selects during the command gets the version too", async () => {
    const state = dispatchHolds(null);
    dispatchRegisters(LATER_PLAN, state);
    routes.set(`PUT /api/v2/issues/ACME-1/plans/${FIRST_PLAN}`, () => {
      state.selected = plan({ id: LATER_PLAN, generation: 2, plan_group: "default" });
      return Response.json(plan({ id: FIRST_PLAN, version: 3 }));
    });
    expect(await run(REGISTER_3)).toMatchObject({ code: 0, err: "" });
    expect(writes()).toMatchObject([
      { path: `/api/v2/issues/ACME-1/plans/${FIRST_PLAN}`, body: registration },
      {
        path: `/api/v2/issues/ACME-1/plans/${LATER_PLAN}`,
        body: { ...registration, generation: 2, plan_group: "default" },
      },
    ]);
  });

  test("a version that no selected plan holds after three tries is not called registered", async () => {
    dispatchHolds(plan({ id: LATER_PLAN }));
    routes.set(`PUT /api/v2/issues/ACME-1/plans/${LATER_PLAN}`, () =>
      Response.json(plan({ version: 3 }))
    );
    const ran = await run(REGISTER_3);
    expect(ran).toMatchObject({ code: 1, out: "" });
    expect(ran.err).toContain("version 3 of the plan of ACME-1 is not registered");
    expect(writes()).toHaveLength(3);
  });

  test("a version below the registered one is refused with the version to go above", async () => {
    const held = plan({ version: 7 });
    dispatchHolds(held);
    routes.set(`PUT /api/v2/issues/ACME-1/plans/${HELD_PLAN}`, () => Response.json(held));
    const ran = await run(REGISTER_3);
    expect(ran).toMatchObject({ code: 1, out: "" });
    expect(ran.err).toContain("version 3 of the plan of ACME-1 is not registered");
    expect(ran.err).toContain("Write the plan as a version above 7");
  });

  test("the same version of another document is refused", async () => {
    const held = plan({ version: 3, artifact_id: LATER_PLAN });
    dispatchHolds(held);
    routes.set(`PUT /api/v2/issues/ACME-1/plans/${HELD_PLAN}`, () => Response.json(held));
    const ran = await run(REGISTER_3);
    expect(ran).toMatchObject({ code: 1, out: "" });
    expect(ran.err).toContain(`Version 3 of document ${LATER_PLAN} stays the plan`);
  });

  describe("a plan whose document gives its tasks no roles", () => {
    const noRoles = () => refusal(400, "PLAN_INPUT", "Task build needs one role.");
    const registers = (selectText: () => Response, held = plan()) => {
      const state = dispatchHolds(held);
      routes.set(`PUT /api/v2/issues/ACME-1/plans/${HELD_PLAN}`, ({ body }) => {
        if (body?.["tasks_from_document"] === true) return noRoles();
        const answer = selectText();
        if (answer.ok) state.selected = plan({ version: 3 });
        return answer;
      });
    };

    test("a later version is selected as its new text", async () => {
      registers(() => Response.json(plan({ version: 3 })));
      const ran = await run(REGISTER_3);
      expect(ran).toMatchObject({ code: 0, err: "" });
      expect(ran.out).toContain("Version 3 of the plan of ACME-1 is registered.");
      const { tasks: _, tasks_from_document: __, ...rest } = registration;
      expect(writes().map(({ body }) => body)).toEqual([
        registration,
        { ...rest, tasks: [], previous_version: 1 },
      ]);
    });

    test("the version that is registered stays registered", async () => {
      registers(noRoles, plan({ version: 3 }));
      const ran = await run(REGISTER_3);
      expect(ran).toMatchObject({ code: 0, err: "" });
      expect(ran.out).toContain("Version 3 of the plan of ACME-1 is registered.");
      expect(writes()).toHaveLength(1);
    });

    test("where Dispatch does not select the text, the command prints what is wrong with the tasks", async () => {
      registers(() => refusal(400, "PLAN_INPUT", "only a converted plan can select a text edit"));
      const ran = await run(REGISTER_3);
      expect(ran).toMatchObject({ code: 1, out: "" });
      expect(ran.err).toContain("Task build needs one role.");
      expect(ran.err).toContain("Version 3 of the plan of ACME-1 is not registered");
      expect(ran.err).not.toContain("converted");
    });
  });

  test("a slug names a document of the issue", async () => {
    routes.set("GET /api/v2/issues/ACME-1", () =>
      Response.json({
        key: "ACME-1",
        artifacts: [{ id: DOCUMENT, slug: "plan-md", name: "plan.md", kind: "doc" }],
      })
    );
    dispatchRegisters(FIRST_PLAN, dispatchHolds(null));
    const ran = await run([
      "plan",
      "register",
      "--issue",
      "ACME-1",
      "--document=plan-md",
      "--version=3",
    ]);
    expect(ran).toMatchObject({ code: 0, err: "" });
    expect(writes()).toMatchObject([{ body: registration }]);
  });

  test("the stopped, moved and archived tasks go with the version, and a list of another form asks nobody", async () => {
    dispatchRegisters(FIRST_PLAN, dispatchHolds(null));
    const cancellations = [{ task: "probe", reason: "The plan no longer needs it." }];
    const transfers = [{ task: "build", binding: "b-2" }];
    const archives = [
      { task: "docs", repository: "acme/site", tag: "kept/docs", commit: "a".repeat(40) },
    ];
    const ran = await run([
      ...REGISTER_3,
      `--cancellations=${JSON.stringify(cancellations)}`,
      `--transfers=${JSON.stringify(transfers)}`,
      `--archives=${JSON.stringify(archives)}`,
    ]);
    expect(ran).toMatchObject({ code: 0, err: "" });
    expect(writes()).toMatchObject([
      { body: { ...registration, cancellations, transfers, archives } },
    ]);
    sent.length = 0;
    for (const bad of [
      ["--cancellations", '[{"task":"probe"}]'],
      ["--transfers", "not JSON"],
      ["--archives", '{"task":"probe"}'],
      ["--version", "5"],
      ["--archives", "--dry-run"],
      ["--force"],
    ]) {
      const refused = await run([...REGISTER_3, ...bad]);
      expect(refused.code).toBe(2);
      expect(refused.err).toContain(bad[0] ?? "");
    }
    expect((await run([...REGISTER, "0"])).err).toContain("--version is a whole number from 1");
    expect(sent).toEqual([]);
  });
});

describe("dispatch task take", () => {
  test("it takes the task with a request ID of its own, and prints the attempt", async () => {
    routes.set(`POST ${TAKE}`, () =>
      Response.json({ task: "plan", attempt: "attempt-7", team_run: "run-2" })
    );
    const ran = await run(TAKE_PLAN);
    expect(ran).toMatchObject({ code: 0, err: "" });
    expect(ran.out).toContain("Your team has the task plan of ACME-2 now, in attempt attempt-7.");
    expect(writes()).toEqual([
      { method: "POST", path: TAKE, body: { request_id: expect.stringMatching(UUID) } },
    ]);
  });

  describe("a task of a registered plan", () => {
    beforeEach(() => {
      const tasks = [
        { id: "docs", needs: [] },
        { id: "work", block_id: WORK_KEY, needs: [] },
      ];
      routes.set("GET /api/v2/issues/ACME-2/workflow", () =>
        Response.json({ issue: "ACME-2", plan: plan({ tasks }) })
      );
      for (const path of [TAKE_WORK, "/api/v2/issues/ACME-2/tasks/docs/take"]) {
        routes.set(`POST ${path}`, () => Response.json({ task: "taken", attempt: "attempt-8" }));
      }
    });

    for (const [named, task, path] of [
      ["its ID", "work", TAKE_WORK],
      ["its key", WORK_KEY, TAKE_WORK],
      ["an ID that has no key", "docs", "/api/v2/issues/ACME-2/tasks/docs/take"],
    ] as const) {
      test(`${named} names the task`, async () => {
        const ran = await run(["task", "take", "--issue", "ACME-2", "--task", task]);
        expect(ran).toMatchObject({ code: 0, err: "" });
        expect(writes()).toMatchObject([{ method: "POST", path }]);
      });
    }

    test("a dry run says that the key of an ID comes from Dispatch", async () => {
      const ran = await run(["task", "take", "--issue", "ACME-2", "--task", "work", "--dry-run"]);
      expect(JSON.parse(ran.out)).toMatchObject({
        path: "/api/v2/issues/ACME-2/tasks/<key of work>/take",
      });
      expect(sent).toEqual([]);
    });

    test("where the plan cannot be read, the command says that the team did not get the task", async () => {
      routes.set("GET /api/v2/issues/ACME-2/workflow", () => Response.json({ plan: "none" }));
      const ran = await run(["task", "take", "--issue", "ACME-2", "--task", "work"]);
      expect(ran).toMatchObject({ code: 1, out: "" });
      expect(ran.err).toContain("the registered plan of ACME-2 is not known");
      expect(writes()).toEqual([]);
    });
  });
});

describe("dispatch issue close", () => {
  test("it closes at the revision it read, with the reason as the comment", async () => {
    closesAt(7);
    routes.set(`POST ${CLOSE}`, (call) => closeRecord(call, "closed"));
    const ran = await run(CLOSE_1);
    expect(ran).toMatchObject({ code: 0, err: "" });
    expect(ran.out).toContain("ACME-1 is closed as verified.");
    expect(writes()).toEqual([
      {
        method: "POST",
        path: CLOSE,
        body: {
          request_id: expect.stringMatching(UUID),
          expected_revision: 7,
          comment: "All its work is merged.",
        },
      },
    ]);
  });

  test("an issue that is closed already is not called closed by this command", async () => {
    closesAt(7);
    routes.set(`POST ${CLOSE}`, (call) => closeRecord(call, "already_closed"));
    const ran = await run(CLOSE_1);
    expect(ran).toMatchObject({ code: 0, err: "" });
    expect(ran.out).toContain("ACME-1 was closed already.");
  });

  test("an issue that Dispatch already shows as closed gets no request", async () => {
    routes.set(`GET ${CLOSE}`, () => closeState("closed"));
    const ran = await run(CLOSE_1);
    expect(ran).toMatchObject({ code: 0, err: "" });
    expect(ran.out).toContain("ACME-1 was closed already.");
    expect(writes()).toEqual([]);
  });

  const stale = () =>
    refusal(409, "CLOSE_REVISION_STALE", "the issue changed after the expected revision");

  test("an issue that changed is read again and closed with a new request", async () => {
    closesAt(7, 8);
    routes.set(`POST ${CLOSE}`, (call) =>
      call.body?.["expected_revision"] === 7 ? stale() : closeRecord(call, "closed")
    );
    expect(await run(CLOSE_1)).toMatchObject({ code: 0, err: "" });
    const bodies = sent.flatMap(({ method, body }) => (method === "POST" ? [body] : []));
    expect(bodies.map((body) => body?.["expected_revision"])).toEqual([7, 8]);
    expect(new Set(bodies.map((body) => body?.["request_id"])).size).toBe(2);
  });

  test("an issue that changes at each of three tries stays open", async () => {
    closesAt(7);
    routes.set(`POST ${CLOSE}`, stale);
    const ran = await run(CLOSE_1);
    expect(ran).toMatchObject({ code: 1, out: "" });
    expect(ran.err).toContain("CLOSE_REVISION_STALE");
    expect(ran.err).toContain("ACME-1 was not closed");
    expect(writes()).toHaveLength(3);
  });

  test("a flag without its value takes no other flag for it, and text that begins with dashes needs the equals sign", async () => {
    for (const rest of [["--reason", "--dry-ruun"], ["--reason", "--help=1"], ["--reason"]]) {
      const refused = await run(["issue", "close", "--issue", "ACME-1", ...rest]);
      expect(refused).toMatchObject({ code: 2, out: "" });
      expect(refused.err).toContain("--reason needs a value");
    }
    expect(sent).toEqual([]);
    closesAt(7);
    routes.set(`POST ${CLOSE}`, (call) => closeRecord(call, "closed"));
    expect((await run(["issue", "close", "--issue", "ACME-1", "--reason=--done"])).code).toBe(0);
    expect(writes()).toMatchObject([{ body: { comment: "--done" } }]);
  });
});

const COMMANDS = [
  {
    argv: REGISTER_3,
    write: `PUT /api/v2/issues/ACME-1/plans/${FIRST_PLAN}`,
    undone: "version 3 of the plan of ACME-1 is not registered",
    perhaps: "version 3 of the plan of ACME-1 may be registered. Run the command again",
    dry: {
      method: "PUT",
      path: "/api/v2/issues/ACME-1/plans/<ID of the registered plan, or of the issue's first>",
      body: {
        ...registration,
        generation: "<that of the registered plan, or 1>",
        plan_group: '<that of the registered plan, or "owner">',
      },
    },
  },
  {
    argv: TAKE_PLAN,
    write: `POST ${TAKE}`,
    undone: "your team did not get the task @plan of ACME-2",
    perhaps: "your team may have the task @plan of ACME-2. Run the command again",
    dry: { method: "POST", path: TAKE, body: { request_id: "<new UUID>" } },
  },
  {
    argv: CLOSE_1,
    write: `POST ${CLOSE}`,
    undone: "ACME-1 was not closed",
    perhaps: "ACME-1 may be closed. Run the command again",
    dry: {
      method: "POST",
      path: CLOSE,
      body: {
        request_id: "<new UUID>",
        expected_revision: "<revision of ACME-1>",
        comment: "All its work is merged.",
      },
    },
  },
] as const;

describe("each of the architect's commands", () => {
  for (const { argv, write, undone, perhaps, dry } of COMMANDS) {
    const name = `${argv[0]} ${argv[1]}`;

    beforeEach(() => {
      dispatchHolds(null);
      closesAt(7);
    });

    test(`${name} acts with the login of the session, and repeats a refusal with its code`, async () => {
      routes.set(write, () =>
        refusal(403, "ARCHITECT_REQUIRED", "this session is not the architect of the issue")
      );
      const ran = await run(argv);
      expect(ran).toMatchObject({ code: 1, out: "" });
      expect(ran.err.toLowerCase()).toContain(undone.toLowerCase());
      expect(ran.err).toContain("ARCHITECT_REQUIRED: this session is not the architect");
      expect(writes()).toHaveLength(1);
      expect(new Set(sent.map(({ authorization }) => authorization))).toEqual(
        new Set([`Bearer ${TOKEN}`])
      );
    });

    test(`${name} never calls a write done or undone without a clear answer, and sends it once`, async () => {
      for (const unclear of [
        () => refusal(500, "INTERNAL", "the answer was lost"),
        () => new Response("<html>", { status: 502, headers: { "content-type": "text/html" } }),
        () => new Response("<html>", { headers: { "content-type": "text/html" } }),
      ]) {
        sent.length = 0;
        routes.set(write, unclear);
        const ran = await run(argv);
        expect(ran).toMatchObject({ code: 1, out: "" });
        expect(ran.err.toLowerCase()).toContain(perhaps.toLowerCase());
        expect(writes()).toHaveLength(1);
      }
    });

    test(`${name} asks nobody in a dry run, in its help, or without a Dispatch server`, async () => {
      const ran = await run([...argv, "--dry-run"], {});
      expect(ran).toMatchObject({ code: 0, err: "" });
      expect(JSON.parse(ran.out)).toEqual(dry);
      const help = await run([...argv, "--help"], {});
      expect(help.code).toBe(0);
      expect(help.out).toContain(`dispatch ${name} --issue`);
      const unset = await run(argv, {});
      expect(unset).toMatchObject({ code: 1, out: "" });
      expect(unset.err).toContain(`dispatch ${name} was not called`);
      expect(sent).toEqual([]);
    });

    test(`${name} sends nothing where the launcher does not say which session runs it`, async () => {
      const ran = await run(argv, {
        DISPATCH_URL: `http://127.0.0.1:${server.port}`,
        DISPATCH_TOKEN: TOKEN,
        [LAUNCHER_SOCKET_VARIABLE]: `${home}/gone.sock`,
      });
      expect(ran).toMatchObject({ code: 1, out: "" });
      expect(ran.err).toContain("launcher");
      expect(sent).toEqual([]);
    });
  }
});
