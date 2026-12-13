import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  DAY,
  type Mark,
  projectMark,
  ROUTES,
  stamp,
} from "../../scripts/expert-path/expert-path-inputs";
import { checkRecord, renderReport } from "../../scripts/expert-path/expert-path-record";
import { makeReport } from "../../scripts/expert-path/expert-path-report";
import type { ReportRow, Step } from "../../scripts/expert-path/expert-path-schema";
import {
  allSteps,
  build,
  cli,
  deliveryParts,
  deliveryRow,
  figures,
  firstScreens,
  login,
  markEnvelope,
  NO_EXTERNAL_IO,
  otherBuild,
  pods,
  readFlags,
  requestText,
  required,
  scope,
  servers,
  timingRow,
  twoBuilds,
  window,
  withoutDeliverySplits,
} from "./expert-path-timing-fixtures";

const dirs = temporaryDirectories("expert-path-timing");

test("first screens, delivery and display give the hand-counted median, nearest-rank p90 and maximum", () => {
  const { rows } = makeReport(allSteps());
  const expected = [
    ...firstScreens.map(([step, , , , offset]) => [step, offset] as const),
    ["delivery", 70],
    ["display", 20],
  ] as const;
  for (const [step, offset] of expected) {
    expect(figures(rows, step, "configured")).toEqual({
      count: 20,
      median: offset + 10.5,
      p90: offset + 18,
      max: offset + 20,
    });
    expect(figures(rows, step, "all")).toEqual({
      count: 40,
      median: offset + 20.5,
      p90: offset + 36,
      max: offset + 40,
    });
  }
});

test("a slow p90 refuses output and names the step without reviewed evidence", () => {
  const input = allSteps();
  input.marks = input.marks.map((mark) =>
    mark.name === "dispatch.inbox.open" ? { ...mark, elapsed: 201, pressToMark: 201 } : mark
  );
  expect(() => makeReport(input)).toThrow(
    /Inbox open row: p90 exceeds 200 ms without a reviewed cause/
  );
  const cause = "The browser trace identifies a long task before the result appears.";
  const reviewed = [
    {
      row: `inbox-open / Whole step / configured / ${build}`,
      sample: "rum:inbox-open-18,request:press-inbox-open-18",
      cause,
      evidence: "https://rum.example.test/trace/18",
    },
    {
      row: `inbox-open / Whole step / all / ${build}`,
      sample: "rum:inbox-open-36,request:press-inbox-open-36",
      cause,
      evidence: "https://rum.example.test/trace/36",
    },
  ] as const;
  expect(() =>
    makeReport({ ...input, reviewed: [{ ...reviewed[0], sample: "rum:older" }] })
  ).toThrow(/Inbox open row: p90 exceeds 200 ms without a reviewed cause/);
  const linked = new Set<string>();
  const sources = {
    ...input.sources,
    rum: (mark: Mark) => ({
      id: `rum:${mark.id}`,
      url: () => {
        linked.add(mark.id);
        return `https://rum.example.test/mark/${mark.id}`;
      },
    }),
  };
  const markdown = renderReport(makeReport({ ...input, reviewed, sources }), [], []);
  expect(markdown).toContain("https://rum.example.test/trace/18");
  expect(markdown).toContain(
    "[rum:inbox-open-18](<https://rum.example.test/mark/inbox-open-18>), request:press-inbox-open-18"
  );
  expect(linked.has("inbox-open-1")).toBeFalse();
  checkRecord(markdown);
});

