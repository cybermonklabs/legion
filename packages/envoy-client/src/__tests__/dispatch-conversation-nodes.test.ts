import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";

const directory = temporaryDirectories("dispatch-conversation-nodes");
const ask = "dispatch://DSP-1/ask/01234567-0000-4000-8000-000000000001";
const first = "dispatch://requirement/01234567-0000-4000-8000-000000000002";
const second = "dispatch://requirement/01234567-0000-4000-8000-000000000003";
const check = "dispatch://check/01234567-0000-4000-8000-000000000004";
const route = "/api/v2/issues/DSP-1/node-operations";

interface Answer {
  readonly status: number;
  readonly body: unknown;
}

function written(...nodes: readonly [string, string, string][]): Answer {
  return {
    status: 200,
    body: { nodes: nodes.map(([address, state, revision]) => ({ address, state, revision })) },
  };
}

async function cli(argv: readonly string[], answer: Answer) {
  const root = directory();
  const sent: { method: string; path: string; body: unknown }[] = [];
  let output = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: root,
      DISPATCH_STATE_DIR: root,
      DISPATCH_URL: "https://dispatch.example.com",
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "tree-cli",
    },
    {
      cwd: root,
      stdout: (text) => {
        output += text;
      },
      stderr: (text) => {
        output += text;
      },
      readText: () => {
        throw new Error("this call reads no file");
      },
      fetchImpl: Object.assign(
        keyedLayer(
          async (input: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]) => {
            const request = new Request(input, init);
            const path = new URL(request.url).pathname;
            sent.push({
              method: request.method,
              path,
              body: request.method === "POST" ? await request.json() : null,
            });
            if (path !== route)
              return Response.json({ error: "unexpected route" }, { status: 500 });
            return Response.json(answer.body, { status: answer.status });
          }
        ),
        { preconnect: fetch.preconnect }
      ),
    }
  );
  const ops = sent.map(({ body }) => (body as { ops?: unknown } | null)?.ops);
  return { code, output, sent, ops };
}

test("dispatch requirement proposes a node under an answer and prints its address, state and revision", async () => {
  const text = "A reload keeps every saved row.";
  const run = await cli(
    ["requirement", "--issue", "DSP-1", "--under", ask, "--text", text],
    written([first, "proposed", "41"])
  );
  expect(run.code, run.output).toBe(0);
  expect(run.sent.map(({ method, path }) => `${method} ${path}`)).toEqual([`POST ${route}`]);
  expect(run.ops).toEqual([[{ op: "create", kind: "requirement", text, under: ask }]]);
  expect(run.output).toBe(
    `${first}\nState: proposed. It waits for a person to accept it in the Conversation tab of DSP-1.\nRevision: 41\n`
  );
});

test("a node of a child issue stands under a requirement or a plan step of the parent issue", async () => {
  const text = "The child keeps its order.";
  for (const under of [
    second,
    "dispatch://DSP-9/plan#b-t1",
    "dispatch://DSP-9/artifact/plan-md#b-t1",
  ]) {
    const created = await cli(
      ["requirement", "--issue", "DSP-1", "--under", under, "--text", text],
      written([first, "proposed", "41"])
    );
    expect(created.code, created.output).toBe(0);
    expect(created.ops).toEqual([[{ op: "create", kind: "requirement", text, under }]]);
    const moved = await cli(
      ["requirement", "--issue", "DSP-1", "--node", first, "--under", under],
      written([first, "proposed", "42"])
    );
    expect(moved.code, moved.output).toBe(0);
    expect(moved.ops).toEqual([[{ op: "move", node: first, under }]]);
  }
  const served = await cli(
    ["check", "--issue", "DSP-1", "--serves", second, "--text", text, "--when", "after_merge"],
    written([check, "proposed", "7"])
  );
  expect(served.code, served.output).toBe(0);
  expect(served.ops).toEqual([
    [{ op: "create", kind: "check", text, serves: [second], fields: { when: "after_merge" } }],
  ]);
  for (const [argv, problem] of [
    [
      ["requirement", "--issue", "DSP-1", "--under", "dispatch://DSP-1/plan", "--text", text],
      "dispatch://KEY/plan#b-<id>",
    ],
    [
      ["check", "--issue", "DSP-1", "--serves", first, "--under", "dispatch://DSP-1/plan#b-t1"],
      "--under must be one of",
    ],
    [
      ["requirement", "--issue", "DSP-1", "--under", ask.replace("DSP-1", "DSP-9"), "--text", text],
      "name two issues",
    ],
  ] as const) {
    const refused = await cli(argv, written());
    expect(refused.code, refused.output).toBe(2);
    expect(refused.sent).toEqual([]);
    expect(refused.output).toContain(problem);
  }
});

