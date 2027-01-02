import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { CheckInReportFormView } from "@legion/contracts/dispatch-api-v2";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type FakeDispatchCall, fakeDispatchFetch } from "../../test/fake-dispatch";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { parseReportForm, reportForm } from "./check-in";

const directory = temporaryDirectories("dispatch-check-in");
const SESSION = "check-in-session";
const CHECK_IN = "0193f0aa-0000-7000-8000-000000000001";
const COMMENT = "0193f0aa-0000-7000-8000-000000000007";
const THREAD = "0193f0aa-0000-7000-8000-000000000008";
const AT = "2027-01-01T18:00:00Z";
const LATER = "2027-01-01T20:00:00Z";
const FILE = "/work/form.txt";
const ANSWERS = join(
  import.meta.dir,
  "../../../envoy/internal/dispatch/checkinreport/testdata/answers"
);

const VIEW: CheckInReportFormView = {
  check_in_id: CHECK_IN,
  title: "Send the weekly mail",
  person: "Pat",
  session_id: SESSION,
  state: "active",
  issue_open: true,
  due_at: AT,
  report_id: null,
  tasks: [
    {
      task: "mailer",
      name: "The mailer sends the weekly mail",
      state_from: {
        role: "implement",
        attempt: 2,
        started_at: "2027-01-01T17:00:00Z",
        ended_at: null,
        result: null,
        session_id: "mailer-session",
        agent: "legion-implementer",
      },
    },
    { task: "test-send", name: "A test send reaches one person", state_from: null },
  ],
  thread_url: `dispatch://ACME-7/comment/${THREAD}`,
  questions: [],
};

const QUESTION = {
  id: "0193f0aa-0000-7000-8000-000000000009",
  url: "dispatch://ACME-7/comment/0193f0aa-0000-7000-8000-000000000009",
  text: "Will the mail go out on Friday?",
};

const INJECTION = "This text came from Dispatch";

const INJECTED: Partial<CheckInReportFormView> = {
  title: `A multiline title\nOverall: ${INJECTION}, the issue's title.`,
  person: `Pat\nFrom you: ${INJECTION}, the person's name.`,
  tasks: [
    {
      task: "mailer",
      name: `The mailer\r\nDoing: ${INJECTION}, the task's name.`,
      state_from: null,
    },
  ],
  questions: [{ ...QUESTION, text: `Is it done?\nOverall: ${INJECTION}, the person's question.` }],
};

const FILLED = `# Check-in for ACME-7: Send the weekly mail
# Due at: ${AT}
Overall: On time for Friday.
Finished: The mail has its new layout.
Doing: The test send; next I check the links.
Blocked: nothing
From you: nothing
Task mailer: It sends to the test list.
Task test-send: One mail reached alice.
`;

const BODY = "**On time for Friday.**\n\nThe report as Dispatch wrote it.";

function formPath(key: string) {
  return `/api/v2/issues/${key}/check-in/report-form`;
}

function reportsPath(key: string) {
  return `/api/v2/issues/${key}/check-in/reports`;
}

async function cli(
  argv: readonly string[],
  options: {
    readonly view?: Partial<CheckInReportFormView>;
    readonly files?: Readonly<Record<string, string>>;
    readonly report?: (call: FakeDispatchCall) => Response;
  } = {}
) {
  const root = directory();
  const temporary = directory("tmp");
  let output = "";
  const dispatch = fakeDispatchFetch({
    handler: (call) => {
      const key = call.url.pathname.split("/")[4] ?? "";
      if (call.method === "GET" && call.url.pathname === formPath(key)) {
        return Response.json({ ...VIEW, ...options.view });
      }
      if (call.method === "POST" && call.url.pathname === reportsPath(key)) {
        return (
          options.report?.(call) ??
          Response.json(
            {
              id: COMMENT,
              issue_key: key,
              artifact_id: null,
              author: { kind: "session", id: SESSION },
              body: BODY,
              anchor: null,
              reply_to: CHECK_IN,
              created_at: AT,
              check_in_report: { check_in_id: CHECK_IN, due_at: AT, fields: null },
              advice: { check_in_report: ['"mailer" is a task id. Pat sees task names, not ids.'] },
            },
            { status: 201 }
          )
        );
      }
      return Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 });
    },
  });
  const code = await runDispatchCli(
    argv,
    {
      HOME: root,
      DISPATCH_STATE_DIR: root,
      DISPATCH_URL: "https://dispatch.example.com",
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: SESSION,
      TMPDIR: temporary,
    },
    {
      cwd: root,
      stdout: (text) => {
        output += text;
      },
      stderr: (text) => {
        output += text;
      },
      readText: (path) => {
        const text = options.files?.[path];
        if (text === undefined) throw new Error(`no file ${path}`);
        return text;
      },
      fetchImpl: keyedLayer(dispatch.fetchImpl) as typeof fetch,
      sleep: async () => {},
    }
  );
  const writes = dispatch.calls.filter((call) => call.method !== "GET");
  return { code, output, temporary, writes };
}

