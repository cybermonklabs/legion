import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  DAY,
  ISSUE_RUM_VIEW,
  type JournalEvent,
  LIVE_RUM_VIEW,
  type Mark,
  projectJournal,
  projectMark,
  projectRequest,
  projectTurn,
  type RequestRow,
  ROUTES,
  requestsFromFile,
  stamp,
  type Turn,
} from "../acceptance/expert-path-inputs";
import {
  checkRecord,
  deliveryMatches,
  displayMilliseconds,
  makeReport,
  type ReportRow,
  renderReport,
  type Step,
} from "../acceptance/expert-path-record";

const window = { from: Date.parse("2026-01-02T00:00:00Z"), to: Date.parse("2026-01-03T00:00:00Z") };
const login = "person@example.test";
const other = "second@example.test";
const issues = ["EXAMPLE-12", "EXAMPLE-34"] as const;
const build = "/assets/index-Example.js";
const scope = {
  application: "12345678-0000-4000-8000-123456789abc",
  environment: "sample",
  build,
  site: "datadoghq.com",
};
const live = LIVE_RUM_VIEW;
const issue = ISSUE_RUM_VIEW;
const dirs = temporaryDirectories("expert-path-timing");
const script = fileURLToPath(new URL("../acceptance/expert-path-timing.ts", import.meta.url));

function required<T>(value: T | undefined): T {
  if (value === undefined)
    throw new Error("The fixture did not match the reader's source projection.");
  return value;
}

function uuid(value: number): string {
  return `00000000-0000-4000-8000-${String(value).padStart(12, "0")}`;
}

function markEnvelope(
  id: string,
  at: number,
  name: string,
  view: string,
  user: string,
  context: Record<string, unknown>
) {
  return {
    type: "rum",
    id,
    attributes: {
      tags: [`env:${scope.environment}`, `version:${build.toLowerCase()}`],
      timestamp: stamp(at),
      attributes: {
        type: "action",
        application: { id: scope.application },
        usr: { id: user },
        view: { name: view },
        action: { id: uuid(1), target: { name }, type: "custom" },
        context: { web_build: build, ...context },
      },
    },
  };
}

function userTurn(session: string, at: number, seq = 1, host = "host-example"): Turn {
  return projectTurn({
    session_id: session,
    host,
    seq: String(seq),
    ts_ms: String(at),
    role: "user",
    kind: "user",
  });
}

function journal(
  id: number,
  at: number,
  type: string,
  session: string,
  message: string,
  user: string,
  attempt = 1
): JournalEvent {
  return required(
    projectJournal({
      id,
      created_at: stamp(at),
      type,
      issue_key: null,
      actor:
        type === "message.created" ? { kind: "user", id: user } : { kind: "session", id: session },
      payload:
        type === "message.created"
          ? {
              id: message,
              target: `session:${session}`,
              broadcast_id: null,
              body: "private example",
            }
          : {
              message_id: message,
              session_id: session,
              target: `session:${session}`,
              attempt,
              delivery: "steer",
              accepted_as: "user_turn",
            },
    })
  );
}

const evidence = {
  request: (row: RequestRow) => ({ id: `request:${row.insertId ?? row.at}` }),
  journal: (row: JournalEvent) => ({ id: `event:${row.id}` }),
  rum: (row: Mark) => ({ id: `rum:${row.id}` }),
  transcript: (row: Turn) => ({ id: `turn:${row.seq}` }),
};

const browserSteps = [
  ["inbox-first", "dispatch.first-screen", "/", undefined, 10],
  ["inbox-filter", "dispatch.inbox.filter", "/", undefined, 20],
  ["issue-a-first", "dispatch.first-screen", issue, issues[0], 30],
  ["issue-a-details", "dispatch.issue.details", issue, issues[0], 40],
  ["issue-b-first", "dispatch.first-screen", issue, issues[1], 50],
  ["issue-b-details", "dispatch.issue.details", issue, issues[1], 60],
  ["live-first", "dispatch.first-screen", live, undefined, 70],
  ["live-help", "dispatch.agent-live.help", live, undefined, 80],
] as const;