test("dispatch requirement names each further source with --informed-by, and an edit replaces the list", async () => {
  const comment = "dispatch://DSP-1/comment/01234567-0000-4000-8000-00000000000A";
  const constraint = "dispatch://constraint/01234567-0000-4000-8000-000000000005";
  const created = await cli(
    [
      "requirement",
      "--issue",
      "DSP-1",
      "--under",
      ask,
      "--text",
      "Keep each row.",
      "--informed-by",
      comment,
      "--informed-by",
      constraint,
    ],
    written([first, "proposed", "41"])
  );
  expect(created.code, created.output).toBe(0);
  expect(created.ops).toEqual([
    [
      {
        op: "create",
        kind: "requirement",
        text: "Keep each row.",
        under: ask,
        informed_by: [
          comment.toLowerCase().replace("dispatch://dsp-1", "dispatch://DSP-1"),
          constraint,
        ],
      },
    ],
  ]);
  const edited = await cli(
    [
      "requirement",
      "--issue",
      "DSP-1",
      "--node",
      first,
      "--revision",
      "41",
      "--informed-by",
      constraint,
    ],
    written([first, "settled", "42"])
  );
  expect(edited.code, edited.output).toBe(0);
  expect(edited.ops).toEqual([
    [{ op: "set", node: first, informed_by: [constraint], revision: "41" }],
  ]);
  expect(edited.output).toBe(`${first}\nState: settled.\nRevision: 42\n`);
});

test("an edit of --informed-by names the revision it read, so a source another writer added since is not dropped unseen", async () => {
  const comment = "dispatch://DSP-1/comment/01234567-0000-4000-8000-00000000000a";
  const constraint = "dispatch://constraint/01234567-0000-4000-8000-000000000005";
  const edit = ["requirement", "--issue", "DSP-1", "--node", first];
  const kept = ["--informed-by", comment, "--informed-by", constraint];
  for (const argv of [
    [...edit, ...kept],
    [...edit, "--revision", " ", ...kept],
    [...edit, "--clear-informed-by"],
    [...edit, "--text", "Keep each row.", ...kept],
  ]) {
    const blind = await cli(argv, written([first, "proposed", "43"]));
    expect(blind.code, blind.output).toBe(2);
    expect(blind.sent).toEqual([]);
    expect(blind.output, argv.join(" ")).toContain(
      "--informed-by with --node replaces the whole list, so it needs --revision: `dispatch read --issue DSP-1 --view conversation` prints the node's revision beside its present list"
    );
  }
  const stale = await cli([...edit, "--revision", "41", ...kept], {
    status: 409,
    body: {
      code: "NODE_CHANGED",
      error: `node ${first} changed: revision 41 is not its current revision 42`,
    },
  });
  expect(stale.code).not.toBe(0);
  expect(stale.ops).toEqual([
    [{ op: "set", node: first, informed_by: [comment, constraint], revision: "41" }],
  ]);
  expect(stale.output).toContain(
    "the node changed: read it again with `dispatch read --issue DSP-1 --view conversation` and name its revision"
  );
  const cleared = await cli(
    [...edit, "--revision", "42", "--clear-informed-by"],
    written([first, "proposed", "43"])
  );
  expect(cleared.code, cleared.output).toBe(0);
  expect(cleared.ops).toEqual([[{ op: "set", node: first, informed_by: [], revision: "42" }]]);
});

test("dispatch check stands under its first requirement and sends each field as text", async () => {
  const run = await cli(
    [
      "check",
      "--issue",
      "DSP-1",
      "--serves",
      first.toUpperCase().replace("DISPATCH://REQUIREMENT", "dispatch://requirement"),
      "--serves",
      second,
      "--text",
      "Reload the page and count the rows.",
      "--negative-control",
      "Drop the last row on save.",
      "--surface",
      "browser",
      "--removes",
    ],
    written([check, "settled", "7"])
  );
  expect(run.code, run.output).toBe(0);
  expect(run.ops).toEqual([
    [
      {
        op: "create",
        kind: "check",
        text: "Reload the page and count the rows.",
        serves: [first, second],
        fields: {
          negative_control: "Drop the last row on save.",
          surface: "browser",
          removes: "true",
        },
      },
    ],
  ]);
  expect(run.output).toBe(`${check}\nState: settled.\nRevision: 7\n`);
});