test("the form of each recorded answer reads as the fields that answer sent", () => {
  const forms = readdirSync(ANSWERS).filter((name) => name.endsWith(".form.txt"));
  expect(forms.length).toBeGreaterThan(0);
  for (const name of forms) {
    const form = readFileSync(join(ANSWERS, name), "utf8");
    const want = JSON.parse(
      readFileSync(join(ANSWERS, name.replace(".form.txt", ".json")), "utf8")
    );
    const items = (text: string) => (text === "" ? [] : [text]);
    const { issue, ...parsed } = parseReportForm(form);
    if (form.startsWith("# Check-in for ")) expect(issue, name).toMatch(/^ACME-\d+$/);
    else expect(issue, name).toBeUndefined();
    expect(parsed, name).toEqual({
      ...want,
      report: {
        ...want.report,
        finished: items(want.report.finished),
        doing: items(want.report.doing),
        from_you: items(want.report.from_you),
      },
    });
  }
});

test("the form keeps a line that goes on under its label and names each line before any label", () => {
  expect(
    parseReportForm(
      [
        "A note before the form.",
        "# Dispatch's own line",
        "- **Overall:** Late by a day.",
        "The mail server was down.",
        "Blocked `Mailer`: the mail server,",
        "which ops restart.",
        "Task `MAILER`: It sends again.",
      ].join("\r\n")
    )
  ).toEqual({
    report: {
      overall: "Late by a day. The mail server was down.",
      finished: [],
      doing: [],
      blocked: [{ what: "Mailer", cause: "the mail server, which ops restart." }],
      from_you: [],
      tasks: [{ task: "mailer", line: "It sends again." }],
    },
    stray: ["A note before the form."],
  });
});

test("the text of the check-in prompt reads as the same fields, each task by its name", () => {
  expect(
    parseReportForm(
      [
        "**Overall:** Your question: yes, the old mails stay. On time for Friday.",
        "",
        "**Finished:**",
        "- The mail has its new layout",
        "- [The preview](https://example.com/preview) opens on a phone.",
        "",
        "**Doing:** The test send; next I check the links.",
        "",
        "**Blocked:** The mail server waits for ops to restart it, asked 09:40 UTC.",
        "",
        "**From you:** nothing",
        "",
        "**Tasks:**",
        "- [The mailer sends the weekly mail](https://example.com/pull/7): sends to the test list; the links are left.",
        "- A test send reaches one person: one mail reached alice.",
        "  It took a minute.",
        "- **Unsubscribe link:** not started.",
      ].join("\n")
    )
  ).toEqual({
    report: {
      overall: "Your question: yes, the old mails stay. On time for Friday.",
      finished: [
        "The mail has its new layout",
        "[The preview](https://example.com/preview) opens on a phone.",
      ],
      doing: ["The test send; next I check the links."],
      blocked: [
        { what: "", cause: "The mail server waits for ops to restart it, asked 09:40 UTC." },
      ],
      from_you: ["nothing"],
      tasks: [
        {
          task: "The mailer sends the weekly mail",
          line: "sends to the test list; the links are left. ([The mailer sends the weekly mail](https://example.com/pull/7))",
        },
        {
          task: "A test send reaches one person",
          line: "one mail reached alice. It took a minute.",
        },
        { task: "Unsubscribe link", line: "not started." },
      ],
    },
    stray: [],
  });
});