test("the current historical validator requires named press rows, enough events and linked causes", () => {
  const input = allSteps();
  const markdown = renderReport(makeReport({ ...input, selection: undefined, marks: [] }), [], []);
  const canonical = (text: string) =>
    text
      .split("\n")
      .map((line) =>
        line.startsWith("|")
          ? line.replaceAll(/\s*\|\s*/g, "|").replaceAll(/\(<([^<>\n]+)>\)/g, "($1)")
          : line
      )
      .join("\n");
  const answer = "Issue A answer ask";
  const whole = timingRow(markdown, answer, "Whole step", "Configured login");
  const server = timingRow(markdown, answer, `Server POST ${ROUTES.askAnswer}`, "Configured login");
  const values = "| 20 | 20.5 | 28 | 30 |";
  expect(server).toContain(values);
  const slow = server.replace(values, "| 20 | 20.5 | 201 | 202 |");
  const cause = "A profile shows the request waiting for a database connection.";
  const linked = slow.replace(
    /\| — \|$/,
    `| ${cause} [Reviewed evidence](<https://logs.example.test/request>) |`
  );
  checkRecord(canonical(markdown.replace(server, linked)));
  for (const [invalid, error] of [
    [markdown.replace(`${whole}\n`, ""), `${answer}: missing timing row`],
    [markdown.replace(`${server}\n`, ""), `${answer}: missing Server POST ${ROUTES.askAnswer}`],
    [
      markdown.replace(server, server.replace(values, "| 19 | 20.5 | 28 | 30 |")),
      `${answer}: 19 events cannot give figures`,
    ],
    [markdown.replace(server, slow), `${answer}: p90 exceeds 200 ms without a reviewed cause`],
    [
      markdown.replace(whole, whole.replace(answer, "Unknown timing step")),
      "Timing table: invalid row.",
    ],
    [
      markdown.replace(/Timing report format: \d+\./, "$&\n$&"),
      "Unsupported timing report format.",
    ],
    [
      markdown.replace(server, server.replace(ROUTES.askAnswer, ROUTES.issueComments)),
      `${answer}: invalid timing part.`,
    ],
  ] as const) {
    expect(() => checkRecord(canonical(invalid))).toThrow(error);
  }
  // Without its format line, a current record reads as the first record's format and fails it.
  expect(() =>
    checkRecord(canonical(markdown.replace(/Timing report format: \d+\.\n\n/, "")))
  ).toThrow();
  for (const [title, route] of [
    ["Issue A answer ask", ROUTES.askAnswer],
    ["Issue A post comment", ROUTES.issueComments],
    ["Issue B answer ask", ROUTES.askAnswer],
    ["Issue B post comment", ROUTES.issueComments],
  ] as const) {
    for (const cohort of ["Configured login", "All people"]) {
      for (const [part, error] of [
        ["Whole step", `${title}: missing timing row for ${cohort}.`],
        [`Server POST ${route}`, `${title}: missing Server POST ${route} row for ${cohort}.`],
      ] as const) {
        const row = timingRow(markdown, title, part, cohort);
        expect(() => checkRecord(canonical(markdown.replace(`${row}\n`, "")))).toThrow(error);
      }
    }
  }
});

test("the actual reader refuses a slow request p90 before it prints Markdown", async () => {
  const local = join(dirs(), "slow.log");
  const lines = Array.from({ length: 20 }, (_, i) =>
    requestText(i + 1).replace(`elapsed_ms=${i + 1} `, `elapsed_ms=${2501 + i} `)
  );
  await Bun.write(local, lines.join("\n"));
  const run = await cli([...readFlags, "--log-file", local]);
  expect(run.status).toBe(2);
  expect(run.stderr).toContain("Inbox first screen: p90 exceeds 2500 ms without a reviewed cause");
  expect(run.stdout).toBe("");
});

