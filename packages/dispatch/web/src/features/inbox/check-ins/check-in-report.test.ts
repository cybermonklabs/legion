import { beforeAll, expect, test } from "bun:test";
import type { Actor, CommentWithTrees } from "@legion/contracts";
import {
  loadedEngine,
  type MarkdownEngine,
  warmMarkdownRenderer,
} from "../../refs/markdown-engine";
import {
  type CheckInReportFields,
  checkInReport,
  checkInSentence,
  linkedAsks,
  saysNothing,
} from "./check-in-report";
import { reportInText } from "./comment-report";

let engine: MarkdownEngine;

beforeAll(async () => {
  await warmMarkdownRenderer();
  const loaded = loadedEngine();
  if (loaded === undefined) throw new Error("the Markdown engine did not load");
  engine = loaded;
});

const AGENT: Actor = { id: "session-1", kind: "session" };
const READER: Actor = { id: "lead@example.test", kind: "user" };

const FIELDS: CheckInReportFields = {
  blocked: [],
  doing: ["Prove the second statement."],
  finished: ["The first statement is proved."],
  from_you: [],
  overall: "On track: one of two statements is proved.",
  tasks: [],
};

function comment(
  id: string,
  author: Actor,
  body: string,
  extra: Partial<CommentWithTrees> = {}
): CommentWithTrees {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: null,
    author,
    body,
    broadcast_id: null,
    created_at: `2027-01-01T0${id.length}:00:00Z`,
    deleted_at: null,
    deleted_by: null,
    deliveries: null,
    direct_session_id: null,
    edited_at: null,
    id,
    issue_key: "CORE-1",
    mentions: null,
    reply_block: null,
    reply_to: "root",
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...extra,
  };
}

function report(id: string, fields: CheckInReportFields | undefined): CommentWithTrees {
  const mark = { check_in_id: "check-in-1", due_at: "2027-01-01T04:00:00Z" };
  return comment(id, AGENT, "The report in words.", {
    check_in_report: fields === undefined ? mark : { ...mark, fields },
  });
}

test("a check-in's head is the agent's newest message, a free answer after the report included, headed by its first sentence; the newest report's fields stay under it with their comment and time; a person's message changes neither", () => {
  const newest = report("newest", FIELDS);
  const free = comment("free", AGENT, "A free answer. It says more.");
  const read = checkInReport([
    report("older", { ...FIELDS, overall: "An older report." }),
    newest,
    free,
    comment("question", READER, "How does it stand?"),
  ]);
  expect(read).toEqual({
    at: free.created_at,
    author: AGENT,
    commentId: "free",
    fields: FIELDS,
    headline: "A free answer.",
    report: { at: newest.created_at, commentId: "newest" },
  });
  const reported = checkInReport([free, newest, comment("question", READER, "And now?")]);
  expect(reported?.commentId).toBe("newest");
  expect(reported?.headline).toBe(FIELDS.overall);
  expect(reported?.report).toEqual({ at: newest.created_at, commentId: "newest" });
  expect(
    checkInReport([free, { ...newest, deleted_at: "2027-01-01T09:00:00Z" }])?.report,
    "a deleted report leaves no fields"
  ).toBeUndefined();
});

test("a message's sentence keeps the word Overall where it begins a sentence and cuts it only as a label, in bold or not; a report's sentence is its overall line", () => {
  const sentence = (firstLine: string) => checkInSentence({ firstLine, overall: undefined });
  expect(sentence("Overall we are stopped. Roll back now.")).toBe("Overall we are stopped.");
  for (const line of [
    "Overall: stopped. Roll back.",
    "**Overall:** stopped. Roll back.",
    "__Overall__: stopped. Roll back.",
    "  OVERALL :  stopped. Roll back.",
  ]) {
    expect(sentence(line), line).toBe("stopped. Roll back.");
  }
  expect(checkInSentence({ firstLine: "**Overall:** words.", overall: "The report's line." })).toBe(
    "The report's line."
  );
});

test("with no report in the form, the head is the newest agent's answer, headed by its first sentence; the reader's own words and deleted answers are passed over", () => {
  const read = checkInReport([
    comment("a", AGENT, "An old answer."),
    report("bb", undefined),
    comment("ccc", AGENT, "The gateway held v1.2 of the load! Then it failed."),
    comment("dddd", AGENT, "A newer answer, deleted. It goes on.\nAnd on.", {
      deleted_at: "2027-01-01T09:00:00Z",
    }),
    comment("eeeee", READER, "Thanks."),
  ]);
  expect(read?.commentId).toBe("ccc");
  expect(read?.fields).toBeUndefined();
  expect(read?.headline).toBe("The gateway held v1.2 of the load!");
});

test("a check-in no agent has answered has no head report", () => {
  expect(checkInReport([])).toBeUndefined();
  expect(checkInReport([comment("a", READER, "Where does it stand?")])).toBeUndefined();
  expect(checkInReport([comment("a", AGENT, "   ")])).toBeUndefined();
});

