import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  ACCEPT_WINDOW,
  DAY,
  ISSUE_RUM_VIEW,
  type JournalEvent,
  LIVE_RUM_VIEW,
  type ListenerRow,
  logsFromFile,
  type Mark,
  projectJournal,
  projectMark,
  projectRequest,
  projectTurn,
  type RequestRow,
  ROUTES,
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
  listener: (row: ListenerRow) => ({ id: `listener:${row.envelope}:${row.session}` }),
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
    listeners: [],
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
  },
  preload?: string
) {
  const argv = [process.execPath, ...(preload ? ["--preload", preload] : []), script, ...args];
  const proc = Bun.spawn(argv, {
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

// Spec v11 R1 (dispatch://LINUX-2409/spec#b-r-steps): the named presses are the presses whose
// result waits for a read or a write — opening a row in the Inbox, answering an ask and posting a
// comment on the issue page, and Send in the live view — each joined to the line of the request its
// result waited for. A press whose result waits for no request (a filter, a disclosure, a help
// panel) is RUM's own Interaction to Next Paint, not a named press with a 200 ms target.
test("the record times each named press that waits for a request, with that request's server part", () => {
  const markdown = renderReport(makeReport(allSteps()), [], []);
  const rows = markdown
    .split("\n")
    .filter(
      (line) => line.startsWith("| ") && !line.startsWith("| Step |") && !line.startsWith("| ---")
    )
    .map((line) => line.replace(/^\| /, "").replace(/ \|$/, "").split(" | "));
  const steps = [...new Set(rows.map(([step]) => step ?? ""))];
  const named = [
    ["opening an Inbox row", /\binbox\b.*\b(open|row)\b|\b(open|row)\b.*\binbox\b/i],
    ["answering an ask", /\banswer/i],
    ["posting a comment", /\bcomment/i],
    ["Send in the live view", /\blive\b.*\bsend\b|\bsend\b.*\blive\b/i],
  ] as const;
  for (const [press, pattern] of named) {
    const titles = steps.filter((step) => pattern.test(step));
    expect({ press, stepped: titles.length > 0 }).toEqual({ press, stepped: true });
    for (const title of titles) {
      for (const cohort of ["Configured login", "All people"]) {
        expect({
          title,
          cohort,
          whole: rows.some(
            ([step, part, who]) => step === title && part === "Whole step" && who === cohort
          ),
        }).toEqual({ title, cohort, whole: true });
      }
      expect({
        title,
        serverPart: rows.some(
          ([step, part]) => step === title && /\b(GET|POST|PUT|PATCH|DELETE)\b/.test(part ?? "")
        ),
      }).toEqual({ title, serverPart: true });
    }
  }
  expect(steps.filter((step) => /\b(Filter|Details|Help)\b/.test(step))).toEqual([]);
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

const scopeFlags = ["--login", login, "--issue-a", issues[0], "--issue-b", issues[1]];
const readFlags = [...scopeFlags, "--from", stamp(window.from), "--to", stamp(window.to)];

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
  expect(logsFromFile(await Bun.file(cloud).text()).requests.map(({ at }) => at)).toEqual(
    logsFromFile(await Bun.file(local).text()).requests.map(({ at }) => at)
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

const deliveryParts = [
  "Send request entry to accept request entry",
  "Send request entry to stream store",
  "Stream store to estimated plugin receipt",
  "Plugin receipt to client accept",
  "Stream store to listener Send completion",
] as const;

function deliveryRow(
  markdown: string,
  part: (typeof deliveryParts)[number],
  cohort: "Configured login" | "All people"
): string {
  const prefix = `| Message delivery | ${part} | ${cohort} |`;
  return required(markdown.split("\n").find((line) => line.startsWith(prefix)));
}

function withoutDeliverySplits(markdown: string): string {
  return markdown
    .split("\n")
    .filter(
      (line) => !deliveryParts.some((part) => line.startsWith(`| Message delivery | ${part} |`))
    )
    .join("\n");
}

function deliveryLogs(
  n: number,
  overrides: Partial<Record<"send" | "accept" | "listener", Record<string, unknown>>> = {}
) {
  const at = window.from + 5000 * n;
  const message = uuid(n);
  const session = `session-${n}`;
  const envelope = n.toString(16).padStart(32, "0");
  const send = {
    insertId: `send-${n}`,
    timestamp: stamp(at + 150),
    jsonPayload: {
      msg: "dispatch: request",
      route: ROUTES.sendV2,
      path: `/api/v2/agents/${session}/messages`,
      method: "POST",
      caller_kind: "user",
      caller: n <= 20 ? login : other,
      status: 201,
      elapsed_ms: 150,
      web_build: build,
      message_id: message,
      envoy_envelope_id: envelope,
      ...overrides.send,
    },
  };
  const accept = {
    insertId: `accept-${n}`,
    timestamp: stamp(at + 69 + 3 * n).replace(/Z$/, "500000Z"),
    jsonPayload: {
      msg: "dispatch: request",
      route: ROUTES.accept,
      path: `/api/v1/messages/${message}/deliveries/1/accept`,
      method: "POST",
      caller_kind: "session",
      caller: session,
      status: 200,
      elapsed_ms: 9,
      message_id: message,
      envoy_stored_at: stamp(at + 30 + n).replace(/Z$/, "250000Z"),
      plugin_receipt_to_accept_ms: n + 5.25,
      ...overrides.accept,
    },
  };
  const listener = {
    insertId: `listener-${n}`,
    // Listener completion is 5 ms after the estimated plugin receipt.
    timestamp: stamp(at + 60 + 2 * n).replace(/Z$/, "250000Z"),
    jsonPayload: {
      msg: "listener send",
      event_id: envelope,
      target_session: session,
      source: "dispatch",
      outcome: "accepted",
      status: 200,
      payload_summary: "private example method=POST status=200 event_id=fake",
      ...overrides.listener,
    },
  };
  return [send, accept, listener] as const;
}

function slogLine({
  timestamp,
  jsonPayload,
}: {
  timestamp: string;
  jsonPayload: Record<string, unknown>;
}): string {
  return Object.entries({ time: timestamp, ...jsonPayload })
    .filter(([, value]) => value !== undefined)
    .map(([key, value]) => `${key}=${JSON.stringify(value)}`)
    .join(" ");
}

test("delivery log parts rank exact evidence for both cohorts with no transcript", async () => {
  const entries = Array.from({ length: 40 }, (_, i) =>
    deliveryLogs(
      i + 1,
      i === 19 ? { listener: { time: "2026-01-01T19:01:40.100750001-05:00" } } : {}
    )
  ).flat();
  const invalid = deliveryLogs(21, {
    listener: { time: "2026-02-30T19:01:45.102750001-05:00" },
  })[2];
  entries.push({ ...invalid, insertId: "invalid-calendar" });
  const raw = entries.map(slogLine);
  const directory = dirs();
  const local = join(directory, "delivery.log");
  const structured = join(directory, "delivery.json");
  await Bun.write(local, raw.join("\n"));
  await Bun.write(structured, JSON.stringify(entries));
  const [textRun, jsonRun] = await Promise.all([
    cli([...readFlags, "--log-file", local]),
    cli([...readFlags, "--log-file", structured]),
  ]);
  // Accept entry is 60.5 + 3n, store is 30.25 + n and estimated receipt is 55.25 + 2n.
  // The offset on listener 20 crosses midnight and adds 0.500001 ms to its interval.
  // The two middle listener intervals for all people are then 50.500001 and 51 ms.
  const expectedFigures = [
    [92, 114.5, 120.5, 122, 168.5, 180.5],
    [40.75, 48.25, 50.25, 50.75, 66.25, 70.25],
    [35.5, 43, 45, 45.5, 61, 65],
    [15.75, 23.25, 25.25, 25.75, 41.25, 45.25],
    [40.5, 48, 50.500001, 50.7500005, 66, 70],
  ];
  for (const run of [textRun, jsonRun]) {
    expect(run.status).toBe(0);
    expect(run.stderr).toBe("");
    expect(run.stdout).toContain("No transcript metadata source selected.");
    expect(run.stdout).not.toContain("private example");
    expect(run.stdout).not.toContain("payload_summary");
    checkRecord(run.stdout);
    for (const [i, part] of deliveryParts.entries()) {
      const [expertMedian, expertP90, expertMax, allMedian, allP90, allMax] = required(
        expectedFigures[i]
      );
      expect(deliveryRow(run.stdout, part, "Configured login")).toContain(
        `| 20 | ${expertMedian} | ${expertP90} | ${expertMax} |`
      );
      expect(deliveryRow(run.stdout, part, "All people")).toContain(
        `| 40 | ${allMedian} | ${allP90} | ${allMax} |`
      );
    }
  }
  const ranked = deliveryRow(jsonRun.stdout, deliveryParts[4], "Configured login");
  expect(ranked).toContain(
    "request:send-18, request:accept-18, listener:00000000000000000000000000000012:session-18"
  );
  const estimated = deliveryRow(jsonRun.stdout, deliveryParts[2], "All people");
  expect(estimated).toContain("request:send-36, request:accept-36");
  expect(estimated).not.toContain("listener:");
});

test("a keyed replay cannot time delivery when the original Send is outside the log window", () => {
  const [original, accept, listener] = deliveryLogs(1);
  const v1Replay = slogLine({
    timestamp: original.timestamp,
    jsonPayload: {
      ...original.jsonPayload,
      route: ROUTES.live,
      path: "/api/v1/agents/session-1/messages",
      message_id: undefined,
      envoy_envelope_id: undefined,
    },
  });
  const v2Replay = JSON.stringify({
    ...original,
    jsonPayload: { ...original.jsonPayload, message_id: undefined, envoy_envelope_id: undefined },
  });
  const outsideWindow = { ...original, timestamp: stamp(window.from - 1) };
  for (const replay of [v1Replay, v2Replay]) {
    const rest = [replay, JSON.stringify(accept), JSON.stringify(listener)];
    const cases = [
      { lines: rest, count: 0 },
      { lines: [JSON.stringify(outsideWindow), ...rest], count: 0 },
      { lines: [JSON.stringify(original), ...rest], count: 1 },
    ];
    for (const { lines, count } of cases) {
      const { rows } = makeReport({
        ...logsFromFile(lines.join("\n")),
        window,
        login,
        issues,
        build,
        events: [],
        marks: [],
        sources: evidence,
      });
      for (const part of deliveryParts) {
        expect(figures(rows, "delivery", "all", part).count).toBe(count);
      }
    }
  }
});

test("delivery log coverage counts absent, invalid, and unjoined evidence without inventing time", () => {
  const absent = deliveryLogs(1, {
    accept: { envoy_stored_at: undefined, plugin_receipt_to_accept_ms: undefined },
  });
  const partial = deliveryLogs(2, { accept: { plugin_receipt_to_accept_ms: undefined } });
  const malformed = deliveryLogs(3, { accept: { plugin_receipt_to_accept_ms: "8.25" } });
  const badOrder = deliveryLogs(4, { accept: { plugin_receipt_to_accept_ms: 1000 } });
  const wrongEnvelope = deliveryLogs(5, {
    listener: { event_id: "ffffffffffffffffffffffffffffffff" },
  });
  const wrongSession = deliveryLogs(6, { listener: { target_session: "other-session" } });
  const duplicateListener = deliveryLogs(7);
  const noEnvelope = deliveryLogs(8, { send: { envoy_envelope_id: undefined } });
  const listenerBeforeStore = deliveryLogs(9, {
    listener: { time: stamp(window.from + 5000 * 9) },
  });
  const acceptBeforeSend = deliveryLogs(10, { accept: { elapsed_ms: 200 } });
  const notCommitted = deliveryLogs(11, { accept: { message_id: undefined } });
  const wrongAcceptSession = deliveryLogs(12, { accept: { caller: "other-session" } });
  const wrongAcceptMessage = deliveryLogs(13, { accept: { message_id: uuid(1) } });
  const wrongBuild = deliveryLogs(14, { send: { web_build: "/assets/index-other.js" } });
  const duplicateSend = deliveryLogs(15);
  const laterAttempt = deliveryLogs(16, {
    accept: { path: `/api/v1/messages/${uuid(16)}/deliveries/2/accept` },
  });
  const accepted = deliveryLogs(21);
  const repeatedAccept = deliveryLogs(21, { accept: { message_id: undefined } });
  const { requests, listeners } = logsFromFile(
    JSON.stringify([
      ...absent,
      ...partial,
      ...malformed,
      ...badOrder,
      ...wrongEnvelope,
      ...wrongSession,
      ...duplicateListener,
      { ...duplicateListener[2], insertId: "duplicate-listener" },
      ...noEnvelope,
      ...listenerBeforeStore,
      ...acceptBeforeSend,
      ...notCommitted,
      ...wrongAcceptSession,
      ...wrongAcceptMessage,
      ...wrongBuild,
      ...duplicateSend,
      { ...duplicateSend[0], insertId: "duplicate-send" },
      ...laterAttempt,
      ...accepted,
      repeatedAccept[1],
    ])
  );
  const { rows, notes } = makeReport({
    window,
    login,
    issues,
    build,
    requests,
    listeners,
    events: [],
    marks: [],
    sources: evidence,
  });
  expect(notes).toContain(
    "Configured login delivery logs: 10 matched Send and committed accept pairs. Accept timing absent (both fields): 1. Malformed or partial accept timing: 2. Inconsistent timing order: 3. Missing Send envelope ID: 1. Listener evidence missing for the exact envelope: 1. Listener target session unmatched: 1. Ambiguous listener evidence: 1. Counts can overlap."
  );
  expect(notes.join("\n")).toContain(
    "All people delivery logs: 11 matched Send and committed accept pairs."
  );
  for (const [i, part] of deliveryParts.entries()) {
    const count = required([9, 5, 5, 5, 1][i]);
    const missingFigures = { median: undefined, p90: undefined, max: undefined };
    expect(figures(rows, "delivery", "configured", part)).toEqual({ count, ...missingFigures });
    expect(figures(rows, "delivery", "all", part)).toEqual({ count: count + 1, ...missingFigures });
  }
  expect(figures(rows, "delivery", "all").count).toBe(0);
});

test("listener Cloud Logging reads exact envelope batches and refuses a capped result", async () => {
  const directory = dirs();
  const gcloud = join(directory, "gcloud");
  const git = join(directory, "git");
  const preload = join(directory, "source-fixtures.js");
  const local = join(directory, "delivery.json");
  const merge = "1".repeat(40);
  const serverBuild = "2".repeat(40);
  const origin = "http://127.0.0.1:8766";
  const entries = Array.from({ length: 52 }, (_, i) => {
    const n = i + 1;
    return deliveryLogs(
      n,
      n % 2 === 0
        ? {
            send: { route: ROUTES.live, path: `/api/v1/agents/session-${n}/messages` },
            accept: {
              route: ROUTES.acceptV2,
              method: "PUT",
              path: `/api/v2/messages/${uuid(n)}/deliveries/1/state`,
            },
          }
        : {}
    );
  });
  const requests = entries.flatMap((entry) => entry.slice(0, 2));
  const listeners = entries.map(([, , listener]) => listener);
  const writeRoutes = [ROUTES.live, ROUTES.sendV2, ROUTES.accept, ROUTES.acceptV2];
  const writeTerms = writeRoutes.map(
    (route) => `(textPayload:" route=${route} " OR jsonPayload.route="${route}")`
  );
  const requestEnd = stamp(window.to + ACCEPT_WINDOW);
  const requestPredicates = [
    'resource.labels.namespace_name="dispatch"',
    'jsonPayload.msg="dispatch: request"',
    `timestamp >= "${stamp(window.from)}"`,
    `timestamp < "${requestEnd}"`,
  ];
  const predicates = [
    'resource.labels.namespace_name="dispatch"',
    'resource.labels.container_name="envoy-listener"',
    'jsonPayload.msg="listener send"',
    'jsonPayload.source="dispatch"',
    'jsonPayload.outcome="accepted"',
    "jsonPayload.status=200",
    `timestamp >= "${stamp(window.from)}"`,
    `timestamp < "${stamp(window.to + 2 * ACCEPT_WINDOW)}"`,
  ];
  await Bun.write(
    gcloud,
    `#!${process.execPath}
const [resource, action, filter, ...flags] = process.argv.slice(2);
if (resource !== "logging" || action !== "read") process.exit(1);
if (flags.includes("--view=fixture-view")) {
  if (!${JSON.stringify(requestPredicates)}.every((term) => filter.includes(term))) process.exit(1);
  const split = filter.lastIndexOf(" OR ((");
  if (split < 0 || !filter.slice(0, split).includes(${JSON.stringify(writeTerms[0])})) process.exit(1);
  const writes = filter.slice(split);
  if (!${JSON.stringify(writeTerms)}.every((term) => writes.includes(term))) process.exit(1);
  const methods = Array.from(writes.matchAll(/jsonPayload\\.method="([^"]+)"/g), ([, method]) => method);
  const routes = Array.from(writes.matchAll(/jsonPayload\\.route="([^"]+)"/g), ([, route]) => route);
  if (methods.sort().join(",") !== "POST,PUT") process.exit(1);
  if (routes.sort().join(",") !== ${JSON.stringify(writeRoutes.sort().join(","))}) process.exit(1);
  const rows = ${JSON.stringify(requests)}.filter(({ timestamp, jsonPayload }) =>
    timestamp >= ${JSON.stringify(stamp(window.from))} && timestamp < ${JSON.stringify(requestEnd)} &&
    methods.includes(jsonPayload.method) && routes.includes(jsonPayload.route)
  );
  console.log(JSON.stringify(rows));
} else {
  if (flags.some((flag) => flag.includes("payload_summary")) || filter.includes("payload_summary")) process.exit(1);
  if (!["--project=fixture-project", "--limit=100", "--order=desc",
    "--format=json(timestamp,insertId,jsonPayload.time,jsonPayload.msg,jsonPayload.event_id,jsonPayload.target_session,jsonPayload.source,jsonPayload.outcome,jsonPayload.status)"
  ].every((flag) => flags.includes(flag))) process.exit(1);
  if (flags.some((flag) => flag.startsWith("--view="))) process.exit(1);
  const required = ${JSON.stringify(predicates)};
  if (!required.every((term) => filter.includes(term))) process.exit(1);
  const group = Array.from(filter.matchAll(/jsonPayload\\.event_id="([0-9a-f]{32})"/g), ([, id]) => id);
  const rows = ${JSON.stringify(listeners)}.filter(({ jsonPayload }) => group.includes(jsonPayload.event_id));
  if (![2, 50].includes(group.length) || group.length !== rows.length) process.exit(1);
  console.log(JSON.stringify(process.env.CLOUDSDK_FIXTURE_CAPPED ? Array(100).fill(rows[0]) : rows));
}
`
  );
  await Bun.write(
    git,
    `#!${process.execPath}
if (process.argv.slice(2).join(" ") !== "merge-base --is-ancestor ${merge} ${serverBuild}") process.exit(1);
`
  );
  await Promise.all([chmod(gcloud, 0o755), chmod(git, 0o755)]);
  // Intercept the CLI's source reads before they can reach any network, even on a regression.
  await Bun.write(
    preload,
    `globalThis.fetch = async (url, options) => {
  if (url.href === "https://api.datadoghq.com/api/v2/rum/events/search" && options?.method === "POST") {
    return Response.json({ data: [], meta: { status: "done" } });
  }
  if (url.href === "${origin}/api/v2/events?sort=-id&limit=1000" && options?.method === "GET") {
    return Response.json({ items: [] });
  }
  throw new Error("Unexpected fixture fetch");
};
`
  );
  await Bun.write(local, JSON.stringify([...requests, ...listeners]));
  const postRollFlags = [
    ...scopeFlags,
    "--rum",
    "--rum-site",
    scope.site,
    "--rum-application",
    scope.application,
    "--rum-environment",
    scope.environment,
    "--browser-build",
    build,
    "--server-build",
    serverBuild,
    "--merge",
    merge,
    "--fleet-since",
    stamp(window.from),
    "--release-proof",
    "https://release.example.test/proof",
    "--to",
    stamp(window.to),
    "--dispatch-url",
    origin,
    "--tq",
  ];
  const args = [
    ...postRollFlags,
    "--logging-project=fixture-project",
    "--logging-location=global",
    "--logging-bucket=fixture-bucket",
    "--logging-view=fixture-view",
  ];
  const env = {
    PATH: directory,
    DATADOG_DISPATCH_RUM_READ: "fixture-rum",
    DISPATCH_TOKEN: "fixture-journal",
  };
  const [run, fileRun] = await Promise.all([
    cli(args, env, preload),
    cli([...postRollFlags, "--log-file", local], env, preload),
  ]);
  expect(run.status).toBe(0);
  expect(run.stderr).toBe("");
  expect(run.stdout).toContain("Post-roll mode.");
  expect(run.stdout).toContain("Request log (104 returned before exact projection)");
  expect(fileRun.status).toBe(0);
  expect(fileRun.stderr).toBe("");
  expect(fileRun.stdout).toContain("Post-roll mode.");
  for (const part of deliveryParts) {
    for (const cohort of ["Configured login", "All people"] as const) {
      expect(deliveryRow(fileRun.stdout, part, cohort).split("|").slice(6, 10)).toEqual(
        deliveryRow(run.stdout, part, cohort).split("|").slice(6, 10)
      );
    }
  }
  expect(run.stdout).not.toContain("payload_summary");
  expect(run.stdout).not.toContain("private example");
  const queries = run.stdout.split("\n").filter((line) => line.startsWith("- Listener Send log ("));
  expect(queries).toHaveLength(2);
  expect(queries[0]).toContain("50 returned before exact projection");
  expect(queries[1]).toContain("2 returned before exact projection");
  const ranked = deliveryRow(run.stdout, deliveryParts[4], "All people");
  expect(ranked).toContain("| 52 | 56.5 | 77 | 82 |");
  const rankedFilter = decodeURIComponent(ranked);
  expect(rankedFilter).toContain('insertId="listener-47"');
  expect(rankedFilter).toContain('jsonPayload.target_session="session-47"');
  expect(rankedFilter).toContain(`textPayload:" route=${ROUTES.sendV2} "`);
  expect(rankedFilter).toContain('jsonPayload.event_id="0000000000000000000000000000002f"');
  checkRecord(run.stdout);
  checkRecord(fileRun.stdout);
  const missingSplits = withoutDeliverySplits(run.stdout);
  expect(() => checkRecord(missingSplits)).toThrow("missing Send request entry");
  expect(() => checkRecord(missingSplits.replace("Timing report format: 2.\n\n", ""))).toThrow(
    "Unsupported timing report format."
  );
  const capped = await cli(args, { ...env, CLOUDSDK_FIXTURE_CAPPED: "1" }, preload);
  expect(capped.status).toBe(2);
  expect(capped.stderr).toContain("A listener Send read reached 100 rows.");
  expect(capped.stdout).toBe("");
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
  if (!filter.includes(${JSON.stringify(`(textPayload:" route=${ROUTES.live} " OR jsonPayload.route="${ROUTES.live}")`)})) process.exit(1);
  if (filter.includes('jsonPayload.method="POST"') || filter.includes('jsonPayload.method="PUT"')) process.exit(1);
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

test("the report validator requires every split row and keeps the below-20 and cause checks", async () => {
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
  const split = deliveryRow(markdown, deliveryParts[2], "All people");
  const missingSplit = markdown.replace(`${split}\n`, "");
  const directory = dirs();
  const cases = [
    [markdown, ""],
    [missingSplit, "missing Stream store to estimated plugin receipt row for All people"],
    [withoutDeliverySplits(markdown), "missing Send request entry to accept request entry row"],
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

test("the validator reads the pre-split historical record in both Markdown paragraph forms", async () => {
  const local = join(dirs(), "historical.log");
  await Bun.write(local, requestText(1));
  const current = await cli([...readFlags, "--log-file", local]);
  expect(current.status).toBe(0);
  const mode =
    "Historical mode. No Datadog read. Browser parts not present in these sources are marked as unmeasured.";
  expect(current.stdout).toContain(`\n${mode}\n`);
  const noSplits = withoutDeliverySplits(current.stdout);
  expect(() => checkRecord(noSplits)).toThrow("missing Send request entry");
  const format = /^Timing report format: 2\.\n\n/m;
  expect(() => checkRecord(current.stdout.replace(format, ""))).toThrow(
    "Delivery split rows require a report format."
  );
  const legacy = noSplits
    .replace(format, "")
    .replace(/^- (Configured login|All people) delivery logs:.*\n/gm, "")
    .replace("- Request and listener Send logs:", "- Request log:");
  checkRecord(legacy);
  // Dispatch renders consecutive lines in a Markdown paragraph with spaces in place of newlines.
  checkRecord(legacy.replace(`\n${mode}\n`, ` ${mode} `));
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
