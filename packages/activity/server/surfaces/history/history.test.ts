import { describe, expect, test } from "bun:test";
import { trimEvent } from "./collect";
import { type IssueRecord, issueRecord, type RawIssue } from "./dispatch";
import { type PullRecord, parsePull } from "./github";
import { assembleHistory, duration, personName, readTime } from "./history";

const hour = 3_600_000;
const t0 = Date.UTC(2026, 0, 1);
const h = (hours: number) => t0 + hours * hour;
const iso = (hours: number) => new Date(h(hours)).toISOString();
const ref = (label: string) => ({ label, href: `https://dispatch.example.test/${label}` });

function issue(key: string, overrides: Partial<IssueRecord> = {}): IssueRecord {
  return {
    key,
    title: `Title of ${key}`,
    parent: null,
    assignee: "avery.lee@example.test",
    status: "in_progress",
    createdAt: h(0),
    ref: ref(key),
    closes: [],
    statusChanges: [],
    asks: [],
    versions: [],
    approvals: [],
    comments: [],
    assignees: [],
    work: [],
    pulls: [],
    children: [],
    sessions: [],
    claims: [],
    ...overrides,
  };
}

function pull(id: string, overrides: Record<string, unknown>): PullRecord {
  return parsePull(id, {
    number: Number(id.split("#")[1]),
    title: `Change ${id}`,
    url: `https://github.com/${id.replace("#", "/pull/")}`,
    state: "OPEN",
    isDraft: false,
    createdAt: iso(0),
    mergedAt: null,
    closedAt: null,
    commits: { totalCount: 0, nodes: [] },
    timelineItems: { pageInfo: { hasNextPage: false }, nodes: [] },
    ...overrides,
  });
}

const version = (doc: "spec" | "plan", number: number, at: number) => ({
  doc,
  number,
  at: h(at),
  ref: ref(`spec-v${number}`),
});

function demo() {
  const issues = new Map<string, IssueRecord>([
    [
      "DEMO-1",
      issue("DEMO-1", {
        children: ["DEMO-2", "DEMO-3"],
        versions: [
          version("spec", 1, 0),
          version("spec", 2, 10),
          version("spec", 3, 30),
          version("spec", 4, 40),
        ],
        approvals: [
          {
            doc: "spec",
            version: 2,
            at: h(12),
            by: "avery.lee@example.test",
            outcome: "approved",
            ref: ref("approval"),
          },
        ],
        asks: [
          {
            id: "a1",
            kind: "question",
            question: "Which one?",
            askedOf: null,
            openedAt: h(50),
            closedAt: h(80),
            end: "answered",
            endedBy: "avery.lee@example.test",
            ref: ref("ask-a1"),
          },
        ],
      }),
    ],
    [
      "DEMO-2",
      issue("DEMO-2", {
        parent: "DEMO-1",
        createdAt: h(20),
        closes: [{ at: h(60), closed: true }],
        status: "done",
        pulls: [{ id: "acme/app#7", linkedAt: h(20), links: [{ from: h(20), to: null }] }],
      }),
    ],
    [
      "DEMO-3",
      issue("DEMO-3", {
        parent: "DEMO-1",
        createdAt: h(30),
        pulls: [{ id: "acme/app#8", linkedAt: h(30), links: [{ from: h(30), to: null }] }],
      }),
    ],
  ]);
  const pulls = new Map<string, PullRecord>([
    [
      "acme/app#7",
      pull("acme/app#7", {
        createdAt: iso(21),
        state: "MERGED",
        mergedAt: iso(55),
        closedAt: iso(55),
        timelineItems: {
          pageInfo: { hasNextPage: false },
          nodes: [
            {
              __typename: "PullRequestReview",
              submittedAt: iso(45),
              state: "APPROVED",
              author: { login: "kim" },
            },
          ],
        },
      }),
    ],
    [
      "acme/app#8",
      pull("acme/app#8", { createdAt: iso(31), isDraft: true, state: "CLOSED", closedAt: iso(70) }),
    ],
  ]);
  return assembleHistory({ root: "DEMO-1", issues, pulls, now: h(100), workHours: 2 });
}