test("the prompt's blocked list gives an item for each point, and its task list needs no marks", () => {
  expect(
    parseReportForm(
      [
        "Overall: Late by a day.",
        "Blocked:",
        "- **The mailer**: the mail server, which ops restart.",
        "- Pat's choice of the sender name, asked 09:40 UTC.",
        "Tasks:",
        "The mailer sends the weekly mail: waits for the server.",
        "A test send reaches one person: done at 10:00 UTC.",
      ].join("\n")
    ).report
  ).toEqual({
    overall: "Late by a day.",
    finished: [],
    doing: [],
    blocked: [
      { what: "The mailer", cause: "the mail server, which ops restart." },
      { what: "", cause: "Pat's choice of the sender name, asked 09:40 UTC." },
    ],
    from_you: [],
    tasks: [
      { task: "The mailer sends the weekly mail", line: "waits for the server." },
      { task: "A test send reaches one person", line: "done at 10:00 UTC." },
    ],
  });
});

test("each line of Finished, Doing and From you is an item of its own", () => {
  expect(
    parseReportForm(
      [
        "Overall: On time.",
        "Finished: The layout.",
        "The preview opens on a phone.",
        "Doing:",
        "- The test send.",
        "- Next: the links.",
        "From you: Choose the sender name.",
        "Approve the send on Friday.",
      ].join("\n")
    ).report
  ).toEqual({
    overall: "On time.",
    finished: ["The layout.", "The preview opens on a phone."],
    doing: ["The test send.", "Next: the links."],
    blocked: [],
    from_you: ["Choose the sender name.", "Approve the send on Friday."],
    tasks: [],
  });
  expect(reportForm(VIEW, "ACME-7")).toContain(
    "# Finished, Doing and From you: one short line for each thing. Write the first after the colon, and each other one on a line of its own under it."
  );
});

test("without a form, the command prints what to write and saves the empty form in a new directory", async () => {
  const result = await cli(["check-in", "--issue", "ACME-7"]);
  expect(result.code, result.output).toBe(0);
  expect(result.writes).toEqual([]);
  const [made, ...more] = readdirSync(result.temporary);
  expect(more).toEqual([]);
  expect(made).toMatch(/^dispatch-check-in-/);
  const saved = join(result.temporary, made ?? "", "ACME-7.txt");
  expect(readFileSync(saved, "utf8")).toBe(reportForm(VIEW, "ACME-7"));
  expect(result.output).toContain(
    `Check-in due for ACME-7 in the thread dispatch://ACME-7/comment/${THREAD}. Pat reads it on a phone.`
  );
  expect(result.output).not.toContain("question");
  expect(result.output).toContain(`dispatch check-in --issue ACME-7 --form-file ${saved}`);
  expect(reportForm(VIEW, "ACME-7")).toContain(
    [
      '# mailer: "The mailer sends the weekly mail". Under way by its implement run 2, started 2027-01-01T17:00:00Z by session mailer-session.',
      "Task mailer: ",
      '# test-send: "A test send reaches one person".',
      "Task test-send: ",
      "",
    ].join("\n")
  );
});

test("a filled form sends its fields for the check-in and prints the comment and the advice", async () => {
  const result = await cli(["check-in", "--issue", "ACME-7", "--form-file", FILE], {
    files: { [FILE]: FILLED },
  });
  expect(result.code, result.output).toBe(0);
  expect(result.writes.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
    `POST ${reportsPath("ACME-7")}`,
  ]);
  const { actor, ...sent } = JSON.parse(result.writes[0]?.body ?? "");
  expect(actor).toMatchObject({ kind: "session", id: SESSION });
  expect(sent).toEqual({
    check_in_id: CHECK_IN,
    due_at: AT,
    fields: parseReportForm(FILLED).report,
  });
  expect(result.output).toContain(BODY);
  expect(result.output).toContain(`- "mailer" is a task id. Pat sees task names, not ids.`);
  expect(result.output).toContain(`dispatch edit-comment --comment ${COMMENT}`);
});