test("the report validator requires every split row and keeps the below-20 and cause checks", async () => {
  const input = allSteps();
  const use = input.marks.filter((mark) => mark.id !== "inbox-open-20");
  const summary = makeReport({ ...input, marks: use });
  expect(figures(summary.rows, "inbox-open", "configured")).toEqual({
    count: 19,
    median: undefined,
    p90: undefined,
    max: undefined,
  });
  expect(figures(summary.rows, "inbox-open", "all").count).toBe(39);
  const markdown = renderReport(summary, [], []);
  const good = timingRow(markdown, "Inbox open row", "Whole step", "Configured login");
  expect(good).toContain("| 19 | — | — | — |");
  const numbered = markdown.replace(good, good.replace("| 19 | — | — | — |", "| 19 | 1 | 2 | 3 |"));
  const slow = markdown.replace(good, good.replace("| 19 | — | — | — |", "| 20 | 1 | 201 | 202 |"));
  const missing = markdown.replace(`${good}\n`, "");
  const split = deliveryRow(markdown, deliveryParts[2], "All people");
  const missingSplit = markdown.replace(`${split}\n`, "");
  const directory = dirs();
  const offline = join(directory, "no-external-io.js");
  await Bun.write(offline, NO_EXTERNAL_IO);
  const cases = [
    [markdown, ""],
    [missingSplit, "missing Stream store to estimated plugin receipt row for All people"],
    [withoutDeliverySplits(markdown), "missing Send request entry to accept request entry row"],
    [numbered, "Inbox open row: 19 events cannot give figures"],
    [slow, "Inbox open row: p90 exceeds 200 ms without a reviewed cause"],
    [missing, "Inbox open row: missing timing row"],
    [markdown.replace(/Timing report format: \d+\.\n\n/, ""), true],
  ] as const;
  for (const [i, [content, error]] of cases.entries()) {
    const path = join(directory, `record-${i}.md`);
    await Bun.write(path, content);
    const run = await cli(["--check-record", path], undefined, offline);
    expect(run.status).toBe(error ? 2 : 0);
    if (error) {
      if (typeof error === "string") expect(run.stderr).toContain(error);
      expect(run.stdout).toBe("");
    } else expect(run.stdout).toContain("passes validation");
  }
});

test("a step widens both cohorts and all parts together and rejects a differently cased asset", () => {
  const input = allSteps();
  const raw = markEnvelope("wrong-build", window.from + 100, "dispatch.inbox.open", "/", login, {
    web_build: build.toLowerCase(),
    duration_ms: 1,
    render_source: "element",
  });
  expect(projectMark(raw, scope)).toBeUndefined();
  const mark = required(input.marks.find((row) => row.id === "inbox-open-20"));
  const marks = input.marks.map((row) => (row === mark ? { ...row, at: row.at + DAY } : row));
  const requests = input.requests.map((row) =>
    row.requestId === mark.requestId
      ? { ...row, at: row.at + DAY, handlerTime: stamp(row.at + DAY) }
      : row
  );
  const { rows } = makeReport({
    ...input,
    marks,
    requests,
    window: { ...window, to: window.to + 2 * DAY },
  });
  const part = rows.filter((row) => row.step === "inbox-open" && row.part === "Whole step");
  expect(part.map(({ cohort, count, window }) => [cohort, count, window.to])).toEqual([
    ["configured", 20, window.to + DAY],
    ["all", 40, window.to + DAY],
  ]);
  for (const row of rows.filter((each) => each.step === "inbox-open")) {
    expect(row.window).toEqual({ from: window.from, to: window.to + DAY });
  }
});

const firstBuild = `Server ${servers[0]}, asset ${build}`;
const secondBuild = `Server ${servers[1]}, asset ${otherBuild}`;
const unattributed = "Unattributed server build";
const noFigures = { median: undefined, p90: undefined, max: undefined };
const overlapping = [
  { since: window.from - DAY / 2, until: window.to },
  { since: window.from + 1000, until: undefined },
] as const;

function share(
  rows: readonly ReportRow[],
  step: Step,
  cohort: "all" | "configured",
  label: string,
  part = "Whole step"
) {
  const { count, median, p90, max } = required(
    rows.find(
      (row) =>
        row.step === step && row.part === part && row.cohort === cohort && row.build === label
    )
  );
  return { count, median, p90, max };
}