test("a report's text says nothing by the server's own rule: empty, a dash, or a word such as nothing, none, tbd or n/a, in any case and with any marks around it", () => {
  for (const text of [
    "",
    "  ",
    "Nothing",
    "nothing.",
    "None",
    "NONE.",
    "-",
    "--",
    "...",
    "tbd",
    "TODO",
    "n/a",
    "unclear",
    "**none**",
    "`nothing`",
  ]) {
    expect(saysNothing(text), text).toBe(true);
  }
  for (const text of ["Nothing from you until Monday.", "None of the tests fail.", "no"]) {
    expect(saysNothing(text), text).toBe(false);
  }
});

test("the questions an item links are the links to questions that its Markdown draws, in either form, each once; a code span holds none, and other links are not questions", () => {
  expect(
    linkedAsks(
      engine,
      "Set [the price](dispatch://CORE-1/ask/11111111-1111-4111-8111-111111111111), see dispatch://CORE-2/ask/22222222-2222-4222-8222-222222222222 and [again](dispatch://CORE-1/ask/11111111-1111-4111-8111-111111111111); [a comment](dispatch://CORE-1/comment/33333333-3333-4333-8333-333333333333) and https://example.test/ask/33333333-3333-4333-8333-333333333333"
    )
  ).toEqual(["11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"]);
  expect(linkedAsks(engine, "Send the mail.")).toEqual([]);
  expect(
    linkedAsks(
      engine,
      "Written as code: `dispatch://CORE-1/ask/11111111-1111-4111-8111-111111111111`, and ``see [it](/issues/CORE-1/asks/22222222-2222-4222-8222-222222222222)``"
    ),
    "a code span holds no link"
  ).toEqual([]);
  expect(
    linkedAsks(
      engine,
      "[Choose](/issues/CORE-1/asks/44444444-4444-4444-8444-444444444444) and [the page](/issues/CORE-1)"
    ),
    "a link to the question's page is a link to the question"
  ).toEqual(["44444444-4444-4444-8444-444444444444"]);
});

const FORM_BODY = [
  "**Overall:** Late by a day: the mail provider has not opened our account.",
  "**Finished:** The export works for every customer.",
  "**Doing:**",
  "- Sending each file by email.",
  "- My next step: a test with a real mailbox,",
  "  which needs the account.",
  "**Blocked:**",
  "- **Billing data:** The finance team has not said which month to use.",
  "- Waits for the provider to open the account.",
  "**From you:** Ask finance which month to bill; I recommend December.",
  "**Tasks:**",
  "- export: Works for all customers.",
  "- mailer: Sends to one test address.",
].join("\n");

const FORM_FIELDS: CheckInReportFields = {
  blocked: [
    { cause: "The finance team has not said which month to use.", what: "Billing data" },
    { cause: "Waits for the provider to open the account.", what: "" },
  ],
  doing: [
    "Sending each file by email.",
    "My next step: a test with a real mailbox, which needs the account.",
  ],
  finished: ["The export works for every customer."],
  from_you: ["Ask finance which month to bill; I recommend December."],
  overall: "Late by a day: the mail provider has not opened our account.",
  tasks: [
    { line: "Works for all customers.", task: "export" },
    { line: "Sends to one test address.", task: "mailer" },
  ],
};

test("an agent's comment that writes the check-in form reads as a report: each heading's list items are its items, a line under an item joins it, a bold name names a blocked thing, and each task item is its task and line", () => {
  expect(reportInText(FORM_BODY)).toEqual(FORM_FIELDS);
  const written = comment("form", AGENT, FORM_BODY);
  const free = comment("freer", AGENT, "A free answer. It says more.");
  expect(checkInReport([written])).toEqual({
    at: written.created_at,
    author: AGENT,
    commentId: "form",
    fields: FORM_FIELDS,
    headline: FORM_FIELDS.overall,
    report: { at: written.created_at, commentId: "form" },
  });
  const after = checkInReport([written, free, comment("q", READER, "And now?")]);
  expect(after?.commentId, "a free answer after it leads").toBe("freer");
  expect(after?.headline).toBe("A free answer.");
  expect(after?.fields).toEqual(FORM_FIELDS);
  expect(after?.report).toEqual({ at: written.created_at, commentId: "form" });
  expect(
    checkInReport([comment("person", READER, FORM_BODY)]),
    "a person's comment in the form is no report"
  ).toBeUndefined();
  expect(checkInReport([written, comment("person", READER, FORM_BODY)])?.report?.commentId).toBe(
    "form"
  );
});

test("a comment in the form may leave headings out: the lines above the first heading are its overall line, and the form's own lines name a blocked thing and a task", () => {
  expect(
    reportInText(
      [
        "On time for 3 Jan.",
        "",
        "Doing: The export.",
        "Blocked mailer: Waits for the provider; I asked on 31 Dec.",
        "Task `Export`: Works for all customers.",
      ].join("\n")
    )
  ).toEqual({
    blocked: [{ cause: "Waits for the provider; I asked on 31 Dec.", what: "mailer" }],
    doing: ["The export."],
    finished: [],
    from_you: [],
    overall: "On time for 3 Jan.",
    tasks: [{ line: "Works for all customers.", task: "export" }],
  });
  const untitled = checkInReport([
    comment("a", AGENT, "**Doing:** The export.\n**Blocked:** nothing"),
  ]);
  expect(untitled?.fields?.overall).toBe("");
  expect(untitled?.fields?.blocked).toEqual([{ cause: "nothing", what: "" }]);
  expect(untitled?.headline, "with no overall line, its first sentence heads it").toBe(
    "**Doing:** The export."
  );
});