test("an edit sends one operation per change, the revision on the first, and prints the last answer", async () => {
  const run = await cli(
    [
      "check",
      "--issue",
      "DSP-1",
      "--node",
      check,
      "--revision",
      "41",
      "--serves",
      second,
      "--under",
      second,
      "--when",
      "after_merge",
      "--text",
      "Count the rows after the merge.",
    ],
    written([check, "proposed", "42"], [check, "proposed", "43"], [check, "proposed", "44"])
  );
  expect(run.code, run.output).toBe(0);
  expect(run.ops).toEqual([
    [
      { op: "set", node: check, serves: [second], fields: { when: "after_merge" }, revision: "41" },
      { op: "move", node: check, under: second },
      { op: "text", node: check, text: "Count the rows after the merge." },
    ],
  ]);
  expect(run.output).toContain("Revision: 44\n");
  const deleted = await cli(
    ["requirement", "--issue", "DSP-1", "--node", first, "--delete"],
    written([first, "gone", "45"])
  );
  expect(deleted.code, deleted.output).toBe(0);
  expect(deleted.ops).toEqual([[{ op: "delete", node: first }]]);
  expect(deleted.output).toBe(`${first}\nState: gone.\nRevision: 45\n`);
});

test("each refusal of the route prints Dispatch's words and the next step on its line", async () => {
  const create = ["requirement", "--issue", "DSP-1", "--under", ask, "--text", "Keep each row."];
  const edit = ["check", "--issue", "DSP-1", "--node", check, "--when", "before_merge"];
  for (const [argv, status, code, error, step] of [
    [
      create,
      400,
      "NODE_NEEDS_SOURCE",
      "no person answered the ask",
      "ask the person with dispatch ask",
    ],
    [
      edit,
      400,
      "NEGATIVE_CONTROL_REQUIRED",
      "a before_merge check names its negative_control",
      "give --negative-control",
    ],
    [
      [...edit.slice(0, 5), "--revision", "40", "--text", "Count."],
      409,
      "NODE_CHANGED",
      `node ${check} changed: revision 40 is not its current revision 41`,
      "the node changed: read it again with `dispatch read --issue DSP-1 --view conversation` and name its revision",
    ],
    [
      [...edit.slice(0, 5), "--text", "Count."],
      409,
      "NODE_CHANGED",
      `node ${check}: a person wrote the words this write changes, and the write names no revision`,
      "the node changed: read it again with `dispatch read --issue DSP-1 --view conversation` and name its revision",
    ],
    [
      ["requirement", "--issue", "DSP-1", "--node", first, "--delete"],
      409,
      "REQUIREMENT_HAS_CHECKS",
      `deleting ${first} leaves ${check} serving no requirement`,
      "delete the checks it names first",
    ],
    [
      ["check", "--issue", "DSP-1", "--node", check, "--delete"],
      403,
      "DELETE_NOT_PERMITTED",
      `this credential may not move the check ${check} from settled to gone`,
      "ask a person to reject this one in the issue's Conversation tab",
    ],
    [create, 409, "ISSUE_CLOSED", "DSP-1 is done", "write them on an open issue"],
    [
      [...create, "--informed-by", "dispatch://DSP-1/message/01234567-0000-4000-8000-000000000009"],
      400,
      "INFORMED_BY_UNREADABLE",
      "informed_by names a message of DSP-1 that this writer does not read",
      "drop that --informed-by",
    ],
  ] as const) {
    const run = await cli(argv, { status, body: { code, error } });
    expect(run.code, run.output).not.toBe(0);
    expect(run.sent).toHaveLength(1);
    const line = run.output.split("\n").find((text) => text.includes(code)) ?? "";
    expect(line, code).toContain(error);
    expect(line, code).toContain(step);
  }
});