function allSteps() {
  const events: JournalEvent[] = [];
  const requests: RequestRow[] = [];
  const marks: Mark[] = [];
  const turns: Turn[] = [];
  for (let n = 1; n <= 40; ++n) {
    const at = window.from + 5000 * n;
    const user = n <= 20 ? login : other;
    const message = uuid(n);
    const session = `session-${n}`;
    const inbox = n % 2 === 0 ? "/credentials/*" : "/";
    for (const [step, name, view, key, start] of browserSteps) {
      marks.push(
        required(
          projectMark(
            markEnvelope(`${step}-${n}`, at, name, view === "/" ? inbox : view, user, {
              duration_ms: start + n,
              issue_key: key,
              render_source: "element",
            }),
            scope
          )
        )
      );
    }
    const request = {
      msg: "dispatch: request",
      caller: user,
      caller_kind: "user",
      method: "POST",
      elapsed_ms: 80,
      status: 201,
      time: stamp(at + 80),
    };
    requests.push(
      required(
        projectRequest({
          ...request,
          route: ROUTES.live,
          path: `/api/v1/agents/${session}/messages`,
          message_id: message,
          web_build: build,
        })
      )
    );
    requests.push(
      required(
        projectRequest({
          ...request,
          elapsed_ms: 20,
          status: 200,
          time: stamp(at + 60),
          caller: session,
          caller_kind: "session",
          route: ROUTES.accept,
          path: `/api/v1/messages/${message}/deliveries/1/accept`,
        })
      )
    );
    events.push(journal(3 * n, at + 5, "message.created", session, message, user));
    events.push(journal(3 * n + 1, at + 55, "message.delivery", session, message, user));
    events.push(journal(3 * n + 2, at + 50, "message.accepted", session, message, user));
    turns.push(userTurn(session, at + 70));
    marks.push(
      required(
        projectMark(
          markEnvelope(`send-${n}`, at + 85, "dispatch.send", n === 1 ? issue : live, user, {
            message_id: message,
            request_attempts: 1,
            send_view: live,
            duration_ms: n,
          }),
          scope
        )
      )
    );
    marks.push(
      required(
        projectMark(
          markEnvelope(`display-${n}`, at + 120, "dispatch.display", live, user, {
            published_at_ms: at,
            relayed_at_ms: at + 10,
            round_trip_ms: 20,
            arrival_to_draw_ms: n,
            duration_ms: 9999,
            render_source: "element",
          }),
          scope
        )
      )
    );
  }
  return {
    window,
    login,
    issues,
    build,
    requests,
    events,
    marks,
    sources: evidence,
    journalObservedThrough: window.to,
    transcript: {
      turns,
      stale: new Set<string>(),
      unknown: new Set<string>(),
      unknownWarning: false,
    },
  };
}

function figures(
  rows: readonly ReportRow[],
  step: Step,
  cohort: "all" | "configured",
  part = "Whole step"
) {
  const { count, median, p90, max } = required(
    rows.find((row) => row.step === step && row.part === part && row.cohort === cohort)
  );
  return { count, median, p90, max };
}