test("a heading of the form may be written as Markdown: a label in bold or italic, with the colon inside or after, a # heading, in any case", () => {
  expect(
    reportInText(
      [
        "## Overall",
        "On time.",
        "### finished: The export.",
        "__Doing__: The mailer.",
        "BLOCKED: nothing",
        "**From you**: nothing",
        "*Tasks:*",
        "1. export: Works.",
      ].join("\n")
    )
  ).toEqual({
    blocked: [{ cause: "nothing", what: "" }],
    doing: ["The mailer."],
    finished: ["The export."],
    from_you: ["nothing"],
    overall: "On time.",
    tasks: [{ line: "Works.", task: "export" }],
  });
});

test("a comment whose headings are out of the form's order, or hold one the form does not have, or have none but Overall, stays a plain comment, as a free answer does", () => {
  const plain = [
    "**Overall:** On time.\n**Doing:** The mailer.\n**Finished:** The export.",
    "**Overall:** On time.\n**Tasks:**\n- export: Works.\n**Blocked:** nothing",
    "**Overall:** On time.\n**Finished:** The export.\n**Risks:** The provider.\n**Doing:** The mailer.",
    "Overall: On time.\nFinished: The export.\n## Notes\nDoing: The mailer.",
    "**Overall:** On time.\n*Next*: The mailer.\n**Doing:** The export.",
    "Overall: stopped. Roll back.\nThe second line of a free answer.",
    "The gateway held the load. Then it failed.\nNote: we roll back now.",
  ];
  for (const body of plain) {
    expect(reportInText(body), body).toBeUndefined();
    const read = checkInReport([comment("a", AGENT, body)]);
    expect(read?.fields, body).toBeUndefined();
    expect(read?.report, body).toBeUndefined();
  }
  expect(checkInReport([comment("a", AGENT, plain[0] ?? "")])?.headline).toBe("On time.");
});

test("where Dispatch recorded a report's fields, they win over the fields its text holds", () => {
  const recorded = comment("recorded", AGENT, FORM_BODY, {
    check_in_report: { check_in_id: "check-in-1", due_at: "2027-01-01T04:00:00Z", fields: FIELDS },
  });
  const read = checkInReport([recorded]);
  expect(read?.fields).toEqual(FIELDS);
  expect(read?.headline).toBe(FIELDS.overall);
});

test("each line of a comment in the form stays in its report: above the first heading, after a colon, under a list item, between items, and in each part", () => {
  const lines: readonly (readonly [string, string])[] = [
    ["A line above the headings.", "A line above the headings."],
    ["**Overall:** The overall line.", "The overall line."],
    ["Its second line.", "Its second line."],
    ["**Finished:** The first thing finished.", "The first thing finished."],
    ["The second thing finished.", "The second thing finished."],
    ["**Doing:**", ""],
    ["- One thing being made,", "One thing being made,"],
    ["a line under it.", "a line under it."],
    ["", ""],
    ["A line after a blank line.", "A line after a blank line."],
    ["* Another thing being made.", "Another thing being made."],
    ["**Blocked:** nothing yet,", "nothing yet,"],
    [
      "- [The mailer](https://example.test/mailer): Waits for the provider.",
      "Waits for the provider.",
    ],
    ["  It opens on Monday.", "It opens on Monday."],
    ["**From you:**", ""],
    ["1. Choose the month.", "Choose the month."],
    ["2. Say yes to the price.", "Say yes to the price."],
    ["**Tasks:**", ""],
    ["**Export:** Works.", "Works."],
    ["A task line with no name.", "A task line with no name."],
  ];
  const fields = reportInText(lines.map(([line]) => line).join("\n"));
  if (fields === undefined) throw new Error("the comment did not read as a report");
  const said = [
    fields.overall,
    ...fields.finished,
    ...fields.doing,
    ...fields.blocked.flatMap((item) => [item.what, item.cause]),
    ...fields.from_you,
    ...fields.tasks.flatMap((item) => [item.task, item.line]),
  ].join("\n");
  for (const [line, words] of lines) expect(said, line).toContain(words);
  expect(fields.overall).toBe("A line above the headings. The overall line. Its second line.");
  expect(fields.finished).toEqual(["The first thing finished.", "The second thing finished."]);
  expect(fields.doing).toEqual([
    "One thing being made, a line under it.",
    "A line after a blank line.",
    "Another thing being made.",
  ]);
  expect(fields.blocked).toEqual([
    { cause: "nothing yet,", what: "" },
    { cause: "Waits for the provider. It opens on Monday.", what: "The mailer" },
  ]);
  expect(fields.from_you).toEqual(["Choose the month.", "Say yes to the price."]);
  expect(fields.tasks).toEqual([
    { line: "Works.", task: "Export" },
    { line: "A task line with no name.", task: "" },
  ]);
});