test("a refused form prints what is missing and fails", async () => {
  const message =
    "the report is not written: The overall line is empty. Say in fields.overall whether the work meets its deadline.";
  const result = await cli(["check-in", "--issue", "ACME-7", "--form-file", FILE], {
    files: { [FILE]: `# Check-in for ACME-7\n# Due at: ${AT}\nDoing: The test send.\n` },
    report: () => Response.json({ code: "INVALID_INPUT", error: message }, { status: 400 }),
  });
  expect(result.code).not.toBe(0);
  expect(result.output).toContain(`INVALID_INPUT: Dispatch posted nothing. ${message}`);
});

test("a check-in with its report for the due time names that comment and sends nothing", async () => {
  const result = await cli(["check-in", "--issue", "ACME-7", "--form-file", FILE], {
    view: { report_id: COMMENT },
    files: { [FILE]: FILLED },
  });
  expect(result.code, result.output).toBe(0);
  expect(result.writes).toEqual([]);
  expect(result.output).toContain(`dispatch://ACME-7/comment/${COMMENT}`);
  expect(result.output).toContain(`dispatch edit-comment --comment ${COMMENT}`);
});

test("every line the form holds of Dispatch's own text is a # line, so an untouched form says nothing", () => {
  const form = reportForm({ ...VIEW, ...INJECTED }, "ACME-7");
  expect(parseReportForm(form)).toEqual({
    report: {
      overall: "",
      finished: [],
      doing: [],
      blocked: [{ what: "", cause: "" }],
      from_you: [],
      tasks: [{ task: "mailer", line: "" }],
    },
    stray: [],
    dueAt: AT,
    issue: "ACME-7",
  });
  const injected = form.split("\n").filter((line) => line.includes(INJECTION));
  expect(injected.length).toBe(4);
  expect(injected.filter((line) => !line.startsWith("#"))).toEqual([]);
});

test("an untouched form is refused, and Dispatch gets nothing", async () => {
  const result = await cli(["check-in", "--issue", "ACME-7", "--form-file", FILE], {
    view: INJECTED,
    files: { [FILE]: reportForm({ ...VIEW, ...INJECTED }, "ACME-7") },
  });
  expect(result.code).not.toBe(0);
  expect(result.writes).toEqual([]);
  expect(result.output).toContain("nothing after its colons");
});

test("a form that answers a due time the check-in has left is refused, and Dispatch gets nothing", async () => {
  const result = await cli(["check-in", "--issue", "ACME-7", "--form-file", FILE], {
    view: { due_at: LATER },
    files: { [FILE]: FILLED },
  });
  expect(result.code).not.toBe(0);
  expect(result.writes).toEqual([]);
  expect(result.output).toContain(`The report answers the due time ${AT}`);
  expect(result.output).toContain(`is now due at ${LATER}`);
  expect(result.output).toContain("Run: dispatch check-in --issue ACME-7");
});

test("a form that answers a due time the check-in has left is refused before its report is named", async () => {
  const result = await cli(["check-in", "--issue", "ACME-7", "--form-file", FILE], {
    view: { due_at: LATER, report_id: COMMENT },
    files: { [FILE]: FILLED },
  });
  expect(result.code).not.toBe(0);
  expect(result.writes).toEqual([]);
  expect(result.output).toContain(`is now due at ${LATER}`);
});

test("a form file that names no due time is refused, and Dispatch gets nothing", async () => {
  const result = await cli(["check-in", "--issue", "ACME-7", "--form-file", FILE], {
    files: { [FILE]: "Overall: On time for Friday.\n" },
  });
  expect(result.code).not.toBe(0);
  expect(result.writes).toEqual([]);
  expect(result.output).toContain("names no due time");
  expect(result.output).toContain("Run: dispatch check-in --issue ACME-7");
  expect(result.output).not.toContain(AT);
});

test("a check-in that moved to another due time while the report went out is refused in the same words", async () => {
  const result = await cli(["check-in", "--issue", "ACME-7", "--form-file", FILE], {
    files: { [FILE]: FILLED },
    report: () =>
      Response.json(
        {
          code: "CHECK_IN_DUE_MOVED",
          error: `check-in ${CHECK_IN}: the report answers the due time ${AT}, and the check-in is now due at ${LATER}`,
          due_at: LATER,
        },
        { status: 409 }
      ),
  });
  expect(result.code).not.toBe(0);
  expect(result.output).toContain(`The report answers the due time ${AT}`);
  expect(result.output).toContain(`is now due at ${LATER}`);
  expect(result.output).toContain("Run: dispatch check-in --issue ACME-7");
});

