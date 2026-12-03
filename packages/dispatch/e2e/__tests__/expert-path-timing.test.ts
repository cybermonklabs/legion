import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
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
const NO_EXTERNAL_IO = `globalThis.fetch = () => { throw new Error("Unexpected external fetch"); };
Bun.spawn = () => { throw new Error("Unexpected external command"); };
`;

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

const firstScreens = [
  ["inbox-first", "dispatch.first-screen", "/", undefined, 10],
  ["issue-a-first", "dispatch.first-screen", issue, issues[0], 30],
  ["issue-b-first", "dispatch.first-screen", issue, issues[1], 50],
  ["live-first", "dispatch.first-screen", live, undefined, 70],
] as const;

const inboxPressRoutes = Object.values(DISPATCH_TIMING_GET_ROUTES);

const namedPresses = [
  ["inbox-open", "dispatch.inbox.open", "/", ROUTES.ask, "GET", 200, 20, undefined],
  ["issue-a-answer", "dispatch.issue.answer", issue, ROUTES.askAnswer, "POST", 200, 40, issues[0]],
  [
    "issue-a-comment",
    "dispatch.issue.comment",
    issue,
    ROUTES.issueComments,
    "POST",
    201,
    60,
    issues[0],
  ],
  ["issue-b-answer", "dispatch.issue.answer", issue, ROUTES.askAnswer, "POST", 200, 70, issues[1]],
  [
    "issue-b-comment",
    "dispatch.issue.comment",
    issue,
    ROUTES.issueComments,
    "POST",
    201,
    95,
    issues[1],
  ],
  ["live-send", "dispatch.agent-live.send", live, ROUTES.live, "POST", 201, 110, undefined],
] as const;

const commonPressRanks = [
  ["configured", 20, 10.5, 18, 20],
  ["all", 40, 20.5, 36, 40],
] as const;
// The last three columns are the sample numbers at the median, p90 and maximum.
const pressRanks = {
  "inbox-open": commonPressRanks,
  "issue-a-answer": commonPressRanks,
  "issue-a-comment": [
    ["configured", 20, 10.5, 18, 20],
    ["all", 38, 19.5, 35, 38],
  ],
  "issue-b-answer": [
    ["configured", 22, 11.5, 20, 22],
    ["all", 39, 20, 36, 39],
  ],
  "issue-b-comment": [
    ["configured", 21, 12, 20, 22],
    ["all", 37, 20, 35, 38],
  ],
  "live-send": commonPressRanks,
} as const;

function pressServerBase(step: (typeof namedPresses)[number][0]): number {
  if (step === "issue-b-answer") return 35;
  if (step === "issue-b-comment") return 45;
  return 10;
}

function pressExamples(n: number, inboxRoute: (typeof inboxPressRoutes)[number] = ROUTES.ask) {
  const at = window.from + 5000 * n;
  return namedPresses.flatMap(
    ([step, name, view, defaultRoute, method, status, offset, key], i) => {
      if (
        (step === "issue-a-comment" && n > 38) ||
        (step === "issue-b-answer" && n > 39) ||
        (step === "issue-b-comment" && (n === 1 || n > 38))
      )
        return [];
      const user = n <= (key === issues[1] ? 22 : 20) ? login : other;
      const send = step === "live-send";
      const route = step === "inbox-open" ? inboxRoute : defaultRoute;
      const requestId = uuid(1000 + 100 * i + n);
      const serverMs = send ? 80 : pressServerBase(step) + n;
      const mark = markEnvelope(
        `${step}-${n}`,
        at + offset + n,
        name,
        view === "/" && n % 2 === 0 ? "/credentials/*" : view,
        user,
        {
          issue_key: key,
          request_id: requestId,
          request_route: route,
          request_ms: send ? 90 : serverMs + 5,
          duration_ms: offset + n,
          render_source: "element",
          event_duration_ms: 8 + n,
          input_delay_ms: 1,
          processing_ms: 2,
          presentation_ms: 5 + n,
        }
      );
      return [
        {
          step,
          issueKey: key,
          mark,
          request: {
            timestamp: stamp(at + serverMs),
            insertId: `press-${step}-${n}`,
            jsonPayload: {
              msg: "dispatch: request",
              caller: user,
              caller_kind: "user",
              method,
              status,
              route,
              path: route
                .replace("{id}", uuid(2000 + 100 * i + n))
                .replace("{key}", key ?? required(issues[n % 2]))
                .replace("{session_id}", `session-${n}`),
              elapsed_ms: serverMs,
              web_build: build,
              request_id: requestId,
              message_id: send ? uuid(n) : undefined,
            },
          },
        },
      ];
    }
  );
}