describe("assembleHistory", () => {
  test("the issue comes first, then its children, the one open longest first", () => {
    expect(demo().rows.map((row) => [row.key, row.depth])).toEqual([
      ["DEMO-1", 0],
      ["DEMO-3", 1],
      ["DEMO-2", 1],
    ]);
  });

  test("the whole tree's bar shows the ask that waited on the owner", () => {
    const person = demo().all.spans.filter((span) => span.state === "person");
    expect(person.map((span) => [span.from, span.to])).toEqual([[iso(50), iso(80)]]);
    expect(person[0]?.causes[0]?.who).toBe("Avery Lee");
  });

  test("a child's review wait shows on its own bar and on the whole tree's", () => {
    const history = demo();
    const child = history.rows.find((row) => row.key === "DEMO-2");
    const review = (spans: typeof history.all.spans) =>
      spans.filter((span) => span.state === "review").map((span) => [span.from, span.to]);
    expect(review(child?.spans ?? [])).toEqual([[iso(21), iso(45)]]);
    expect(review(history.all.spans)).toEqual([[iso(21), iso(45)]]);
  });

  test("the longest waits list the ask, then the review, then the approval not merged yet, each with its subject and how it ended; a draft is not among them", () => {
    const history = demo();
    const waits = history.waits;
    expect(waits.map((item) => [item.state, item.ms / hour, item.ended])).toEqual([
      ["person", 30, "answered by Avery Lee"],
      ["review", 24, null],
      ["approved", 10, null],
    ]);
    expect(waits.map((item) => item.subject)).toEqual([
      "Which one?",
      "Change acme/app#7",
      "Change acme/app#7",
    ]);
    // The 39-hour draft shows on its row's lane.
    const lane = history.rows.find((row) => row.key === "DEMO-3")?.waits ?? [];
    expect(lane.filter((wait) => wait.state === "draft").map((wait) => wait.subject)).toEqual([
      "Change acme/app#8",
    ]);
  });

  test("each number of the summary is a fact with its records", () => {
    const facts = Object.fromEntries(demo().facts.map((fact) => [fact.id, fact]));
    expect([facts.open?.value, facts.open?.unit, facts.open?.exact]).toEqual([
      4.2,
      "days",
      100 * hour,
    ]);
    expect([facts.specVersions?.value, facts.specAfterApproval?.value]).toEqual([4, 2]);
    expect([facts.unmerged?.value, facts.unmerged?.refs.map((item) => item.label)]).toEqual([
      1,
      ["acme/app#8"],
    ]);
  });

  test("the summary splits no time by state; the spec count names when it was read", () => {
    const [first, second] = demo().summary;
    expect(first).toBe("Open 4.2 days.");
    expect(demo().summary.join(" ")).not.toMatch(/waiting|recorded/);
    expect(second).toContain(
      "The spec has 4 versions (read 5 Jan 04:00 UTC), 2 of them after its first approval"
    );
  });

  test("each row has a wait lane and a work lane at the same moments, so a wait hides no work", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-5",
        issue("DEMO-5", {
          asks: [
            {
              id: "a5",
              kind: "question",
              question: "Which one?",
              askedOf: null,
              openedAt: h(10),
              closedAt: h(20),
              end: "answered",
              endedBy: "avery.lee@example.test",
              ref: ref("ask-a5"),
            },
          ],
          work: [11, 15, 30].map((at) => ({ at: h(at), ref: ref(`event-${at}`) })),
        }),
      ],
    ]);
    const history = assembleHistory({
      root: "DEMO-5",
      issues,
      pulls: new Map(),
      now: h(100),
      workHours: 2,
    });
    const row = history.rows[0];
    const lane = (spans: typeof history.all.spans) =>
      spans.map((span) => [
        span.state,
        span.from,
        span.to,
        span.causes.map((cause) => `${cause.what}: ${cause.ref.label}`),
      ]);
    expect(lane(row?.spans ?? [])).toEqual([
      ["person", iso(10), iso(20), ["Question on DEMO-5: ask-a5"]],
    ]);
    expect(lane(row?.work ?? [])).toEqual([
      ["idle", iso(0), iso(11), ["Event after: event-11"]],
      ["work", iso(11), iso(13), ["First event: event-11", "Last event: event-11"]],
      ["idle", iso(13), iso(15), ["Event before: event-11", "Event after: event-15"]],
      ["work", iso(15), iso(17), ["First event: event-15", "Last event: event-15"]],
      ["idle", iso(17), iso(30), ["Event before: event-15", "Event after: event-30"]],
      ["work", iso(30), iso(32), ["First event: event-30", "Last event: event-30"]],
      ["idle", iso(32), iso(100), ["Event before: event-30"]],
    ]);
    expect(lane(history.all.work)).toEqual(lane(row?.work ?? []));
  });

  test("a work span names the first and the last event that mark it", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-6",
        issue("DEMO-6", {
          work: [3, 1, 2].map((at) => ({ at: h(at), ref: ref(`event-${at}`) })),
        }),
      ],
    ]);
    const history = assembleHistory({
      root: "DEMO-6",
      issues,
      pulls: new Map(),
      now: h(10),
      workHours: 2,
    });
    const work = history.rows[0]?.work.find((span) => span.state === "work");
    expect([work?.from, work?.to]).toEqual([iso(1), iso(5)]);
    expect(work?.causes.map((cause) => cause.ref.label)).toEqual(["event-1", "event-3"]);
  });

  test("a work span that starts when the issue reopens names the event from before the reopening", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-6",
        issue("DEMO-6", {
          closes: [
            { at: h(5), closed: true },
            { at: h(6), closed: false },
          ],
          work: [{ at: h(4.5), ref: ref("event-4.5") }],
        }),
      ],
    ]);
    const history = assembleHistory({
      root: "DEMO-6",
      issues,
      pulls: new Map(),
      now: h(10),
      workHours: 2,
    });
    const work = history.rows[0]?.work.filter((span) => span.state === "work");
    expect(
      work?.map((span) => [span.from, span.to, span.causes.map((cause) => cause.ref.label)])
    ).toEqual([
      [iso(4.5), iso(5), ["event-4.5", "event-4.5"]],
      [iso(6), iso(6.5), ["event-4.5", "event-4.5"]],
    ]);
  });

  test("a wait on a person names the person the ask names, else the assignee at that time", () => {
    const ask = (id: string, at: number, askedOf: string | null) => ({
      id,
      kind: "question",
      question: `Question ${id}?`,
      askedOf,
      openedAt: h(at),
      closedAt: h(at + 1),
      end: "answered" as const,
      endedBy: askedOf ?? "avery.lee@example.test",
      ref: ref(`ask-${id}`),
    });
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-4",
        issue("DEMO-4", {
          assignee: "kim.park@example.test",
          assignees: [
            { at: h(0), who: "avery.lee@example.test" },
            { at: h(50), who: "kim.park@example.test" },
          ],
          asks: [ask("a", 10, null), ask("b", 60, null), ask("c", 70, "sam.lee@example.test")],
        }),
      ],
    ]);
    const history = assembleHistory({
      root: "DEMO-4",
      issues,
      pulls: new Map(),
      now: h(100),
      workHours: 2,
    });
    expect(history.rows[0]?.spans.map((span) => [span.from, span.causes[0]?.who])).toEqual([
      [iso(10), "Avery Lee"],
      [iso(60), "Kim Park"],
      [iso(70), "Sam Lee"],
    ]);
  });

  const ask = (
    id: string,
    from: number,
    to: number | null,
    end: "answered" | "proxy" | "agent" | "closed" | "withdrawn" = "answered",
    endedBy = "avery.lee@example.test"
  ) => ({
    id,
    kind: "question",
    question: `Question ${id}?`,
    askedOf: null,
    openedAt: h(from),
    closedAt: to === null ? null : h(to),
    end: to === null ? null : end,
    endedBy: to === null ? null : endedBy,
    ref: ref(`ask-${id}`),
  });

  test("the asks in four groups: answered by the person, by an agent for the person, closed by a person without an answer, withdrawn by an agent; and the longest wait for an answer of those not withdrawn", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-7",
        issue("DEMO-7", {
          children: ["DEMO-8"],
          asks: [
            ask("a", 1, 1 + 1 / 6),
            ask("b", 5, 5.5, "proxy"),
            ask("d", 20, 20 + 1 / 60, "withdrawn", "s-1"),
            ask("h", 60, 61, "closed"),
            ask("w", 2, 80, "withdrawn", "s-1"),
          ],
        }),
      ],
      [
        "DEMO-8",
        issue("DEMO-8", {
          parent: "DEMO-7",
          createdAt: h(2),
          asks: [
            ask("c", 10, 15),
            ask("e", 90, null),
            ask("f", 30, 31, "answered", "kim@example.test"),
            {
              ...ask("g", 40, 41, "answered", "sam.lee@example.test"),
              askedOf: "sam.lee@example.test",
            },
          ],
        }),
      ],
    ]);
    const history = assembleHistory({
      root: "DEMO-7",
      issues,
      pulls: new Map(),
      now: h(100),
      workHours: 2,
    });
    const facts = Object.fromEntries(history.facts.map((fact) => [fact.id, fact]));
    const count = (id: string) => [facts[id]?.value, facts[id]?.refs.map((item) => item.label)];
    expect(count("asks")).toEqual([
      8,
      ["ask-a", "ask-b", "ask-d", "ask-h", "ask-w", "ask-c", "ask-e", "ask-f"],
    ]);
    expect(count("asksAnswered")).toEqual([2, ["ask-a", "ask-c"]]);
    expect(count("asksProxy")).toEqual([1, ["ask-b"]]);
    expect(count("asksOther")).toEqual([1, ["ask-f"]]);
    expect(count("asksClosed")).toEqual([1, ["ask-h"]]);
    expect(count("asksWithdrawn")).toEqual([2, ["ask-d", "ask-w"]]);
    expect(count("asksOpen")).toEqual([1, ["ask-e"]]);
    expect(count("asksNotAnswered")).toEqual([4, ["ask-d", "ask-h", "ask-w", "ask-e"]]);
    expect(count("asksElsewhere")).toEqual([1, ["ask-g"]]);
    expect([
      facts.asksRoot?.value,
      facts.asksRootAnswered?.value,
      facts.asksRootProxy?.value,
      facts.asksRootClosed?.value,
      facts.asksRootWithdrawn?.value,
      facts.asksRootNotAnswered?.value,
    ]).toEqual([5, 1, 1, 1, 2, 3]);
    // The withdrawn ask w was open 78 hours, but it did not wait for an answer.
    expect([facts.askLongest?.value, facts.askLongest?.unit, facts.askLongest?.refs]).toEqual([
      10,
      "hours",
      [ref("ask-e")],
    ]);
    // A closed ask is not called declined: the records say only that a person closed it.
    expect([facts.asksClosed?.text, facts.asksRootClosed?.text, facts.askLongest?.text]).toEqual([
      "closed by a person without an answer",
      "closed by a person without an answer on DEMO-7 itself",
      "the longest wait for an answer, of those not withdrawn by an agent",
    ]);
    expect(history.summary.at(-1)).toBe(
      "8 questions and approval requests went to the owner, Avery Lee: Avery Lee answered 2, an agent answered 1 for Avery Lee, another person answered 1, Avery Lee closed 1 without an answer, agents withdrew 2 and 1 still waits; 1 more went to Sam Lee; the longest of those not withdrawn by an agent has waited 10 hours and still waits."
    );
    // A withdrawn ask is not among the longest waits; the others say how they ended.
    expect(history.waits.map((item) => [item.subject, item.ended])).toEqual([
      ["Question e?", null],
      ["Question c?", "answered by Avery Lee"],
      ["Question h?", "closed by Avery Lee without an answer"],
      ["Question f?", "answered by Kim"],
      ["Question g?", "answered by Sam Lee"],
      ["Question b?", "answered by an agent for Avery Lee"],
      ["Question a?", "answered by Avery Lee"],
    ]);
    const closed = [history.all, ...history.rows]
      .flatMap((row) => row.spans.flatMap((span) => span.causes))
      .filter((cause) => cause.subject === "Question h?");
    expect(closed.length).toBeGreaterThan(0);
    expect(new Set(closed.map((cause) => cause.ended))).toEqual(
      new Set(["closed by Avery Lee without an answer"])
    );
  });

  test("an ask an agent session answered on its own says so, apart from one an agent answered for the person", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-7",
        issue("DEMO-7", { asks: [ask("a", 1, 2, "proxy"), ask("b", 3, 5, "agent", "s-1")] }),
      ],
    ]);
    const history = assembleHistory({
      root: "DEMO-7",
      issues,
      pulls: new Map(),
      now: h(10),
      workHours: 2,
    });
    const facts = Object.fromEntries(history.facts.map((fact) => [fact.id, fact]));
    expect([facts.asksProxy?.value, facts.asksAgent?.value, facts.asksNotAnswered?.value]).toEqual([
      1, 1, 0,
    ]);
    expect(facts.asksAgent?.text).toBe("answered by an agent session on its own");
    expect(history.summary.at(-1)).toContain(
      ": an agent answered 1 for Avery Lee and agent sessions answered 1;"
    );
    expect(history.waits.map((item) => [item.subject, item.ended])).toEqual([
      ["Question b?", "answered by an agent session"],
      ["Question a?", "answered by an agent for Avery Lee"],
    ]);
  });

  test("the longest wait for an answer names the person it went to when that is not the main one, and how it ended", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-7",
        issue("DEMO-7", {
          asks: [
            ask("a", 1, 2),
            { ...ask("s", 0, 50, "answered"), askedOf: "sam.lee@example.test" },
          ],
        }),
      ],
    ]);
    const history = assembleHistory({
      root: "DEMO-7",
      issues,
      pulls: new Map(),
      now: h(100),
      workHours: 2,
    });
    expect(history.summary.at(-1)).toBe(
      "1 question or approval request went to the owner, Avery Lee: Avery Lee answered 1; 1 more went to Sam Lee; the longest of those not withdrawn by an agent, to Sam Lee, waited 2 days until it was answered by Avery Lee."
    );
  });

  test("a child whose event log was not read shows as not known for its life, and the rest renders", () => {
    const issues = new Map<string, IssueRecord>([
      ["DEMO-1", issue("DEMO-1", { children: ["DEMO-2"] })],
      [
        "DEMO-2",
        issue("DEMO-2", {
          parent: "DEMO-1",
          createdAt: h(40),
          unread: "Dispatch did not return its event log: timeout",
        }),
      ],
    ]);
    const history = assembleHistory({
      root: "DEMO-1",
      issues,
      pulls: new Map(),
      now: h(100),
      workHours: 2,
    });
    const child = history.rows.find((row) => row.key === "DEMO-2");
    expect(
      child?.spans.map((span) => [span.state, span.from, span.to, span.causes[0]?.reason])
    ).toEqual([["unknown", iso(40), iso(100), "Dispatch did not return its event log: timeout"]]);
    expect(history.all.spans.map((span) => [span.state, span.from, span.to])).toEqual([
      ["unknown", iso(40), iso(100)],
    ]);
    expect(history.unknowns.find((item) => item.what === "Issue DEMO-2")?.reason).toBe(
      "Dispatch did not return its event log: timeout; its 2.5 days open show as not known."
    );
  });

  test("the causes and milestones read with the records pass through, and their numbers are facts", () => {
    const link = (label: string) => ({ label, href: `https://dispatch.example.test/${label}` });
    const period = (cause: string, from: number, to: number) => ({
      cause,
      title: `Title of ${cause}`,
      from: iso(from),
      to: iso(to),
      hours: to - from,
      text: `What happened in ${cause}.`,
      refs: [link(`ref-${cause}-${from}`)],
    });
    const causes = {
      asOf: iso(100),
      source: link("history-file"),
      lead: "It took long because of two things.",
      sentence: "2.5 days past the first date given for the whole issue: ...",
      firstDue: iso(40),
      firstDueBasis: "Given by the owner.",
      firstDueRef: link("first-date"),
      overdueHours: 60,
      periods: [period("merge", 40, 70), period("release", 70, 80), period("merge", 80, 100)],
    };
    const history = assembleHistory({
      root: "DEMO-1",
      issues: new Map([["DEMO-1", issue("DEMO-1")]]),
      pulls: new Map(),
      now: h(100),
      workHours: 2,
      causes,
      milestones: null,
    });
    expect(history.causes).toEqual(causes);
    const facts = Object.fromEntries(history.facts.map((fact) => [fact.id, fact]));
    expect([
      facts.overdue?.value,
      facts.overdue?.exact,
      facts.overdue?.refs.map((item) => item.label),
    ]).toEqual([2.5, 60 * hour, ["first-date", "history-file"]]);
    expect([
      facts["cause:merge"]?.value,
      facts["cause:merge"]?.exact,
      facts["cause:merge"]?.refs.length,
    ]).toEqual([2.1, 50 * hour, 2]);
    expect(facts["cause:release"]?.exact).toBe(10 * hour);
  });

  test("each agent session's writes show on one row: the issue it claimed first; one that claimed none shows on the issue's own row, not attributed; each row shows every claim on its issue", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-1",
        issue("DEMO-1", {
          children: ["DEMO-2"],
          sessions: [
            { id: "s-1", times: [h(1), h(2)] },
            { id: "s-2", times: [h(10)] },
            { id: "s-3", times: [h(30)] },
            { id: "s-4", times: [h(40), h(41), h(42)] },
          ],
          claims: [{ session: "s-3", from: h(30), to: null, ref: ref("DEMO-1") }],
        }),
      ],
      [
        "DEMO-2",
        issue("DEMO-2", {
          parent: "DEMO-1",
          createdAt: h(20),
          // s-1 wrote here most, but no claim ties it to this issue.
          sessions: [
            { id: "s-1", times: [h(20), h(21), h(22)] },
            { id: "s-3", times: [h(31), h(32)] },
            { id: "s-4", times: [h(50)] },
          ],
          // s-3 claimed DEMO-1 first: its claim shows here, its writes on DEMO-1.
          claims: [
            { session: "s-3", from: h(35), to: h(38), ref: ref("DEMO-2") },
            { session: "s-4", from: h(50), to: null, ref: ref("DEMO-2") },
          ],
        }),
      ],
    ]);
    const history = assembleHistory({
      root: "DEMO-1",
      issues,
      pulls: new Map(),
      now: h(100),
      workHours: 2,
    });
    const presence = (spans: { from: string; to: string; sessions: string[] }[]) =>
      spans.map((span) => [
        (Date.parse(span.from) - t0) / hour,
        (Date.parse(span.to) - t0) / hour,
        span.sessions,
      ]);
    const row = (key: string) => history.rows.find((item) => item.key === key);
    expect(presence(row("DEMO-1")?.presence ?? [])).toEqual([
      [1, 4, ["s-1"]],
      [10, 12, ["s-2"]],
      [20, 24, ["s-1"]],
      [30, 34, ["s-3"]],
    ]);
    expect(row("DEMO-1")?.unattributed).toEqual(["s-1", "s-2"]);
    expect(presence(row("DEMO-2")?.presence ?? [])).toEqual([
      [40, 44, ["s-4"]],
      [50, 52, ["s-4"]],
    ]);
    expect(row("DEMO-2")?.unattributed).toEqual([]);
    expect(presence(history.all.presence)).toEqual([
      [1, 4, ["s-1"]],
      [10, 12, ["s-2"]],
      [20, 24, ["s-1"]],
      [30, 34, ["s-3"]],
      [40, 44, ["s-4"]],
      [50, 52, ["s-4"]],
    ]);
    expect(row("DEMO-1")?.claims.map((claim) => [claim.session, claim.to])).toEqual([
      ["s-3", null],
    ]);
    expect(row("DEMO-2")?.claims.map((claim) => [claim.session, claim.to])).toEqual([
      ["s-3", new Date(h(38)).toISOString()],
      ["s-4", null],
    ]);
    const facts = Object.fromEntries(history.facts.map((fact) => [fact.id, fact]));
    expect([facts.sessions?.value, facts.sessionsUnattributed?.value]).toEqual([4, 2]);
    expect(facts.sessionsUnattributed?.text).toBe(
      "agent sessions that claimed none of these issues: they show on DEMO-1 as not attributed to an issue"
    );
    // They are drawn, so Not shown does not list them.
    expect(history.unknowns.map((item) => item.what)).not.toContain(
      "Agent sessions without a claim"
    );
  });

  test("the planted unknowns read as not known with their reasons, never as empty: an unreadable pull request, more pushes than read, an issue with no events and an ask with no recipient", () => {
    const unreadable = "acme/app#1";
    const long = "acme/app#2";
    const noEvents = "Dispatch returned no events for it, not even its creation";
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-1",
        issue("DEMO-1", {
          children: ["DEMO-2", "DEMO-3"],
          pulls: [
            { id: unreadable, linkedAt: h(5), links: [{ from: h(5), to: null }] },
            { id: long, linkedAt: h(5), links: [{ from: h(5), to: null }] },
          ],
        }),
      ],
      ["DEMO-2", issue("DEMO-2", { parent: "DEMO-1", createdAt: h(10), unread: noEvents })],
      [
        "DEMO-3",
        issue("DEMO-3", {
          parent: "DEMO-1",
          createdAt: h(10),
          assignee: null,
          asks: [ask("n", 20, null)],
        }),
      ],
    ]);
    const pulls = new Map<string, PullRecord>([
      [unreadable, parsePull(unreadable, null, "API rate limit exceeded")],
      [
        long,
        pull(long, {
          createdAt: iso(5),
          commits: {
            totalCount: 150,
            nodes: [{ commit: { oid: "z9", committedDate: iso(30), checkSuites: { nodes: [] } } }],
          },
        }),
      ],
    ]);
    const history = assembleHistory({ root: "DEMO-1", issues, pulls, now: h(100), workHours: 2 });
    const row = (key: string) => history.rows.find((item) => item.key === key);
    const unknown = (key: string) =>
      (row(key)?.waits ?? [])
        .filter((wait) => wait.state === "unknown")
        .map((wait) => [wait.what, wait.reason]);
    expect(unknown("DEMO-1")).toEqual([
      [
        `Pull request ${unreadable}`,
        "GitHub did not return this pull request: API rate limit exceeded",
      ],
      [`CI of ${long}`, "GitHub returned the last 1 of 150 pushes; CI before them is not read."],
    ]);
    expect(unknown("DEMO-2")).toEqual([["Records of DEMO-2", noEvents]]);
    expect(row("DEMO-2")?.spans.map((span) => [span.state, span.from, span.to])).toEqual([
      ["unknown", iso(10), iso(100)],
    ]);
    expect(history.unknowns.find((item) => item.what === "Issue DEMO-2")?.reason).toStartWith(
      noEvents
    );
    const asked = row("DEMO-3")?.waits.find((wait) => wait.state === "person");
    expect(asked?.who).toBe("nobody the records name");
  });

  test("the summary counts pull requests closed without merge out of all linked when read", () => {
    expect(demo().summary.join(" ")).toContain(
      "1 of the 2 pull requests linked when read closed without merge"
    );
  });

  test("a link GitHub says is not a pull request is not counted as one, and Not shown says so", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-1",
        issue("DEMO-1", {
          pulls: [
            { id: "acme/app#7", linkedAt: h(1), links: [{ from: h(1), to: null }] },
            { id: "acme/wiki#3", linkedAt: h(1), links: [{ from: h(1), to: null }] },
          ],
        }),
      ],
    ]);
    const pulls = new Map<string, PullRecord>([
      ["acme/app#7", pull("acme/app#7", { state: "CLOSED", closedAt: iso(9) })],
      [
        "acme/wiki#3",
        parsePull("acme/wiki#3", null, "Pull requests are disabled for this repository."),
      ],
    ]);
    const history = assembleHistory({ root: "DEMO-1", issues, pulls, now: h(100), workHours: 2 });
    const fact = history.facts.find((item) => item.id === "pulls");
    expect([fact?.value, fact?.refs.map((item) => item.label)]).toEqual([1, ["acme/app#7"]]);
    expect(fact?.text).toBe(
      "pull requests linked to it or the issues under it when read, 5 Jan 04:00 UTC"
    );
    expect(history.summary.join(" ")).toContain(
      "1 of the 1 pull request linked when read closed without merge"
    );
    expect(history.unknowns.map((item) => item.what)).toContain("Pull request acme/wiki#3");
  });

  test("an issue counts under the tree from when it joined: created under it, or put under it later, and not before its parent joined", () => {
    const approved = {
      doc: "spec" as const,
      version: 1,
      at: h(12),
      by: "avery.lee@example.test",
      outcome: "approved" as const,
      ref: ref("approval"),
    };
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-1",
        issue("DEMO-1", {
          children: ["DEMO-2", "DEMO-3", "DEMO-5", "DEMO-6"],
          childJoins: [
            { key: "DEMO-3", at: h(20) },
            { key: "DEMO-6", at: h(30) },
          ],
          versions: [version("spec", 1, 0)],
          approvals: [approved],
        }),
      ],
      ["DEMO-2", issue("DEMO-2", { parent: "DEMO-1", createdAt: h(5) })],
      ["DEMO-3", issue("DEMO-3", { parent: "DEMO-1", createdAt: h(1), children: ["DEMO-4"] })],
      ["DEMO-4", issue("DEMO-4", { parent: "DEMO-3", createdAt: h(3) })],
      [
        "DEMO-5",
        issue("DEMO-5", {
          parent: "DEMO-1",
          createdAt: h(2),
          closes: [{ at: h(4), closed: true }],
          status: "done",
        }),
      ],
      [
        "DEMO-6",
        issue("DEMO-6", {
          parent: "DEMO-1",
          createdAt: h(1),
          closes: [{ at: h(6), closed: true }],
          status: "done",
        }),
      ],
    ]);
    const history = assembleHistory({
      root: "DEMO-1",
      issues,
      pulls: new Map(),
      now: h(100),
      workHours: 2,
    });
    const fact = history.facts.find((item) => item.id === "issuesAtApproval");
    expect([fact?.value, fact?.refs.map((item) => item.label).sort()]).toEqual([
      2,
      ["DEMO-2", "DEMO-5"],
    ]);
    expect(history.summary.join(" ")).toContain("the issues under it grew from 2 to 5");
    expect(history.scope.issues).toEqual([
      { at: iso(2), added: 1, done: 0 },
      { at: iso(4), added: 1, done: 1 },
      { at: iso(5), added: 2, done: 1 },
      { at: iso(20), added: 4, done: 1 },
      { at: iso(30), added: 5, done: 2 },
    ]);
  });

  test("a link GitHub says is not a pull request paints no time, and is listed as not read", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-5",
        issue("DEMO-5", {
          pulls: [
            { id: "acme/docs#3", linkedAt: h(10), links: [{ from: h(10), to: null }] },
            { id: "acme/app#4", linkedAt: h(10), links: [{ from: h(10), to: null }] },
          ],
        }),
      ],
    ]);
    const pulls = new Map<string, PullRecord>([
      [
        "acme/docs#3",
        parsePull("acme/docs#3", null, "Pull requests are disabled for this repository."),
      ],
      ["acme/app#4", parsePull("acme/app#4", null, "API rate limit exceeded")],
    ]);
    const history = assembleHistory({ root: "DEMO-5", issues, pulls, now: h(100), workHours: 2 });
    const unknown = history.all.spans.filter((span) => span.state === "unknown");
    expect(unknown.flatMap((span) => span.causes.map((cause) => cause.ref.label))).toEqual([
      "acme/app#4",
    ]);
    expect(history.unknowns.map((item) => item.what)).toEqual(
      expect.arrayContaining(["Pull request acme/docs#3", "Pull request acme/app#4"])
    );
    expect(
      history.unknowns.find((item) => item.what === "Pull request acme/docs#3")?.reason
    ).toContain("disabled");
  });

  test("marks show versions, the approval, the merge and the close without merge", () => {
    const history = demo();
    const kinds = (key: string) =>
      history.rows.find((row) => row.key === key)?.marks.map((mark) => mark.kind);
    expect(kinds("DEMO-1")).toEqual(["spec", "spec", "approved", "spec", "spec"]);
    expect(kinds("DEMO-2")).toEqual(["merged"]);
    expect(kinds("DEMO-3")).toEqual(["unmerged"]);
  });

  test("the scope counts issues added and done over time", () => {
    expect(demo().scope.issues).toEqual([
      { at: iso(20), added: 1, done: 0 },
      { at: iso(30), added: 2, done: 0 },
      { at: iso(60), added: 2, done: 1 },
    ]);
  });

  test("spec versions after the first approval are marked so", () => {
    expect(demo().scope.spec.map((item) => [item.number, item.afterApproval])).toEqual([
      [1, false],
      [2, false],
      [3, true],
      [4, true],
    ]);
  });

  test("agent working hours are unknown with the reason, never zero", () => {
    expect(demo().unknowns.map((item) => item.what)).toContain("Agent working hours");
  });
});