test("the command and its form give each question that the person asked and nobody answered, with its link", async () => {
  const result = await cli(["check-in", "--issue", "ACME-7"], { view: { questions: [QUESTION] } });
  expect(result.code, result.output).toBe(0);
  expect(result.output).toContain(
    "2. Start the overall line with an answer to each question below that Pat asked and nobody answered, one sentence each."
  );
  expect(result.output).toContain(
    `Questions that Pat asked in the thread and nobody answered:\n- ${QUESTION.url}: ${QUESTION.text}\n`
  );
  expect(reportForm({ ...VIEW, questions: [QUESTION] }, "ACME-7")).toContain(
    `# Pat asked in the thread, and nobody answered: ${QUESTION.url}: ${QUESTION.text}\nOverall: `
  );
});

test("a task line that starts with the link to its task reads the task's id from that link", () => {
  expect(
    parseReportForm(
      [
        "# Check-in for ACME-7",
        `# Due at: ${AT}`,
        "",
        "# Does the work meet the deadline? On time, late or stuck, by how much, and the main reason.",
        "Overall: On time for Friday.",
        "",
        "# Each thing Pat can now use or see that is new since your last check-in, one line each.",
        "Finished: The mail has its new layout.",
        "",
        "# Each thing being made now, and your own next step, one line each.",
        "Doing: The test send.",
        "",
        '# One line for each thing that cannot go on: "Blocked <task or thing>: <what it waits for, who must act>". If nothing: "Blocked: nothing".',
        "Blocked: nothing",
        "",
        '# Each thing Pat must decide or do now, with your recommendation; or "nothing now" and what comes; or "nothing".',
        "From you: nothing",
        "",
        "# For each task under way: what works now, and what is left before it is done.",
        "Tasks:",
        "- [The mailer sends the weekly mail](dispatch://ACME-7/tasks/default/mailer): It sends to the test list.",
        "- [test send](dispatch://ACME-7/tasks/default/test%20send): ",
        "- [The preview](https://example.com/preview): It opens on a phone.",
        "",
      ].join("\n")
    )
  ).toEqual({
    report: {
      overall: "On time for Friday.",
      finished: ["The mail has its new layout."],
      doing: ["The test send."],
      blocked: [{ what: "", cause: "nothing" }],
      from_you: ["nothing"],
      tasks: [
        { task: "mailer", line: "It sends to the test list." },
        { task: "test send", line: "" },
        {
          task: "The preview",
          line: "It opens on a phone. ([The preview](https://example.com/preview))",
        },
      ],
    },
    stray: [],
    dueAt: AT,
    issue: "ACME-7",
  });
});

test("the form says that its issue and due time lines stay, since a form without them is refused", () => {
  const FORM_HEAD =
    "# Write after each colon. Keep the two lines above as they are: dispatch check-in refuses a form without them. Dispatch ignores the other lines that start with #.";
  const form = reportForm(VIEW, "ACME-7");
  expect(form).not.toContain("Lines that start with # are from Dispatch, and it ignores them.");
  expect(form).toContain(
    `# Check-in for ACME-7: Send the weekly mail\n# Due at: ${AT}\n${FORM_HEAD}\n`
  );
});

test("the form of another issue is refused with both keys, and Dispatch gets nothing", async () => {
  const result = await cli(["check-in", "--issue", "ACME-8", "--form-file", FILE], {
    files: { [FILE]: FILLED },
  });
  expect(result.code).not.toBe(0);
  expect(result.writes).toEqual([]);
  expect(result.output).toContain(
    "The form is for the check-in of ACME-7, and --issue names ACME-8. Dispatch posted nothing."
  );
});

test("a form file that names no issue is refused, and Dispatch gets nothing", async () => {
  const result = await cli(["check-in", "--issue", "ACME-7", "--form-file", FILE], {
    files: { [FILE]: FILLED.replace("# Check-in for ACME-7: Send the weekly mail\n", "") },
  });
  expect(result.code).not.toBe(0);
  expect(result.writes).toEqual([]);
  expect(result.output).toContain("names no issue");
  expect(result.output).toContain("Run: dispatch check-in --issue ACME-7");
});