test("two back-to-back builds give one day with each build's rows beside the day's own", () => {
  const switchAt = window.from + 102_500;
  const backToBack = [
    { since: window.from - DAY / 2, until: switchAt },
    { since: switchAt, until: undefined },
  ] as const;
  const summary = makeReport(twoBuilds(backToBack, (n) => n > 20));
  const { rows } = summary;
  // The Inbox first screen of event n takes 10 + n ms; the second build served n from 21 on.
  expect(figures(rows, "inbox-first", "all")).toEqual({
    count: 40,
    median: 30.5,
    p90: 46,
    max: 50,
  });
  expect(share(rows, "inbox-first", "all", firstBuild)).toEqual({
    count: 20,
    median: 20.5,
    p90: 28,
    max: 30,
  });
  expect(share(rows, "inbox-first", "all", secondBuild)).toEqual({
    count: 20,
    median: 40.5,
    p90: 48,
    max: 50,
  });
  expect(share(rows, "inbox-first", "all", unattributed)).toEqual({ count: 0, ...noFigures });
  // Every event of the configured login came before the switch.
  expect(share(rows, "inbox-first", "configured", secondBuild)).toEqual({ count: 0, ...noFigures });
  // The event log names no pod, so its part of a delivery counts as unattributed.
  const database = "Database creation to attempt 1 accept";
  expect(share(rows, "delivery", "all", unattributed, database).count).toBe(40);
  expect(share(rows, "delivery", "all", firstBuild, database).count).toBe(0);
  for (const row of rows) expect(row.window).toEqual(window);
  checkRecord(renderReport(summary, [], []));
});

test("two overlapping builds count each event by its asset and each line by its pod, not by time", () => {
  const input = twoBuilds(overlapping, (n) => n % 2 === 0);
  // The line of the first build's press 39 names no pod.
  const requests = input.requests.map((row) =>
    row.insertId === "press-inbox-open-39" ? { ...row, pod: undefined } : row
  );
  const { rows } = makeReport({ ...input, requests });
  // The Inbox first screen of event n takes 10 + n ms, and the first build's asset drew the odd n.
  expect(share(rows, "inbox-first", "all", firstBuild)).toEqual({
    count: 20,
    median: 30,
    p90: 45,
    max: 49,
  });
  expect(share(rows, "inbox-first", "all", secondBuild)).toEqual({
    count: 20,
    median: 31,
    p90: 46,
    max: 50,
  });
  const asks = `Server GET ${ROUTES.ask}`;
  expect(figures(rows, "inbox-open", "all", asks).count).toBe(40);
  expect(share(rows, "inbox-open", "all", firstBuild, asks).count).toBe(19);
  expect(share(rows, "inbox-open", "all", secondBuild, asks).count).toBe(20);
  expect(share(rows, "inbox-open", "all", unattributed, asks).count).toBe(1);
  // The press whose line no pod names still counts its whole step for its browser asset.
  expect(share(rows, "inbox-open", "all", firstBuild).count).toBe(20);
});

test("a build's row gives figures only from 20 events of its cohort in that build", () => {
  const { rows } = makeReport(twoBuilds(overlapping, (n) => n % 2 === 0));
  expect(figures(rows, "inbox-first", "configured")).toEqual({
    count: 20,
    median: 20.5,
    p90: 28,
    max: 30,
  });
  for (const label of [firstBuild, secondBuild]) {
    expect(share(rows, "inbox-first", "configured", label)).toEqual({ count: 10, ...noFigures });
  }
});

test("the record check holds each build's rows to the row they split", () => {
  const markdown = renderReport(makeReport(twoBuilds(overlapping, (n) => n % 2 === 0)), [], []);
  const prefix = `| Inbox first screen | Whole step | All people | ${secondBuild} |`;
  const row = required(markdown.split("\n").find((line) => line.startsWith(prefix)));
  expect(row).toContain("| 20 | 31 | 46 | 50 |");
  checkRecord(markdown);
  expect(() => checkRecord(markdown.replace(`${row}\n`, ""))).toThrow("Inbox first screen");
  expect(() =>
    checkRecord(markdown.replace(row, row.replace("| 20 | 31 |", "| 21 | 31 |")))
  ).toThrow("Inbox first screen");
  const narrower = row.replace(` to ${stamp(window.to)}`, ` to ${stamp(window.to - DAY / 2)}`);
  expect(() => checkRecord(markdown.replace(row, narrower))).toThrow("Inbox first screen");
});