test("the command refuses a call it can judge before it sends anything", async () => {
  const create = ["check", "--issue", "DSP-1", "--text", "Count the rows."];
  for (const [argv, problem] of [
    [["requirement", "--issue", "DSP-1", "--text", "Keep each row."], "--under is required"],
    [
      [
        "requirement",
        "--issue",
        "DSP-1",
        "--under",
        "dispatch://DSP-1/spec#b-r1",
        "--text",
        "Keep.",
      ],
      "--under must be one of",
    ],
    [[...create, "--serves", first], "--negative-control is required for a before_merge check"],
    [[...create, "--serves", check, "--negative-control", "Drop one."], "--serves must be a"],
    [
      [...create, "--serves", first, "--under", second, "--negative-control", "Drop one."],
      `--serves must name ${second}`,
    ],
    [["requirement", "--issue", "DSP-1", "--node", check, "--text", "Keep."], "--node must be a"],
    [["requirement", "--issue", "DSP-1", "--node", first], "--node needs an edit"],
    [
      ["requirement", "--issue", "DSP-1", "--node", first, "--delete", "--text", "Keep."],
      "--delete takes no edit: drop --text",
    ],
    [
      ["requirement", "--issue", "DSP-1", "--node", first, "--informed-by", first],
      "--informed-by must be one of",
    ],
    [
      [...create, "--serves", first, "--negative-control", "Drop one.", "--informed-by", ask],
      "unknown flag --informed-by",
    ],
  ] as const) {
    const run = await cli(argv, written());
    expect(run.code, run.output).toBe(2);
    expect(run.sent).toEqual([]);
    expect(run.output, argv.join(" ")).toContain(problem);
  }
});

const withCheck = [
  "requirement",
  "--issue",
  "DSP-1",
  "--under",
  ask,
  "--text",
  "A reload keeps every saved row.",
  "--check-text",
  "Reload the page and count the rows.",
  "--check-run",
  "bun test reload",
  "--check-surface",
  "browser",
  "--check-negative-control",
  "Drop the last row on save: the count must fail.",
] as const;

test("dispatch requirement proposes its first check in the same write and prints both nodes", async () => {
  const run = await cli(withCheck, written([first, "proposed", "41"], [check, "proposed", "7"]));
  expect(run.code, run.output).toBe(0);
  expect(run.sent.map(({ method, path }) => `${method} ${path}`)).toEqual([`POST ${route}`]);
  expect(run.ops).toEqual([
    [
      { op: "create", kind: "requirement", text: "A reload keeps every saved row.", under: ask },
      {
        op: "create",
        kind: "check",
        text: "Reload the page and count the rows.",
        serves: ["op:1"],
        fields: {
          run: "bun test reload",
          surface: "browser",
          negative_control: "Drop the last row on save: the count must fail.",
        },
      },
    ],
  ]);
  const waits =
    "State: proposed. It waits for a person to accept it in the Conversation tab of DSP-1.";
  expect(run.output).toBe(`${first}\n${waits}\nRevision: 41\n${check}\n${waits}\nRevision: 7\n`);
});

test("a check the command or Dispatch refuses writes no requirement", async () => {
  const withoutControl = withCheck.slice(0, -2);
  const judged = await cli(withoutControl, written());
  expect(judged.code, judged.output).toBe(2);
  expect(judged.sent).toEqual([]);
  expect(judged.output).toContain("--check-negative-control is required for a before_merge check");
  const edit = await cli(
    [
      "requirement",
      "--issue",
      "DSP-1",
      "--node",
      first,
      "--text",
      "Keep.",
      "--check-text",
      "Count.",
    ],
    written()
  );
  expect(edit.code, edit.output).toBe(2);
  expect(edit.sent).toEqual([]);
  expect(edit.output).toContain(
    "the --check-<flag> flags propose the first check of a new requirement"
  );
  const refused = await cli(withCheck, {
    status: 400,
    body: { code: "NODE_OPERATION_INPUT", error: "op 2 (create): the check is refused" },
  });
  expect(refused.code, refused.output).not.toBe(0);
  expect(refused.ops).toEqual([
    [expect.objectContaining({ kind: "requirement" }), expect.objectContaining({ kind: "check" })],
  ]);
  expect(refused.output).not.toContain("dispatch://requirement/");
});

test("--dry-run shows the requirement and its first check and sends nothing", async () => {
  const run = await cli([...withCheck, "--dry-run"], written());
  expect(run.code, run.output).toBe(0);
  expect(run.sent).toEqual([]);
  expect(run.output).toContain('"text": "A reload keeps every saved row."');
  expect(run.output).toContain('"check_text": "Reload the page and count the rows."');
  expect(run.output).toContain(
    '"check_negative_control": "Drop the last row on save: the count must fail."'
  );
});