describe("duration", () => {
  test("two days or more read in whole days, less in whole hours", () => {
    expect(duration(47 * 24 * hour + 5 * hour)).toEqual({
      value: 47,
      unit: "days",
      text: "47 days",
    });
    expect(duration(30 * hour)).toEqual({ value: 30, unit: "hours", text: "30 hours" });
    expect(duration(1 * hour)).toEqual({ value: 1, unit: "hours", text: "1 hour" });
  });
});

describe("personName", () => {
  test("a person's address reads as their name", () => {
    expect(personName("avery.lee@example.test")).toBe("Avery Lee");
    expect(personName(null)).toBe(null);
  });
});

describe("assembleHistory: pull requests read and not read", () => {
  test("a pull request that stood still while another's waits hid it is the longest standstill, and pushes GitHub left out are named", () => {
    const review = (at: number, state: string) => ({
      __typename: "PullRequestReview",
      submittedAt: iso(at),
      state,
      author: { __typename: "User", login: "avery" },
    });
    const push = (oid: string, at: number) => ({
      commit: { oid, committedDate: iso(at), checkSuites: { nodes: [] } },
    });
    const events = (nodes: unknown[]) => ({ pageInfo: { hasNextPage: false }, nodes });
    const linked = (id: string) => ({ id, linkedAt: h(0), links: [{ from: h(0), to: null }] });
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-9",
        issue("DEMO-9", { pulls: ["acme/app#5", "acme/app#6", "acme/app#7"].map(linked) }),
      ],
    ]);
    const pulls = new Map<string, PullRecord>([
      // Reviewed every 5 hours, so the tree waits on review all the time.
      [
        "acme/app#5",
        pull("acme/app#5", {
          author: { login: "sam" },
          commits: { totalCount: 1, nodes: [push("a1", 1)] },
          timelineItems: events(
            Array.from({ length: 19 }, (_, i) => review(5 * (i + 1), "COMMENTED"))
          ),
        }),
      ],
      // Approved at 20 h; nothing until a push at 60 h: 40 hours still, hidden under #5's reviews.
      [
        "acme/app#6",
        pull("acme/app#6", {
          author: { login: "sam" },
          commits: { totalCount: 2, nodes: [push("b1", 2), push("b2", 60)] },
          timelineItems: events([review(20, "APPROVED"), review(62, "APPROVED")]),
        }),
      ],
      // GitHub left out its earlier commits and no runs of its branch were read.
      [
        "acme/app#7",
        pull("acme/app#7", {
          author: { login: "sam" },
          commits: { totalCount: 300, nodes: [push("c1", 80)] },
          timelineItems: events([review(81, "COMMENTED")]),
        }),
      ],
    ]);
    const history = assembleHistory({ root: "DEMO-9", issues, pulls, now: h(100), workHours: 2 });
    const fact = history.facts.find((item) => item.id === "standstill");
    expect(fact && [fact.value, fact.unit, fact.exact, fact.refs.map((r) => r.label)]).toEqual([
      40,
      "hours",
      40 * hour,
      ["acme/app#6"],
    ]);
    expect(history.summary).toContain(
      `The longest a pull request of it stood still while open, with no push and no review: 40 hours, acme/app#6, from ${readTime(h(20))} to ${readTime(h(60))}, after an approval.`
    );
    expect(history.unknowns).toContainEqual({
      what: `Pushes of acme/app#7 before ${readTime(h(80))}`,
      reason:
        "GitHub lists only 1 of its 300 commits, and the Actions runs of its branch were not read; a time it stood still before then is not known.",
    });
  });

  test("a pull request's waits count from when the issue named it, and one GitHub did not return counts apart, never as 0", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-9",
        issue("DEMO-9", {
          pulls: [
            { id: "acme/app#5", linkedAt: h(30), links: [{ from: h(30), to: null }] },
            { id: "acme/app#6", linkedAt: h(10), links: [{ from: h(10), to: null }] },
          ],
        }),
      ],
    ]);
    const pulls = new Map<string, PullRecord>([
      ["acme/app#5", pull("acme/app#5", {})],
      ["acme/app#6", parsePull("acme/app#6", null, "API rate limit exceeded")],
    ]);
    const history = assembleHistory({ root: "DEMO-9", issues, pulls, now: h(100), workHours: 2 });
    const waits = history.rows
      .flatMap((row) => row.waits)
      .filter((w) => w.ref.label === "acme/app#5");
    expect(waits.length).toBeGreaterThan(0);
    expect(Math.min(...waits.map((w) => Date.parse(w.from)))).toBe(h(30));
    const facts = Object.fromEntries(history.facts.map((fact) => [fact.id, fact]));
    expect([facts.unmerged?.text, facts.unmerged?.value, facts.pullsUnread?.value]).toEqual([
      "pull requests closed without merge, of the 1 read",
      0,
      1,
    ]);
    expect(
      history.summary.some((line) =>
        line.includes(
          "0 of the 1 linked pull request read closed without merge, and 1 could not be read"
        )
      )
    ).toBe(true);
  });

  test("a link that names no pull request GitHub can be asked for counts as linked and not read, with the issue as its record", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-9",
        issue("DEMO-9", {
          pulls: [
            { id: "acme/app#5", linkedAt: h(30), links: [{ from: h(30), to: null }] },
            // The read did not ask GitHub for it, so it has no pull request record.
            { id: "acme/my app#7", linkedAt: h(40), links: [{ from: h(40), to: null }] },
          ],
        }),
      ],
    ]);
    const pulls = new Map<string, PullRecord>([["acme/app#5", pull("acme/app#5", {})]]);
    const notRead = {
      what: "Pull request acme/my app#7",
      reason: "Not read: the link does not name a pull request GitHub can be asked for.",
    };
    const history = assembleHistory({
      root: "DEMO-9",
      issues,
      pulls,
      now: h(100),
      workHours: 2,
      unknowns: [notRead],
    });
    const facts = Object.fromEntries(history.facts.map((fact) => [fact.id, fact]));
    const onIssue = {
      label: "acme/my app#7",
      href: (issues.get("DEMO-9") as IssueRecord).ref.href,
    };
    expect([facts.pulls?.value, facts.pullsUnread?.value]).toEqual([2, 1]);
    expect(facts.pulls?.refs).toContainEqual(onIssue);
    expect(facts.pullsUnread?.refs).toEqual([onIssue]);
    expect(facts.unmerged?.text).toBe("pull requests closed without merge, of the 1 read");
    expect(history.summary.join(" ")).toContain(
      "0 of the 1 linked pull request read closed without merge, and 1 could not be read."
    );
    // The read's own words name it once under Not shown; the page adds no second reason.
    expect(history.unknowns.filter((item) => item.what.includes("acme/my app#7"))).toEqual([
      notRead,
    ]);
  });

  test("a pull request whose link time the records do not show adds no waits there and is named among the unknowns", () => {
    const issues = new Map<string, IssueRecord>([
      [
        "DEMO-9",
        issue("DEMO-9", {
          children: ["DEMO-10"],
          pulls: [
            { id: "acme/app#5", linkedAt: null, links: [] },
            { id: "acme/app#6", linkedAt: h(10), links: [{ from: h(10), to: null }] },
            // GitHub did not return it: it is named once, for that.
            { id: "acme/app#8", linkedAt: null, links: [] },
          ],
        }),
      ],
      [
        "DEMO-10",
        issue("DEMO-10", {
          parent: "DEMO-9",
          // Its event log was not read: its open time is unknown already, and no link time shows.
          unread: "Dispatch did not return its event log",
          pulls: [{ id: "acme/app#7", linkedAt: null, links: [] }],
        }),
      ],
    ]);
    const pulls = new Map<string, PullRecord>([
      ...["acme/app#5", "acme/app#6", "acme/app#7"].map((id): [string, PullRecord] => [
        id,
        pull(id, {}),
      ]),
      ["acme/app#8", parsePull("acme/app#8", null, "API rate limit exceeded")],
    ]);
    const history = assembleHistory({ root: "DEMO-9", issues, pulls, now: h(100), workHours: 2 });
    const waited = new Set(history.rows.flatMap((row) => row.waits).map((w) => w.ref.label));
    expect(["acme/app#5", "acme/app#6", "acme/app#7"].map((id) => waited.has(id))).toEqual([
      false,
      true,
      false,
    ]);
    expect(history.unknowns.filter((item) => item.what.startsWith("Pull request"))).toEqual([
      {
        what: "Pull request acme/app#5 on DEMO-9",
        reason:
          "The issue's records do not show when it named this pull request, so its waits there are not counted.",
      },
      {
        what: "Pull request acme/app#8",
        reason: "GitHub did not return it (API rate limit exceeded); its time shows as not known.",
      },
    ]);
  });

  test("with no linked pull request read, the summary gives GitHub's reason and no count of those closed without merge", () => {
    const history = (ids: string[], errors: string[]) =>
      assembleHistory({
        root: "DEMO-9",
        issues: new Map([
          [
            "DEMO-9",
            issue("DEMO-9", {
              pulls: ids.map((id) => ({ id, linkedAt: h(10), links: [{ from: h(10), to: null }] })),
            }),
          ],
        ]),
        pulls: new Map(
          ids.map((id, index): [string, PullRecord] => [
            id,
            parsePull(id, null, errors[index] as string),
          ])
        ),
        now: h(100),
        workHours: 2,
      });
    const one = history(["acme/app#6"], ["API rate limit exceeded"]);
    expect(one.summary).toContain(
      "The one linked pull request could not be read (GitHub: API rate limit exceeded), so whether it closed without merge is not known."
    );
    const three = history(
      ["acme/app#6", "acme/app#7", "acme/app#8"],
      ["API rate limit exceeded", "HTTP 502", "HTTP 504"]
    );
    expect(three.summary).toContain(
      "None of the 3 linked pull requests could be read (GitHub: API rate limit exceeded; HTTP 502; 1 more under Not shown), so whether any closed without merge is not known."
    );
    for (const { summary } of [one, three])
      expect(summary.join(" ")).not.toMatch(/\b0 of the\b|of the 0\b/);
  });

  test("from Dispatch's own records: a pull request linked by a later update of the issue's links waits only from that update", () => {
    const linkOf = (number: number) => ({
      url: `https://github.com/acme/app/pull/${number}`,
      kind: "url",
      title: `Change ${number}`,
    });
    const raw: RawIssue = {
      key: "DEMO-9",
      title: "Title of DEMO-9",
      status: "in_progress",
      parent: null,
      assignee: "avery.lee@example.test",
      created_at: iso(0),
      closed_at: null,
      primary_artifact_id: null,
      plan_artifact_id: null,
      // The issue as read now names both; only its records say when it named each one.
      external_links: [linkOf(3), linkOf(8)].map(({ url, kind }) => ({ url, kind })),
      pull_request: null,
      children: [],
      artifacts: [],
    };
    const person = { kind: "user", id: "avery.lee@example.test" };
    // As Dispatch sends them: each record of the links holds every link, with its fields.
    const events = [
      {
        seq: 1,
        type: "issue.created",
        created_at: iso(0),
        actor: person,
        payload: { status: "in_progress", closed_at: null, external_links: [linkOf(3)] },
      },
      {
        seq: 2,
        type: "issue.updated",
        created_at: iso(2),
        actor: person,
        payload: { changed: ["title"], status: "in_progress", closed_at: null },
      },
      {
        seq: 3,
        type: "issue.updated",
        created_at: iso(5),
        actor: person,
        payload: {
          changed: ["external_links"],
          status: "in_progress",
          closed_at: null,
          external_links: [linkOf(3), linkOf(8)],
        },
      },
    ].map(trimEvent);
    const record = issueRecord(raw, events, "https://dispatch.example.test");
    // Both pull requests are ready from hour 1 and nobody reviews them.
    const ready = (id: string) => pull(id, { createdAt: iso(1) });
    const history = assembleHistory({
      root: "DEMO-9",
      issues: new Map([["DEMO-9", record]]),
      pulls: new Map([
        ["acme/app#3", ready("acme/app#3")],
        ["acme/app#8", ready("acme/app#8")],
      ]),
      now: h(10),
      workHours: 2,
    });
    const reviews = (id: string) =>
      (history.rows[0]?.waits ?? [])
        .filter((item) => item.ref.label === id && item.state === "review")
        .map((item) => [item.from, item.to]);
    expect(reviews("acme/app#3")).toEqual([[iso(1), null]]);
    expect(reviews("acme/app#8")).toEqual([[iso(5), null]]);
  });

  test("from Dispatch's own records: a pull request moved to another issue while open waits here only while the issue named it", () => {
    const raw: RawIssue = {
      key: "DEMO-9",
      title: "Title of DEMO-9",
      status: "in_progress",
      parent: null,
      assignee: "avery.lee@example.test",
      created_at: iso(0),
      closed_at: null,
      primary_artifact_id: null,
      plan_artifact_id: null,
      external_links: [],
      pull_request: { repo: "acme/app", number: 4 },
      children: [],
      artifacts: [],
    };
    const system = { kind: "system", id: "dispatch" };
    const moved = (seq: number, at: number, from: string | null, to: string | null) => ({
      seq,
      type: "issue.pull_request_attribution_changed",
      created_at: iso(at),
      actor: system,
      payload: { from, to, repo: "acme/app", number: 4 },
    });
    // Attributed here at hour 1, moved to DEMO-10 at hour 3, back here at hour 6.
    const events = [
      moved(1, 1, null, "DEMO-9"),
      moved(2, 3, "DEMO-9", "DEMO-10"),
      moved(3, 6, "DEMO-10", "DEMO-9"),
    ].map(trimEvent);
    const record = issueRecord(raw, events, "https://dispatch.example.test");
    // Ready from hour 0, and nobody reviews it.
    const history = assembleHistory({
      root: "DEMO-9",
      issues: new Map([["DEMO-9", record]]),
      pulls: new Map([["acme/app#4", pull("acme/app#4", { createdAt: iso(0) })]]),
      now: h(10),
      workHours: 2,
    });
    expect(
      (history.rows[0]?.waits ?? [])
        .filter((item) => item.ref.label === "acme/app#4" && item.state === "review")
        .map((item) => [item.from, item.to, item.ended ?? null])
    ).toEqual([
      [iso(1), iso(3), "the pull request moved to another issue"],
      [iso(6), null, null],
    ]);
  });
});