test("a request line counts for its pod's build at any time, and an unnamed pod or a build not given refuses the record", () => {
  const spans = [
    { since: window.from - DAY / 2, until: window.to },
    { since: window.from + 50_000, until: undefined },
  ] as const;
  const input = twoBuilds(spans, (n) => n > 10 && n % 2 === 0);
  const foreign = "c".repeat(40);
  const third = "dispatch-8a7b6c5d4-third";
  const unnamed = "dispatch-9b8c7d6e5-unnamed";
  const selection = {
    ...input.selection,
    podBuilds: new Map<string, string>([...input.selection.podBuilds, [third, foreign]]),
  };
  const line = required(input.requests.find((row) => row.insertId === "press-inbox-open-3"));
  const read =
    (pod: string | undefined, at = line.at) =>
    () =>
      makeReport({
        ...input,
        selection,
        requests: input.requests.map((row) =>
          row === line ? { ...row, pod, at, handlerTime: stamp(at) } : row
        ),
      });
  const asks = `Server GET ${ROUTES.ask}`;
  // Event 3 came before the second build's span began, but its pod names the build that served it.
  expect(share(read(pods[1])().rows, "inbox-open", "all", secondBuild, asks).count).toBe(16);
  expect(share(read(undefined)().rows, "inbox-open", "all", unattributed, asks).count).toBe(1);
  for (const [pod, named] of [
    [third, foreign],
    [unnamed, unnamed],
  ] as const) {
    expect(read(pod)).toThrow(named);
    expect(read(pod)).toThrow(stamp(line.at));
    // Outside the selected window the line is left out and refuses nothing.
    expect(read(pod, window.from - 10_000)).not.toThrow();
  }
  // A listener line gives a time alone, so a pod the deployment file does not name refuses nothing.
  const listener = {
    completedAt: stamp(window.from + 1000),
    loggedAt: undefined,
    insertId: undefined,
    envelope: "0".repeat(32),
    session: "session-1",
    pod: "dispatch-listener-5d4dfc9cd9-m27kw",
  };
  expect(() => makeReport({ ...input, listeners: [listener] })).not.toThrow();
});

test("a step's cause is named on its row, also where only one build's share is over target", () => {
  const input = twoBuilds(overlapping, (n) => n % 2 === 0);
  // Three of the first build's opens drew in 201 ms: its share's p90, but not the row's.
  const marks = input.marks.map((mark) =>
    ["inbox-open-35", "inbox-open-37", "inbox-open-39"].includes(mark.id)
      ? { ...mark, elapsed: 201, pressToMark: 201 }
      : mark
  );
  expect(() => makeReport({ ...input, marks })).toThrow(firstBuild);
  const reviewed = [
    {
      row: `inbox-open / Whole step / all / ${build}, ${otherBuild}`,
      sample: "rum:inbox-open-38,request:press-inbox-open-38",
      cause: "The first build's trace shows a long task before three opens drew.",
      evidence: "https://rum.example.test/trace/37",
    },
  ];
  const summary = makeReport({ ...input, marks, reviewed });
  expect(figures(summary.rows, "inbox-open", "all").p90).toBe(58);
  expect(share(summary.rows, "inbox-open", "all", firstBuild).p90).toBe(201);
  const markdown = renderReport(summary, [], []);
  checkRecord(markdown);
  const row = timingRow(markdown, "Inbox open row", "Whole step", "All people");
  const withoutCause = row.replace(/\| [^|]+ \[Reviewed evidence\]\([^)]*\) \|$/, "| — |");
  expect(withoutCause).not.toBe(row);
  expect(() => checkRecord(markdown.replace(row, withoutCause))).toThrow("Inbox open row");
});