function allSteps() {
  const events: JournalEvent[] = [];
  const requests: RequestRow[] = [];
  const askIssues = new Map<string, string>();
  const marks: Mark[] = [];
  const turns: Turn[] = [];
  for (let n = 1; n <= 40; ++n) {
    const at = window.from + 5000 * n;
    const user = n <= 20 ? login : other;
    const message = uuid(n);
    const session = `session-${n}`;
    const inbox = n % 2 === 0 ? "/credentials/*" : "/";
    for (const [step, name, view, key, start] of firstScreens) {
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
    for (const example of pressExamples(n)) {
      const mark = required(projectMark(example.mark, scope));
      const request = required(projectRequest(example.request));
      marks.push(mark);
      requests.push(request);
      if (request.askId !== undefined) askIssues.set(request.askId, required(mark.issue));
    }
    requests.push(
      required(
        projectRequest({
          msg: "dispatch: request",
          method: "POST",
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
    askIssues,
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

test("named presses rank browser, server and Event Timing parts separately for both issues and cohorts", () => {
  const { rows } = makeReport(allSteps());
  for (const [step, , , route, method, , offset] of namedPresses) {
    const server = `Server ${method} ${route}`;
    const base = pressServerBase(step);
    for (const [cohort, count, middle, rank, last] of pressRanks[step]) {
      const send = step === "live-send";
      expect(figures(rows, step, cohort)).toEqual({
        count,
        median: offset + middle,
        p90: offset + rank,
        max: offset + last,
      });
      expect(figures(rows, step, cohort, server)).toEqual({
        count,
        median: send ? 80 : base + middle,
        p90: send ? 80 : base + rank,
        max: send ? 80 : base + last,
      });
      expect(figures(rows, step, cohort, "Browser request")).toEqual({
        count,
        median: send ? 90 : base + 5 + middle,
        p90: send ? 90 : base + 5 + rank,
        max: send ? 90 : base + 5 + last,
      });
      expect(figures(rows, step, cohort, "Event Timing duration")).toEqual({
        count,
        median: 8 + middle,
        p90: 8 + rank,
        max: 8 + last,
      });
      for (const part of ["Whole step", server]) {
        const row = required(
          rows.find((row) => row.step === step && row.cohort === cohort && row.part === part)
        );
        expect(row.source).toContain(`rum:${step}-${rank}, request:press-${step}-${rank}`);
      }
    }
  }
});

test("each issue press below 20 samples shows its own count and no figures in either cohort", () => {
  const input = allSteps();
  const marks = input.marks.filter((mark) => {
    const id = /^issue-[ab]-(?:answer|comment)-(\d+)$/.exec(mark.id);
    if (id === null) return true;
    const sample = Number(id[1]);
    return sample <= 3 || sample >= 38;
  });
  const { rows } = makeReport({ ...input, marks });
  for (const [step, route, configured, all] of [
    ["issue-a-answer", ROUTES.askAnswer, 3, 6],
    ["issue-a-comment", ROUTES.issueComments, 3, 4],
    ["issue-b-answer", ROUTES.askAnswer, 3, 5],
    ["issue-b-comment", ROUTES.issueComments, 2, 3],
  ] as const) {
    for (const part of ["Whole step", `Server POST ${route}`]) {
      for (const [cohort, count] of [
        ["configured", configured],
        ["all", all],
      ] as const) {
        expect(figures(rows, step, cohort, part)).toEqual({
          count,
          median: undefined,
          p90: undefined,
          max: undefined,
        });
      }
    }
  }
});

test("missing, duplicate or mismatched exact press joins give no browser or server timing", () => {
  const input = allSteps();
  const mark = required(input.marks.find((row) => row.id === "issue-a-comment-1"));
  const request = required(input.requests.find((row) => row.requestId === mark.requestId));
  const without = input.requests.filter((row) => row !== request);
  const legacy = required(pressExamples(1).find((example) => example.step === "issue-a-comment"));
  const malformedSpan = required(
    projectMark(
      markEnvelope(mark.id, mark.at, mark.name, mark.view, mark.login, {
        ...legacy.mark.attributes.attributes.context,
        press_to_mark_ms: "61",
      }),
      scope
    )
  );
  const mismatches: Partial<RequestRow>[] = [
    { caller: other },
    { build: build.toLowerCase() },
    { method: "GET", kind: "read" },
    { route: ROUTES.askAnswer },
    { at: request.at + 60_000 },
    { issue: issues[1] },
    { elapsed: 200 },
  ];
  for (const variant of [
    { requests: without },
    { requests: [...input.requests, { ...request, insertId: "duplicate" }] },
    { marks: [...input.marks, { ...mark, id: "duplicate" }] },
    { marks: [...input.marks, { ...mark, id: "duplicate-other-issue", issue: issues[1] }] },
    { marks: input.marks.map((row) => (row === mark ? { ...row, issue: "OTHER-1" } : row)) },
    { marks: input.marks.map((row) => (row === mark ? malformedSpan : row)) },
    ...mismatches.map((patch) => ({ requests: [...without, { ...request, ...patch }] })),
  ]) {
    const { rows, notes } = makeReport({ ...input, ...variant });
    for (const [part, offset] of [
      ["Whole step", 60],
      [`Server POST ${ROUTES.issueComments}`, 10],
      ["Browser request", 15],
    ] as const) {
      expect(figures(rows, "issue-a-comment", "configured", part)).toEqual({
        count: 19,
        median: undefined,
        p90: undefined,
        max: undefined,
      });
      expect(figures(rows, "issue-a-comment", "all", part)).toEqual({
        count: 37,
        median: offset + 20,
        p90: offset + 35,
        max: offset + 38,
      });
    }
    expect(notes.join("\n")).toMatch(/Configured login Issue A post comment, .* 19 joined/);
  }
});

test("a live-first comment keeps its draw percentile and joins a request logged before the window", () => {
  const input = allSteps();
  const original = required(
    pressExamples(18).find((example) => example.step === "issue-a-comment")
  );
  const { id } = original.mark;
  const at = window.from + 50;
  const context = {
    ...original.mark.attributes.attributes.context,
    duration_ms: 78,
    request_ms: 900,
    press_to_mark_ms: 1_000,
    press_view: issue,
  };
  const project = (patch: Record<string, unknown> = {}) =>
    projectMark(
      markEnvelope(id, at, "dispatch.issue.comment", "/settings", login, { ...context, ...patch }),
      scope
    );
  const mark = required(project());
  const request = required(
    projectRequest({
      ...original.request,
      timestamp: stamp(window.from - 120),
      jsonPayload: { ...original.request.jsonPayload, elapsed_ms: 800 },
    })
  );
  const report = (candidate: Mark, log = request) =>
    makeReport({
      ...input,
      marks: input.marks.map((row) => (row.id === id ? candidate : row)),
      requests: input.requests.map((row) => (row.requestId === request.requestId ? log : row)),
    }).rows;
  const rows = report(mark);
  expect(figures(rows, "issue-a-comment", "configured")).toEqual({
    count: 20,
    median: 70.5,
    p90: 78,
    max: 80,
  });
  const server = `Server POST ${ROUTES.issueComments}`;
  expect(figures(rows, "issue-a-comment", "configured", server).max).toBe(800);
  expect(figures(rows, "issue-a-comment", "configured", "Browser request").max).toBe(900);

  for (const rejected of [
    report(required(project({ press_to_mark_ms: 850 }))),
    report(required(project({ duration_ms: 1_001 }))),
    report(required(project({ press_view: live }))),
    report(mark, { ...request, at: window.from - 5_200 }),
    report(mark, { ...request, at: window.from + 5_000 }),
  ]) {
    for (const part of ["Whole step", server, "Browser request"]) {
      expect(figures(rejected, "issue-a-comment", "configured", part).count).toBe(19);
    }
  }
});

test("an issue press without a selected issue is counted but has no issue row", () => {
  const input = allSteps();
  const marks = input.marks.map((mark) =>
    mark.id === "issue-a-answer-1" ? { ...mark, issue: "OTHER-1" } : mark
  );
  const { rows, notes } = makeReport({ ...input, marks });
  expect(figures(rows, "issue-a-answer", "configured").count).toBe(19);
  expect(figures(rows, "issue-b-answer", "configured").count).toBe(22);
  expect(notes).toContain(
    "Configured login issue press marks without a selected issue: 1. No issue page receives these marks."
  );
});

test("a named press draw upper bound stays separate while its exact request still counts", () => {
  const input = allSteps();
  const marks = input.marks.map(
    (mark): Mark =>
      mark.id === "inbox-open-1" ? { ...mark, render: "frame_bound", renderBound: 16 } : mark
  );
  const { rows, notes } = makeReport({ ...input, marks });
  expect(figures(rows, "inbox-open", "configured").count).toBe(19);
  expect(figures(rows, "inbox-open", "configured", "Draw upper bound").count).toBe(1);
  expect(figures(rows, "inbox-open", "configured", "Draw bound width").count).toBe(1);
  expect(figures(rows, "inbox-open", "configured", `Server GET ${ROUTES.ask}`).count).toBe(20);
  expect(notes.join("\n")).toContain(
    "19 joined with an observed draw, 1 joined with a draw upper bound, 0 excluded"
  );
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
  const context = {
    duration_ms: 1,
    render_source: "element",
    request_id: uuid(1),
    request_route: ROUTES.ask,
    request_ms: 1,
  };
  const click = markEnvelope(
    "automatic-click",
    window.from,
    "dispatch.inbox.open",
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

test("press projection keeps only approved IDs, route roles and timing fields", () => {
  const [open, answer] = pressExamples(1);
  const raw = required(open).request;
  const { jsonPayload } = raw;
  const fields = { ...jsonPayload, body: "private content", credential: "private credential" };
  const structured = required(projectRequest({ ...raw, jsonPayload: fields }));
  expect(structured).toMatchObject({
    route: ROUTES.ask,
    method: "GET",
    requestId: jsonPayload.request_id,
  });
  expect(projectRequest(slogLine({ ...raw, jsonPayload: fields }))).toMatchObject({
    route: ROUTES.ask,
    method: "GET",
    requestId: jsonPayload.request_id,
  });
  for (const patch of [
    { status: 201 },
    { caller_kind: "session" },
    { method: "POST" },
    { path: `${jsonPayload.path}?credential=private` },
    { route: "/api/v1/asks/actual-id" },
  ]) {
    expect(projectRequest({ ...raw, jsonPayload: { ...jsonPayload, ...patch } })).toBeUndefined();
  }
  for (const patch of [
    { request_id: undefined },
    { request_id: "not-a-timing-id" },
    { method: "POST" },
    { caller_kind: "session" },
    { aborted: true },
    { route: ROUTES.inbox, path: ROUTES.inbox },
  ]) {
    expect(
      projectRequest({ ...raw, jsonPayload: { ...fields, status: 304, ...patch } })
    ).toBeUndefined();
  }
  const serialized = JSON.stringify(structured);
  expect(serialized).not.toContain(jsonPayload.path);
  expect(serialized).not.toContain("private");
  const malformed = projectRequest({
    ...raw,
    jsonPayload: { ...jsonPayload, request_id: "AAAAAAAA-AAAA-AAAA-AAAA-AAAAAAAAAAAA" },
  });
  expect(required(malformed).requestId).toBeUndefined();
  expect(
    projectRequest({
      ...raw,
      jsonPayload: {
        ...jsonPayload,
        route: ROUTES.live,
        path: "/api/v1/agents/host%3Asession/messages",
      },
    })
  ).toMatchObject({ route: ROUTES.live, requestId: jsonPayload.request_id, session: undefined });
  expect(projectRequest(required(answer).request)).toMatchObject({ askId: uuid(2101) });
  const answerRequest = required(answer).request;
  expect(
    projectRequest({
      ...answerRequest,
      jsonPayload: { ...answerRequest.jsonPayload, path: "/api/v1/asks/private-not-an-id/answer" },
    })
  ).toBeUndefined();

  const mark = required(projectMark(required(answer).mark, scope));
  expect(mark).toMatchObject({
    name: "dispatch.issue.answer",
    requestRoute: ROUTES.askAnswer,
    requestId: required(answer).request.jsonPayload.request_id,
    issue: issues[0],
    requestMs: 16,
    elapsed: 41,
    eventDuration: 9,
  });
  for (const [view, route, requestId] of [
    ["/", ROUTES.askAnswer, uuid(1)],
    [issue, ROUTES.ask, uuid(1)],
    [issue, `/api/v1/asks/${uuid(2)}/answer?private=secret`, uuid(1)],
    [issue, ROUTES.askAnswer, "not-a-uuid"],
  ] as const) {
    const projected = required(
      projectMark(
        markEnvelope("invalid-join", window.from, "dispatch.issue.answer", view, login, {
          request_route: route,
          request_id: requestId,
          display_text: "private content",
        }),
        scope
      )
    );
    expect(projected.requestId).toBeUndefined();
    expect(JSON.stringify(projected)).not.toMatch(/private|not-a-uuid/);
  }
  for (const name of [
    "dispatch.inbox.filter",
    "dispatch.issue.details",
    "dispatch.agent-live.help",
  ]) {
    expect(
      projectMark(markEnvelope("old-action", window.from, name, "/", login, {}), scope)
    ).toBeUndefined();
  }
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
    mark.name === "dispatch.inbox.open" ? { ...mark, elapsed: 201 } : mark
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

const scopeFlags = ["--login", login, "--issue-a", issues[0], "--issue-b", issues[1]];
const readFlags = [...scopeFlags, "--from", stamp(window.from), "--to", stamp(window.to)];
const cloudFlags = [
  "--logging-project=fixture-project",
  "--logging-location=global",
  "--logging-bucket=fixture-bucket",
  "--logging-view=fixture-view",
];

function fixtureAccessFilters(from: string, to: string) {
  const route = (value: string) =>
    `(textPayload:" route=${value} " OR jsonPayload.route="${value}")`;
  const term = (field: string, value: string, fold = false) => {
    const literal = `${field}=${value}`.replaceAll(/[.*+?^${}()|[\]\\]/g, "\\$&");
    const pattern = `(^| )${fold ? `(?i:${literal})` : literal}( |$)`;
    return `(textPayload =~ ${JSON.stringify(pattern)} OR jsonPayload.${field}="${value}")`;
  };
  const match = (clauses: string[], method: string, caller: string, status: number, extra = "") =>
    `((${clauses.join(" OR ")}) AND ${term("method", method)} AND ${term("caller_kind", caller)} AND (${term("status", String(status))} OR jsonPayload.status=${status})${extra})`;
  const prefix =
    `resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND timestamp >= "${from}" AND timestamp < "${to}" AND ` +
    '(textPayload:"msg=\\"dispatch: request\\"" OR jsonPayload.msg="dispatch: request") AND';
  const firstScreen = match(
    [ROUTES.inbox, ROUTES.replies, ROUTES.live]
      .map(route)
      .concat(issues.map((key) => term("path", `/api/v1/issues/${key}`, true))),
    "GET",
    "user",
    200
  );
  const supplement = [
    match(
      [ROUTES.ask, ROUTES.issueComments, ROUTES.issueMessages, ROUTES.artifactComments].map(route),
      "GET",
      "user",
      200
    ),
    match([route(ROUTES.askAnswer)], "POST", "user", 200),
    match([ROUTES.issueComments, ROUTES.live, ROUTES.sendV2].map(route), "POST", "user", 201),
    match([route(ROUTES.accept)], "POST", "session", 200),
    match([route(ROUTES.acceptV2)], "PUT", "session", 200),
  ];
  const revalidation = match(
    inboxPressRoutes.map(route),
    "GET",
    "user",
    304,
    ' AND (textPayload:" request_id=" OR jsonPayload.request_id:*)'
  );
  return {
    first: `${prefix} (${firstScreen})`,
    supplement: `${prefix} (${supplement.join(" OR ")})`,
    telemetrySupplement: `${prefix} (${supplement.join(" OR ")} OR ${revalidation})`,
  };
}

function postRollFlags(origin: string, merge: string, serverBuild: string): string[] {
  return [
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
}

function timingRow(markdown: string, title: string, part: string, cohort: string): string {
  return required(
    markdown.split("\n").find((line) => line.startsWith(`| ${title} | ${part} | ${cohort} |`))
  );
}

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
  return timingRow(markdown, "Message delivery", part, cohort);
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
  const requestFilters = fixtureAccessFilters(
    stamp(window.from - 20_000),
    stamp(window.to + ACCEPT_WINDOW)
  );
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
  if (filter === ${JSON.stringify(requestFilters.first)}) console.log("[]");
  else if (filter === ${JSON.stringify(requestFilters.telemetrySupplement)}) {
    console.log(${JSON.stringify(JSON.stringify(requests))});
  } else process.exit(1);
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
  const post = postRollFlags(origin, merge, serverBuild);
  const args = [...post, ...cloudFlags];
  const env = {
    PATH: directory,
    DATADOG_DISPATCH_RUM_READ: "fixture-rum",
    DISPATCH_TOKEN: "fixture-journal",
  };
  const [run, fileRun] = await Promise.all([
    cli(args, env, preload),
    cli([...post, "--log-file", local], env, preload),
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
  expect(() => checkRecord(missingSplits.replace("Timing report format: 4.\n\n", ""))).toThrow(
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
  const first = fixtureAccessFilters(stamp(window.from), stamp(window.to));
  const capped = fixtureAccessFilters(stamp(window.from), cutoff);
  await Bun.write(
    gcloud,
    `#!${process.execPath}
const [resource, action, filter, ...flags] = process.argv.slice(2);
if (resource !== "logging" || action !== "read") process.exit(1);
if (flags.includes("--limit=20") && !flags.some((flag) => flag.startsWith("--view="))) {
  console.log("[]");
} else if (filter === ${JSON.stringify(first.supplement)}) {
  console.log("[]");
} else {
  if (!["--view=fixture-view", "--order=desc", "--limit=20000", "--format=json"].every((flag) => flags.includes(flag))) process.exit(1);
  if (filter !== ${JSON.stringify(first.first)} && filter !== ${JSON.stringify(capped.first)}) process.exit(1);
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
  const run = await cli([...readFlags, ...cloudFlags], { PATH: directory });
  expect(run.status).toBe(0);
  expect(run.stderr).toBe("");
  expect(run.stdout).toContain("| 20 | 10.5 | 18 | 20 | Request log:");
  const queries = run.stdout.split("\n").filter((line) => line.startsWith("- Request log ("));
  expect(queries).toHaveLength(3);
  expect(queries[0]).toContain(
    `19998 kept before exact projection, capped page cutoff: envelope timestamp >= ${cutoff}`
  );
  expect(queries[0]).toContain(`timestamp < "${stamp(window.to)}"`);
  expect(queries[1]).toContain("10 returned before exact projection");
  expect(queries[1]).toContain(`timestamp >= "${stamp(window.from)}" AND timestamp < "${cutoff}"`);
  expect(queries[2]).toContain("0 returned before exact projection");
  expect(queries[2]).toContain(`timestamp < "${stamp(window.to)}"`);
  expect(run.stdout).not.toContain("secret-example");
  checkRecord(run.stdout);
});

test("Cloud and file reads time exact press joins and attribute historical issue endpoints separately", async () => {
  const directory = dirs();
  const origin = "http://127.0.0.1:8766";
  const merge = "1".repeat(40);
  const server = "2".repeat(40);
  const postExamples = Array.from({ length: 40 }, (_, i) =>
    pressExamples(i + 1, ROUTES.live)
  ).flat();
  // Revalidate the configured login's p90 Inbox press on a route the first screen also reads.
  const postRequests = postExamples.map(({ request }) =>
    request.insertId === "press-inbox-open-18"
      ? { ...request, jsonPayload: { ...request.jsonPayload, status: 304 } }
      : request
  );
  const revalidation = required(postRequests.find(({ jsonPayload }) => jsonPayload.status === 304));
  const askLists = Object.fromEntries(
    issues.map((key) => [
      `${origin}/api/v1/issues/${key}/asks?state=all`,
      postExamples.flatMap(({ issueKey, request }) =>
        request.jsonPayload.route === ROUTES.askAnswer && issueKey === key
          ? [
              {
                id: request.jsonPayload.path.split("/")[4],
                issue_key: key,
                question: "private ask text",
              },
            ]
          : []
      ),
    ])
  );
  const answer = required(
    postRequests.find(({ jsonPayload }) => jsonPayload.route === ROUTES.askAnswer)
  );
  const historicalRequests = [
    ...postRequests.filter(({ jsonPayload }) => jsonPayload.method === "POST"),
    ...inboxPressRoutes.flatMap((route) =>
      Array.from({ length: 40 }, (_, i) => required(pressExamples(i + 1, route)[0]).request)
    ),
    ...[uuid(9001), uuid(9002), "private-not-an-id"].map((id, i) => ({
      ...answer,
      jsonPayload: {
        ...answer.jsonPayload,
        path: `/api/v1/asks/${id}/answer`,
        caller: i === 1 ? other : login,
      },
    })),
  ].map(({ timestamp, jsonPayload }, i) => ({
    timestamp,
    insertId: `historical-${i}`,
    jsonPayload: {
      ...jsonPayload,
      request_id: undefined,
      message_id: undefined,
      web_build: undefined,
      body: "private request body",
    },
  }));
  const historyFilters = fixtureAccessFilters(stamp(window.from), stamp(window.to));
  const postFilters = fixtureAccessFilters(
    stamp(window.from - 20_000),
    stamp(window.to + ACCEPT_WINDOW)
  );
  const isSharedRead = ({
    jsonPayload,
  }: {
    jsonPayload: { method: string; route: string; status: number };
  }) =>
    jsonPayload.method === "GET" && jsonPayload.route === ROUTES.live && jsonPayload.status === 200;
  const responses = {
    [historyFilters.first]: historicalRequests.filter(isSharedRead),
    [historyFilters.supplement]: historicalRequests.filter((entry) => !isSharedRead(entry)),
    [postFilters.first]: postRequests.filter(isSharedRead),
    [postFilters.telemetrySupplement]: postRequests.filter((entry) => !isSharedRead(entry)),
  };
  const gcloud = join(directory, "gcloud");
  const git = join(directory, "git");
  const preload = join(directory, "source-fixtures.js");
  const offline = join(directory, "no-external-io.js");
  const postFile = join(directory, "post.log");
  const historicalFile = join(directory, "history.log");
  await Promise.all([
    Bun.write(
      gcloud,
      `#!${process.execPath}
const [resource, action, filter, ...flags] = process.argv.slice(2);
if (resource !== "logging" || action !== "read") process.exit(1);
if (!flags.includes("--view=fixture-view") && flags.includes("--limit=20") && filter.includes("every live server process serves one build")) {
  console.log("[]");
} else {
  if (!["--view=fixture-view", "--order=desc", "--limit=20000", "--format=json"].every((flag) => flags.includes(flag))) process.exit(1);
  const responses = ${JSON.stringify(responses)};
  if (!Object.hasOwn(responses, filter)) process.exit(1);
  console.log(JSON.stringify(responses[filter]));
}
`
    ),
    Bun.write(
      git,
      `#!${process.execPath}
if (process.argv.slice(2).join(" ") !== "merge-base --is-ancestor ${merge} ${server}") process.exit(1);
`
    ),
    Bun.write(
      preload,
      `let postRoll = false;
const askLists = ${JSON.stringify(askLists)};
const [a, b] = Object.keys(askLists);
globalThis.fetch = async (url, options) => {
  if (url.href === "https://api.datadoghq.com/api/v2/rum/events/search" && options?.method === "POST") {
    postRoll = true;
    const query = JSON.parse(options.body).filter.query;
    if (!${JSON.stringify(namedPresses.map(([, name]) => `"${name}"`))}.every((name) => query.includes(name))) throw new Error("Missing press name");
    return Response.json({ data: ${JSON.stringify(postExamples.map(({ mark }) => mark))}, meta: { status: "done" } });
  }
  if (url.href === "${origin}/api/v2/events?sort=-id&limit=1000" && options?.method === "GET") {
    return Response.json({ items: [] });
  }
  if (Object.hasOwn(askLists, url.href)) {
    if (postRoll || options?.method !== "GET" || options.headers.Authorization !== "Bearer fixture-journal") {
      throw new Error("Unexpected issue ask read");
    }
    if (url.href === b) {
      const [first] = askLists[b];
      switch (process.env.ASK_LIST_FIXTURE) {
        case "malformed": return Response.json([{ ...first, id: "private-not-an-id" }]);
        case "wrong-issue": return Response.json([{ ...first, issue_key: "${issues[0]}" }]);
        case "conflict": return Response.json([{ ...first, id: askLists[a][0].id }]);
      }
    }
    return Response.json(askLists[url.href]);
  }
  throw new Error("Unexpected fixture fetch");
};
`
    ),
    Bun.write(offline, NO_EXTERNAL_IO),
    Bun.write(postFile, postRequests.map(slogLine).join("\n")),
    Bun.write(
      historicalFile,
      [
        ...historicalRequests,
        { ...revalidation, jsonPayload: { ...revalidation.jsonPayload, web_build: undefined } },
      ]
        .map(slogLine)
        .join("\n")
    ),
  ]);
  await Promise.all([chmod(gcloud, 0o755), chmod(git, 0o755)]);
  const post = postRollFlags(origin, merge, server);
  const historical = [
    ...scopeFlags,
    "--from",
    stamp(window.from + 600_000),
    "--logs-from",
    stamp(window.from),
    "--to",
    stamp(window.to),
  ];
  const env = {
    PATH: directory,
    DATADOG_DISPATCH_RUM_READ: "fixture-rum",
    DISPATCH_TOKEN: "fixture-journal",
  };
  const [postCloud, postLocal] = await Promise.all([
    cli([...post, ...cloudFlags], env, preload),
    cli([...post, "--log-file", postFile], env, preload),
  ]);
  const [historyCloud, historyLocal, fileOnly] = await Promise.all([
    cli([...historical, "--dispatch-url", origin, ...cloudFlags], env, preload),
    cli([...historical, "--dispatch-url", origin, "--log-file", historicalFile], env, preload),
    cli([...historical, "--log-file", historicalFile], { ...env, DISPATCH_URL: origin }, offline),
  ]);
  for (const run of [postCloud, postLocal, historyCloud, historyLocal, fileOnly]) {
    expect(run.status).toBe(0);
    expect(run.stderr).toBe("");
    for (const secret of [
      uuid(2001),
      uuid(2101),
      uuid(9001),
      "private request body",
      "private ask text",
      "private-not-an-id",
    ]) {
      expect(run.stdout).not.toContain(secret);
    }
    checkRecord(run.stdout);
  }
  for (const run of [historyCloud, historyLocal]) {
    expect(run.stdout).toContain(`Issue A: ${issues[0]}. Issue B: ${issues[1]}.`);
    expect(run.stdout).toContain(
      "Configured login historical ask answers without a join to either selected issue: 1."
    );
    expect(run.stdout).toContain(
      "All people historical ask answers without a join to either selected issue: 2."
    );
    expect(run.stdout).toContain("including a missing or deleted ask");
    const queries = run.stdout
      .split("\n")
      .filter((line) => line.startsWith("- Issue ask attribution:"));
    expect(queries).toEqual(
      Object.keys(askLists).map(
        (url) => `- Issue ask attribution: GET ${url}. Used only \`id\` and \`issue_key\`.`
      )
    );
  }
  expect(fileOnly.stdout).not.toContain("- Issue ask attribution:");
  expect(fileOnly.stdout).toContain(
    "Configured login historical ask answers without a join to either selected issue: 43."
  );
  expect(fileOnly.stdout).toContain(
    "All people historical ask answers without a join to either selected issue: 81."
  );
  expect(fileOnly.stdout).toContain(
    "No issue ask lists were read; no answer request can be attributed to either issue."
  );
  const titles = {
    "inbox-open": "Inbox open row",
    "issue-a-answer": "Issue A answer ask",
    "issue-a-comment": "Issue A post comment",
    "issue-b-answer": "Issue B answer ask",
    "issue-b-comment": "Issue B post comment",
    "live-send": "Agent live Send",
  };
  for (const [step, , , route, method, , offset] of namedPresses) {
    const base = pressServerBase(step);
    for (const [group, n, median, p90, last] of pressRanks[step]) {
      const cohort = group === "configured" ? "Configured login" : "All people";
      const title = titles[step];
      const postRoute = step === "inbox-open" ? ROUTES.live : route;
      const endpointFigures =
        step === "live-send" ? [n, 80, 80, 80] : [n, base + median, base + p90, base + last];
      const ranked = required(
        postRequests.find(({ insertId }) => insertId === `press-${step}-${p90}`)
      );
      for (const [part, figures] of [
        ["Whole step", [n, offset + median, offset + p90, offset + last]],
        [`Server ${method} ${postRoute}`, endpointFigures],
      ] as const) {
        const cloudRow = timingRow(postCloud.stdout, title, part, cohort);
        const fileRow = timingRow(postLocal.stdout, title, part, cohort);
        expect(cloudRow).toContain(`| ${figures.join(" | ")} |`);
        expect(fileRow.split("|").slice(1, 10)).toEqual(cloudRow.split("|").slice(1, 10));
        const evidence = decodeURIComponent(cloudRow);
        expect(evidence).toContain(`insertId="${ranked.insertId}"`);
        expect(evidence).toContain(`@context.request_id:${ranked.jsonPayload.request_id}`);
      }
      for (const endpoint of step === "inbox-open" ? inboxPressRoutes : [route]) {
        const part = `Server ${method} ${endpoint}`;
        const cloudRow = timingRow(historyCloud.stdout, title, part, cohort);
        const fileRow = timingRow(historyLocal.stdout, title, part, cohort);
        expect(cloudRow).toContain(`| ${endpointFigures.join(" | ")} |`);
        expect(cloudRow).toContain(
          `| Unattributed | ${stamp(window.from)} to ${stamp(window.to)} |`
        );
        expect(cloudRow).toContain("not a press join");
        expect(fileRow.split("|").slice(1, 10)).toEqual(cloudRow.split("|").slice(1, 10));
        const offlineRow = timingRow(fileOnly.stdout, title, part, cohort);
        if (route === ROUTES.askAnswer) {
          expect(offlineRow).toContain("| 0 | — | — | — |");
        } else {
          expect(offlineRow.split("|").slice(1, 10)).toEqual(cloudRow.split("|").slice(1, 10));
        }
      }
      expect(timingRow(historyCloud.stdout, title, "Whole step", cohort)).toContain(
        "| 0 | — | — | — | No historical browser clock"
      );
    }
  }
  for (const run of [postCloud, postLocal]) {
    expect(
      timingRow(run.stdout, "Agent live first screen", "Server GET session messages", "All people")
    ).toContain("| 39 | 31 | 47 | 50 |");
  }
  for (const run of [historyCloud, historyLocal]) {
    expect(
      timingRow(run.stdout, "Agent live first screen", "Server GET session messages", "All people")
    ).toContain("| 40 | 30.5 | 46 | 50 |");
  }
  expect(deliveryRow(historyCloud.stdout, deliveryParts[0], "All people")).toContain(
    "| 0 | — | — | — |"
  );
  for (const [variant, error] of [
    ["malformed", "A Dispatch issue ask list has invalid ID or issue evidence."],
    ["wrong-issue", "A Dispatch issue ask list has invalid ID or issue evidence."],
    ["conflict", "The Dispatch issue ask lists disagree on which issue owns an ask."],
  ]) {
    const run = await cli(
      [...historical, "--dispatch-url", origin, "--log-file", historicalFile],
      { ...env, ASK_LIST_FIXTURE: variant },
      preload
    );
    expect(run.status).toBe(2);
    expect(run.stderr.trim()).toBe(error);
    expect(run.stdout).toBe("");
  }
});

test("the current historical validator requires named press rows, enough events and linked causes", () => {
  const input = allSteps();
  const markdown = renderReport(makeReport({ ...input, build: undefined, marks: [] }), [], []);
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
    [markdown.replace("Timing report format: 4.\n\n", ""), "Unsupported timing report format."],
    [
      markdown.replace(whole, whole.replace(answer, "Issue A Details")),
      "Timing table: invalid row.",
    ],
    [
      markdown.replace(whole, whole.replace(answer, "Issue answer ask")),
      "Timing table: invalid row.",
    ],
    [
      markdown.replace(server, server.replace(ROUTES.askAnswer, ROUTES.issueComments)),
      `${answer}: invalid timing part.`,
    ],
  ] as const) {
    expect(() => checkRecord(canonical(invalid))).toThrow(error);
  }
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
  const cases = [
    [markdown, ""],
    [missingSplit, "missing Stream store to estimated plugin receipt row for All people"],
    [withoutDeliverySplits(markdown), "missing Send request entry to accept request entry row"],
    [numbered, "Inbox open row: 19 events cannot give figures"],
    [slow, "Inbox open row: p90 exceeds 200 ms without a reviewed cause"],
    [missing, "Inbox open row: missing timing row"],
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

test("archived format 3 and formatless v1 require explicit selection without source reads", async () => {
  const directory = dirs();
  const local = join(directory, "historical.log");
  const offline = join(directory, "no-external-io.js");
  await Promise.all([Bun.write(local, requestText(1)), Bun.write(offline, NO_EXTERNAL_IO)]);
  const current = await cli([...readFlags, "--log-file", local], undefined, offline);
  expect(current.status).toBe(0);
  const mode =
    "Historical mode. No Datadog read. Browser parts not present in these sources are marked as unmeasured.";
  expect(current.stdout).toContain(`\n${mode}\n`);
  const noSplits = withoutDeliverySplits(current.stdout);
  expect(() => checkRecord(noSplits)).toThrow("missing Send request entry");
  const format = /^Timing report format: 4\.\n\n/m;
  expect(() => checkRecord(current.stdout.replace(format, ""))).toThrow(
    "Unsupported timing report format."
  );
  const archived = current.stdout
    .replace(format, "Timing report format: 3.\n\n")
    .replace(/^\| Issue B (answer ask|post comment) \|.*\n/gm, "")
    .replaceAll("| Issue A answer ask |", "| Issue answer ask |")
    .replaceAll("| Issue A post comment |", "| Issue post comment |");
  checkRecord(archived, "legacy-v3");
  expect(() => checkRecord(archived)).toThrow("Unsupported timing report format.");
  expect(() => checkRecord(current.stdout, "legacy-v3")).toThrow(
    "Unsupported timing report format."
  );
  expect(() => checkRecord(archived.replace("format: 3.", "format: 4."))).toThrow(
    "Timing table: invalid row."
  );
  expect(() => checkRecord(withoutDeliverySplits(archived), "legacy-v3")).toThrow(
    "missing Send request entry"
  );
  const oldAnswer = timingRow(
    archived,
    "Issue answer ask",
    `Server POST ${ROUTES.askAnswer}`,
    "All people"
  );
  expect(() => checkRecord(archived.replace(`${oldAnswer}\n`, ""), "legacy-v3")).toThrow(
    "Issue answer ask: missing Server POST"
  );
  const archivedPath = join(directory, "archived-v3.md");
  await Bun.write(archivedPath, archived);
  const oldV3 = await cli(["--check-record", archivedPath, "--legacy-v3"], undefined, offline);
  expect(oldV3.status).toBe(0);
  expect(oldV3.stdout).toContain("passes validation");
  const unselected = await cli(["--check-record", archivedPath], undefined, offline);
  expect(unselected.status).toBe(2);
  expect(unselected.stderr.trim()).toBe("Unsupported timing report format.");
  const legacyNames: Record<string, string> = {
    "Inbox open row": "Inbox Filter",
    "Issue answer ask": "Issue A Details",
    "Issue post comment": "Issue B Details",
    "Agent live Send": "Agent live Help",
  };
  const legacy = withoutDeliverySplits(archived)
    .replace("Timing report format: 3.\n\n", "")
    .replace(/^- (Configured login|All people) delivery logs:.*\n/gm, "")
    .replace("- Request and listener Send logs:", "- Request log:")
    .split("\n")
    .flatMap((line) => {
      const title = line.split("|")[1]?.trim();
      const old = title === undefined ? undefined : legacyNames[title];
      if (!title || !old) return [line];
      return line.startsWith(`| ${title} | Whole step |`) ? [line.replace(title, old)] : [];
    })
    .join("\n");
  expect(() => checkRecord(legacy)).toThrow("Unsupported timing report format.");
  expect(() => checkRecord(noSplits, "legacy-v1")).toThrow("Unsupported timing report format.");
  checkRecord(legacy, "legacy-v1");
  // Dispatch renders consecutive lines in a Markdown paragraph with spaces in place of newlines.
  const canonical = legacy.replace(`\n${mode}\n`, ` ${mode} `);
  checkRecord(canonical, "legacy-v1");
  const path = join(directory, "legacy.md");
  await Bun.write(path, canonical);
  const run = await cli(["--check-record", path, "--legacy-v1"], undefined, offline);
  expect(run.status).toBe(0);
  expect(run.stdout).toContain("passes validation");
});

test("post-roll windows widen for each cohort and reject a differently cased asset", () => {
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
    ["all", 39, window.to],
  ]);
});