async function cli(
  args: string[],
  env: Record<string, string | undefined> = {
    PATH: process.env.PATH,
    DISPATCH_URL: "https://must-not-connect.example.test",
  }
) {
  const proc = Bun.spawn([process.execPath, script, ...args], {
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
    env,
  });
  const [status, stdout, stderr] = await Promise.all([
    proc.exited,
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
  return { status, stdout, stderr };
}

test("20 events per person per step give the hand-counted median, nearest-rank p90 and maximum", () => {
  const { rows } = makeReport(allSteps());
  const expected = [
    ...browserSteps.map(([step, , , , offset]) => [step, offset] as const),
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

test("Send joins by message and session; an eligible Send without accept stays a 60 s bound", () => {
  const input = allSteps();
  const at = window.from + 400_000;
  const session = "session-censored";
  const message = uuid(50);
  input.events.push(journal(200, at, "message.created", session, message, login));
  input.events.push(journal(201, at + 2, "message.delivery", session, message, login));
  input.events.push(journal(202, at - 100, "message.accepted", session, message, login));
  input.events.push(journal(203, at + 20, "message.accepted", "other-session", message, login));
  input.events.push(journal(204, at + 15, "message.accepted", session, uuid(51), login));
  input.events.push(journal(205, at + 70_000, "message.accepted", session, message, login, 2));
  input.marks.push(
    required(
      projectMark(
        markEnvelope("unrelated-send", at + 80, "dispatch.send", live, login, {
          message_id: uuid(51),
          duration_ms: 8,
          request_attempts: 1,
          send_view: live,
        }),
        scope
      )
    )
  );
  const matches = deliveryMatches(input.events, window.to, input.transcript);
  expect(matches[0]).toMatchObject({
    status: "accepted",
    accept: { id: 5 },
    turn: { session: "session-1" },
  });
  expect(matches.find((row) => row.send.message === message)).toMatchObject({
    status: "censored",
    late: true,
    accept: undefined,
  });
  const { rows, notes } = makeReport(input);
  expect(figures(rows, "delivery", "configured").count).toBe(20);
  expect(notes.join("\n")).toContain(
    "At least 60 s without a first-attempt user-turn acceptance in the observed journal: 1"
  );
  expect(notes.join("\n")).toContain(
    "Other RUM Send marks excluded from the session-and-time estimate: 1"
  );
});

test("a Send answered off-page uses its press route but multiple HTTP attempts give no time", () => {
  const input = allSteps();
  const send = required(input.marks.find((mark) => mark.id === "send-1"));
  expect(send.view).toBe(live);
  const { rows, notes } = makeReport({
    ...input,
    marks: input.marks.map((mark) => (mark === send ? { ...mark, requestAttempts: 2 } : mark)),
  });
  expect(figures(rows, "delivery", "configured").count).toBe(19);
  expect(figures(rows, "delivery", "configured", "Browser press to Send request").count).toBe(19);
  expect(figures(rows, "delivery", "configured", "Accept to transcript user turn").count).toBe(20);
  expect(notes.join("\n")).toContain("RUM Send marks with multiple HTTP attempts: 1");
});

test("only custom actions on measured routes become timing marks", () => {
  const context = { duration_ms: 1, render_source: "element" };
  const click = markEnvelope(
    "automatic-click",
    window.from,
    "dispatch.inbox.filter",
    "/credentials/*",
    login,
    context
  );
  click.attributes.attributes.action.type = "click";
  expect(projectMark(click, scope)).toBeUndefined();

  const machineLogin = markEnvelope(
    "machine-login",
    window.from,
    "dispatch.first-screen",
    "/credentials/machine",
    login,
    context
  );
  expect(projectMark(machineLogin, scope)).toBeUndefined();

  const docked = markEnvelope("docked-send", window.from, "dispatch.send", live, login, {
    message_id: uuid(1),
    request_attempts: 1,
    duration_ms: 1,
  });
  expect(projectMark(docked, scope)).toBeUndefined();
});

test("the same first transcript row cannot time two accepts; stale and unknown hosts give no time", () => {
  const input = allSteps();
  const accepted = required(input.events.find((row) => row.kind === "accept"));
  const overlap = journal(
    300,
    accepted.at + 1,
    "message.accepted",
    accepted.session,
    uuid(90),
    login
  );
  const otherTurn = required(input.transcript.turns[1]);
  input.transcript.stale.add(otherTurn.host);
  // Only the second session uses the stale host.
  input.transcript.turns[0] = userTurn(accepted.session, accepted.at + 20, 1, "current");
  const matches = deliveryMatches([...input.events, overlap], window.to, input.transcript);
  expect(matches[0]?.turn).toBe("ambiguous");
  expect(matches[1]?.turn).toBe("stale");
  const noCoverage = deliveryMatches(input.events, window.to, { ...input.transcript, turns: [] });
  expect(noCoverage[0]?.turn).toBe("unknown");
});

test("display recomputes publish, relay, half round trip and draw and counts missing publish apart", () => {
  const input = allSteps();
  const at = window.from + 500;
  const display = required(input.marks.find((mark) => mark.name === "dispatch.display"));
  expect(displayMilliseconds(display)).toBe(21);
  const noPublish = required(
    projectMark(
      markEnvelope("missing-publish", at, "dispatch.display-missing", live, login, {
        reason: "missing_publish",
        count: 1,
        at,
      }),
      scope
    )
  );
  const legacy = required(
    projectMark(
      markEnvelope("legacy-missing", at, "dispatch.display-missing", live, login, {
        reason: "missing_stamp",
        count: 1,
      }),
      scope
    )
  );
  const frameBound = { ...display, at, id: "frame-bound", render: "frame_bound" as const };
  input.marks.push(noPublish, legacy, frameBound);
  expect(displayMilliseconds({ ...display, published: undefined })).toBeUndefined();
  const { rows, notes } = makeReport(input);
  expect(figures(rows, "display", "configured").count).toBe(20);
  expect(figures(rows, "display", "configured", "Draw upper bound").count).toBe(1);
  expect(notes.join("\n")).toContain(
    "missing publish 1, missing relay 0, legacy missing stamp (publish or relay) 1"
  );
});

test("a slow p90 refuses output and names the step without reviewed evidence", () => {
  const input = allSteps();
  input.marks = input.marks.map((mark) =>
    mark.name === "dispatch.inbox.filter" ? { ...mark, elapsed: 201 } : mark
  );
  expect(() => makeReport(input)).toThrow(
    /Inbox Filter: p90 exceeds 200 ms without a reviewed cause/
  );
  const cause = "The browser trace shows processing occupied the interval.";
  const reviewed = [
    {
      row: `inbox-filter / Whole step / configured / ${build}`,
      sample: "rum:inbox-filter-18",
      cause,
      evidence: "https://rum.example.test/trace/18",
    },
    {
      row: `inbox-filter / Whole step / all / ${build}`,
      sample: "rum:inbox-filter-36",
      cause,
      evidence: "https://rum.example.test/trace/36",
    },
  ] as const;
  expect(() =>
    makeReport({ ...input, reviewed: [{ ...reviewed[0], sample: "rum:older" }] })
  ).toThrow(/Inbox Filter: p90 exceeds 200 ms without a reviewed cause/);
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
    "[rum:inbox-filter-18](<https://rum.example.test/mark/inbox-filter-18>)"
  );
  expect(linked.has("inbox-filter-1")).toBeFalse();
  checkRecord(markdown);
});

const readFlags = [
  "--login",
  login,
  "--issue-a",
  issues[0],
  "--issue-b",
  issues[1],
  "--from",
  stamp(window.from),
  "--to",
  stamp(window.to),
];

function requestText(n: number): string {
  return `time=${stamp(window.from + n)} level=INFO msg="dispatch: request" method=GET route=${ROUTES.inbox} path=${ROUTES.inbox} caller_kind=user caller=${login} address=203.0.113.5 user_agent="test method=POST secret-example" status=200 elapsed_ms=${n} db_ms=3 web_build=${build}`;
}

test("file-only CLI and Cloud Logging envelope give the same numbers without raw log fields", async () => {
  const directory = dirs();
  const lines = Array.from({ length: 20 }, (_, i) => requestText(i + 1));
  const local = join(directory, "requests.log");
  const cloud = join(directory, "logging.json");
  await Bun.write(local, lines.join("\n"));
  await Bun.write(
    cloud,
    JSON.stringify(
      lines.map((textPayload, i) => ({
        insertId: `fixture-${i}`,
        textPayload,
        timestamp: stamp(window.from + 100 + i),
      }))
    )
  );
  const [a, b] = await Promise.all([
    cli([...readFlags, "--log-file", local]),
    cli([...readFlags, "--log-file", cloud]),
  ]);
  const timing = "| 20 | 10.5 | 18 | 20 | Request log:";
  for (const run of [a, b]) {
    expect(run.status).toBe(0);
    expect(run.stderr).toBe("");
    expect(run.stdout).toContain(timing);
    expect(run.stdout).not.toContain("203.0.113.5");
    expect(run.stdout).not.toContain("secret-example");
    expect(run.stdout).toContain("No event journal selected.");
    checkRecord(run.stdout);
  }
  // The handler exit time in the Go line, not ingestion time, also survives the envelope.
  expect(requestsFromFile(await Bun.file(cloud).text()).map(({ at }) => at)).toEqual(
    requestsFromFile(await Bun.file(local).text()).map(({ at }) => at)
  );
  expect(
    projectRequest(lines[0]?.replace(`route=${ROUTES.inbox}`, `route=${ROUTES.inbox}/read`))
  ).toBeUndefined();
  const structured = projectRequest({
    timestamp: stamp(window.from + 29),
    jsonPayload: {
      msg: "dispatch: request",
      method: "GET",
      route: ROUTES.issue,
      path: `/api/v1/issues/${issues[1]}`,
      caller: login,
      caller_kind: "user",
      status: 200,
      elapsed_ms: 17,
      credential: "secret-example",
    },
  });
  expect(structured).toMatchObject({
    at: window.from + 29,
    elapsed: 17,
    db: undefined,
    dbWait: undefined,
  });
  expect(JSON.stringify(structured)).not.toContain("secret-example");
});

test("Cloud Logging CLI keeps complete milliseconds and rereads the capped millisecond", async () => {
  const directory = dirs();
  const gcloud = join(directory, "gcloud");
  const boundary = window.from + 12_345;
  const cutoff = stamp(boundary + 1);
  const logStamp = (ms: number, submillisecond = "000000") =>
    `${stamp(ms).slice(0, -1)}${submillisecond}Z`;
  const entry = (n: number, timestamp: string) => ({
    insertId: `fixture-${n}`,
    textPayload: requestText(n),
    timestamp,
  });
  const newer = Array.from({ length: 10 }, (_, i) => entry(20 - i, logStamp(boundary + 1)));
  const tied = ["999999", "700000", "100000"].map((fraction, i) =>
    entry(10 - i, logStamp(boundary, fraction))
  );
  const older = Array.from({ length: 7 }, (_, i) => entry(7 - i, logStamp(boundary - 1)));
  const padding = 20_000 - newer.length - 2; // Leave room for two of the three tied rows.
  const ignored = {
    textPayload: `${requestText(1)} aborted=true`,
    timestamp: logStamp(boundary + 1),
  };
  await Bun.write(
    gcloud,
    `#!${process.execPath}
const [resource, action, filter, ...flags] = process.argv.slice(2);
if (resource !== "logging" || action !== "read") process.exit(1);
if (flags.includes("--limit=20") && !flags.some((flag) => flag.startsWith("--view="))) {
  console.log("[]");
} else {
  if (!["--view=fixture-view", "--order=desc", "--limit=20000", "--format=json"].every((flag) => flags.includes(flag))) process.exit(1);
  const range = /timestamp >= "([^"]+)" AND timestamp < "([^"]+)"/.exec(filter);
  if (range === null) process.exit(1);
  const [, from, to] = range.map((at) => at.replace(/Z$/, "000000Z"));
  const entries = [
    ...${JSON.stringify(newer)},
    ...Array(${padding}).fill(${JSON.stringify(ignored)}),
    ...${JSON.stringify([...tied, ...older])},
  ];
  console.log(JSON.stringify(entries.filter(({ timestamp }) => from <= timestamp && timestamp < to).slice(0, 20000)));
}
`
  );
  await chmod(gcloud, 0o755);
  const run = await cli(
    [
      ...readFlags,
      "--logging-project=fixture-project",
      "--logging-location=global",
      "--logging-bucket=fixture-bucket",
      "--logging-view=fixture-view",
    ],
    { PATH: directory }
  );
  expect(run.status).toBe(0);
  expect(run.stderr).toBe("");
  expect(run.stdout).toContain("| 20 | 10.5 | 18 | 20 | Request log:");
  const queries = run.stdout.split("\n").filter((line) => line.startsWith("- Request log ("));
  expect(queries).toHaveLength(2);
  expect(queries[0]).toContain(
    `19998 kept before exact projection, capped page cutoff: envelope timestamp >= ${cutoff}`
  );
  expect(queries[0]).toContain(`timestamp < "${stamp(window.to)}"`);
  expect(queries[1]).toContain("10 returned before exact projection");
  expect(queries[1]).toContain(`timestamp >= "${stamp(window.from)}" AND timestamp < "${cutoff}"`);
  expect(run.stdout).not.toContain("secret-example");
  checkRecord(run.stdout);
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

test("19 events give a count without figures; the first-record CLI rejects all three negative controls", async () => {
  const input = allSteps();
  const use = input.marks.filter((mark) => mark.id !== "inbox-filter-20");
  const summary = makeReport({ ...input, marks: use });
  expect(figures(summary.rows, "inbox-filter", "configured")).toEqual({
    count: 19,
    median: undefined,
    p90: undefined,
    max: undefined,
  });
  expect(figures(summary.rows, "inbox-filter", "all").count).toBe(39);
  const markdown = renderReport(summary, [], []);
  const target = (line: string) =>
    line.startsWith("| Inbox Filter | Whole step | Configured login |");
  const good = required(markdown.split("\n").find(target));
  expect(good).toContain("| 19 | — | — | — |");
  const numbered = markdown.replace(good, good.replace("| 19 | — | — | — |", "| 19 | 1 | 2 | 3 |"));
  const slow = markdown.replace(good, good.replace("| 19 | — | — | — |", "| 20 | 1 | 201 | 202 |"));
  const missing = markdown.replace(`${good}\n`, "");
  const directory = dirs();
  const cases = [
    [markdown, ""],
    [numbered, "Inbox Filter: 19 events cannot give figures"],
    [slow, "Inbox Filter: p90 exceeds 200 ms without a reviewed cause"],
    [missing, "Inbox Filter: missing timing row"],
  ] as const;
  for (const [i, [content, error]] of cases.entries()) {
    const path = join(directory, `record-${i}.md`);
    await Bun.write(path, content);
    const run = await cli(["--check-record", path]);
    expect(run.status).toBe(error ? 2 : 0);
    if (error) {
      expect(run.stderr).toContain(error);
      expect(run.stdout).toBe("");
    } else expect(run.stdout).toContain("passes validation");
  }
});

test("post-roll windows widen for each cohort and reject a differently cased asset", () => {
  const input = allSteps();
  const raw = markEnvelope("wrong-build", window.from + 100, "dispatch.inbox.filter", "/", login, {
    web_build: build.toLowerCase(),
    duration_ms: 1,
    render_source: "element",
  });
  expect(projectMark(raw, scope)).toBeUndefined();
  const marks = input.marks.map((mark) =>
    mark.id === "inbox-filter-20" ? { ...mark, at: mark.at + DAY } : mark
  );
  const { rows } = makeReport({ ...input, marks, window: { ...window, to: window.to + 2 * DAY } });
  const part = rows.filter((row) => row.step === "inbox-filter" && row.part === "Whole step");
  expect(part.map(({ cohort, count, window }) => [cohort, count, window.to])).toEqual([
    ["configured", 20, window.to + DAY],
    ["all", 39, window.to],
  ]);
});