const firstRecordSteps = [
  ["Inbox first screen", "Server GET /api/v1/inbox", "Server GET /api/v1/me/replies"],
  ["Inbox Filter"],
  ["Issue A first screen", "Server GET issue A"],
  ["Issue A Details"],
  ["Issue B first screen", "Server GET issue B"],
  ["Issue B Details"],
  ["Agent live first screen", "Server GET session messages"],
  ["Agent live Help"],
  ["Message delivery", "Database creation to attempt 1 accept", "Accept to transcript user turn"],
  ["Reply display"],
] as const;

const formatThreeSteps = [
  ["Inbox first screen", "Server GET /api/v1/inbox", "Server GET /api/v1/me/replies"],
  [
    "Inbox open row",
    "Server GET /api/v1/asks/{id}",
    "Server GET /api/v1/issues/{key}/comments",
    "Server GET /api/v1/issues/{key}/messages",
    "Server GET /api/v1/artifacts/{id}/comments",
    "Server GET /api/v1/agents/{session_id}/messages",
  ],
  ["Issue A first screen", "Server GET issue A"],
  ["Issue answer ask", "Server POST /api/v1/asks/{id}/answer"],
  ["Issue post comment", "Server POST /api/v1/issues/{key}/comments"],
  ["Issue B first screen", "Server GET issue B"],
  ["Agent live first screen", "Server GET session messages"],
  ["Agent live Send", "Server POST /api/v1/agents/{session_id}/messages"],
  [
    "Message delivery",
    "Database creation to attempt 1 accept",
    "Accept to transcript user turn",
    ...deliveryParts,
  ],
  ["Reply display"],
] as const;

function legacyRecord(
  marker: string | undefined,
  steps: readonly (readonly [string, ...string[]])[]
): string {
  const span = `${stamp(window.from)} to ${stamp(window.to)}`;
  const empty = ["0", "—", "—", "—", "Fixture row", "—"];
  const rows: string[] = [];
  for (const [title, ...parts] of steps) {
    for (const part of ["Whole step", ...parts]) {
      for (const cohort of ["Configured login", "All people"]) {
        rows.push(`| ${[title, part, cohort, "Unattributed", span, ...empty].join(" | ")} |`);
      }
    }
  }
  return [
    "# Dispatch expert-path timing",
    "",
    ...(marker === undefined ? [] : [marker, ""]),
    "Fixture prelude.",
    "",
    "| Step | Part | Cohort | Browser asset | UTC window (end exclusive) | Count | Median (ms) | p90 (ms) | Max (ms) | Source | Cause |",
    `|${" --- |".repeat(11)}`,
    ...rows,
    "",
  ].join("\n");
}

test("records published in earlier formats still pass the record check, each against its steps", () => {
  const first = legacyRecord(undefined, firstRecordSteps);
  const third = legacyRecord("Timing report format: 3.", formatThreeSteps);
  checkRecord(first);
  checkRecord(third);
  const withoutFilter = firstRecordSteps.filter(([title]) => title !== "Inbox Filter");
  expect(() => checkRecord(legacyRecord(undefined, withoutFilter))).toThrow("Inbox Filter");
  expect(() =>
    checkRecord(first.replace("Fixture prelude.", "Timing report format: 3."))
  ).toThrow();
  expect(() =>
    checkRecord(third.replaceAll("| Issue answer ask |", "| Issue A answer ask |"))
  ).toThrow();
  const split = "| Message delivery | Plugin receipt to client accept |";
  const withoutSplit = third
    .split("\n")
    .filter((line) => !line.startsWith(split))
    .join("\n");
  expect(() => checkRecord(withoutSplit)).toThrow("Message delivery");
  expect(() =>
    checkRecord(third.replace("Timing report format: 3.", "Timing report format: 9."))
  ).toThrow("Unsupported timing report format.");
});
