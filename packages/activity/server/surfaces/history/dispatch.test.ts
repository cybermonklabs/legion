import { describe, expect, test } from "bun:test";
import { issueRecord, type RawEvent, type RawIssue } from "./dispatch";

const t = (hour: number) => new Date(Date.UTC(2026, 0, 1, hour)).toISOString();
const ms = (hour: number) => Date.UTC(2026, 0, 1, hour);
const agent = { kind: "session", id: "s-1" };
const person = { kind: "user", id: "avery@example.test" };
const system = { kind: "system", id: "linker" };

let seq = 0;
function event(
  type: string,
  hour: number,
  actor: RawEvent["actor"],
  payload: Record<string, unknown>
): RawEvent {
  seq += 1;
  return { seq, type, created_at: t(hour), actor, payload };
}

function issue(overrides: Partial<RawIssue> = {}): RawIssue {
  return {
    key: "DEMO-1",
    title: "Make the thing",
    status: "in_progress",
    parent: null,
    assignee: "avery@example.test",
    created_at: t(0),
    closed_at: null,
    primary_artifact_id: "spec-id",
    plan_artifact_id: "plan-id",
    external_links: [],
    pull_request: null,
    children: [],
    artifacts: [
      {
        id: "spec-id",
        slug: "spec",
        versions: [
          { number: 1, created_at: t(0), authors: [person] },
          { number: 2, created_at: t(3), authors: [agent] },
        ],
      },
      {
        id: "plan-id",
        slug: "plan-md",
        versions: [{ number: 1, created_at: t(4), authors: [agent] }],
      },
      {
        id: "notes-id",
        slug: "notes-md",
        versions: [{ number: 1, created_at: t(5), authors: [agent] }],
      },
    ],
    ...overrides,
  };
}

const origin = "https://dispatch.example.test";

describe("issueRecord", () => {
  test("closes and reopens come from the issue's close time in its updates", () => {
    const record = issueRecord(
      issue({ status: "in_progress" }),
      [
        event("issue.created", 0, person, { status: "in_progress", closed_at: null }),
        event("issue.updated", 2, agent, { changed: ["status"], status: "done", closed_at: t(2) }),
        event("issue.updated", 4, person, {
          changed: ["status"],
          status: "in_progress",
          closed_at: null,
        }),
        event("issue.updated", 5, agent, {
          changed: ["title"],
          status: "in_progress",
          closed_at: null,
        }),
      ],
      origin
    );
    expect(record.closes).toEqual([
      { at: ms(2), closed: true },
      { at: ms(4), closed: false },
    ]);
    expect(record.statusChanges.map((change) => [change.at, change.from, change.to])).toEqual([
      [ms(2), "in_progress", "done"],
      [ms(4), "done", "in_progress"],
    ]);
  });

  test("an issue closed in its read but with no close in its events closes at its read close", () => {
    const record = issueRecord(issue({ status: "done", closed_at: t(9) }), [], origin);
    expect(record.closes).toEqual([{ at: ms(9), closed: true }]);
  });

  test("a close that first shows in a later update closes at the issue's own close time", () => {
    const record = issueRecord(
      issue({ status: "done", closed_at: t(1) }),
      [
        event("issue.created", 0, person, { status: "todo", closed_at: null }),
        event("issue.updated", 9, system, {
          changed: ["priority"],
          status: "done",
          closed_at: t(1),
        }),
      ],
      origin
    );
    expect(record.closes).toEqual([{ at: ms(1), closed: true }]);
  });

  test("an ask waits from its opening until it is answered or resolved, and says how it ended", () => {
    const proxy = { kind: "user", id: "avery@example.test", proxy: "s-9" };
    const record = issueRecord(
      issue(),
      [
        event("ask.opened", 1, agent, { id: "a1", kind: "question", question: "Which one?" }),
        event("ask.edited", 2, agent, { id: "a1" }),
        event("ask.answered", 3, person, { id: "a1" }),
        event("ask.opened", 4, agent, {
          id: "a2",
          kind: "approval",
          question: "Approve the spec?",
        }),
        event("ask.opened", 5, agent, { id: "a3", kind: "question", question: "Still open?" }),
        event("ask.resolved", 6, agent, { id: "a2" }),
        event("ask.opened", 7, agent, {
          id: "a4",
          kind: "question",
          question: "Kim, which one?",
          asked_of: "kim@example.test",
        }),
        event("ask.answered", 8, proxy, { id: "a4" }),
        event("ask.opened", 9, agent, { id: "a5", kind: "question", question: "Close it?" }),
        event("ask.resolved", 10, person, { id: "a5" }),
        event("ask.opened", 11, agent, { id: "a6", kind: "question", question: "Done?" }),
        event("ask.answered", 12, agent, { id: "a6" }),
      ],
      origin
    );
    expect(
      record.asks.map((ask) => [
        ask.id,
        ask.kind,
        ask.askedOf,
        ask.openedAt,
        ask.closedAt,
        ask.end,
        ask.endedBy,
      ])
    ).toEqual([
      ["a1", "question", null, ms(1), ms(3), "answered", "avery@example.test"],
      ["a2", "approval", null, ms(4), ms(6), "withdrawn", "s-1"],
      ["a3", "question", null, ms(5), null, null, null],
      ["a4", "question", "kim@example.test", ms(7), ms(8), "proxy", "avery@example.test"],
      ["a5", "question", null, ms(9), ms(10), "closed", "avery@example.test"],
      ["a6", "question", null, ms(11), ms(12), "agent", "s-1"],
    ]);
    expect(record.asks[0]?.ref.href).toBe(`${origin}/issues/DEMO-1/asks/a1`);
  });

  test("an ask the person answers themselves after an agent answered it for them counts as the person's answer; the wait ends at the first answer", () => {
    const proxy = { kind: "user", id: "avery@example.test", proxy: "s-9" };
    const record = issueRecord(
      issue(),
      [
        event("ask.opened", 1, agent, { id: "a1", kind: "question", question: "Which one?" }),
        event("ask.answered", 2, proxy, { id: "a1" }),
        event("ask.answered", 3, person, { id: "a1" }),
        event("ask.opened", 4, agent, { id: "a2", kind: "question", question: "And this?" }),
        event("ask.answered", 5, proxy, { id: "a2" }),
        event("ask.answered", 6, proxy, { id: "a2" }),
      ],
      origin
    );
    expect(record.asks.map((ask) => [ask.id, ask.closedAt, ask.end, ask.endedBy])).toEqual([
      ["a1", ms(2), "answered", "avery@example.test"],
      ["a2", ms(5), "proxy", "avery@example.test"],
    ]);
  });

  test("an issue put under this one after it was created joined at the last record that added it; one moved away again does not count", () => {
    const record = issueRecord(
      issue({ children: [{ key: "DEMO-2" }, { key: "DEMO-3" }, { key: "DEMO-4" }] }),
      [
        event("child.added", 2, agent, { child_key: "DEMO-2" }),
        event("child.removed", 3, agent, { child_key: "DEMO-2" }),
        event("child.added", 5, agent, { child_key: "DEMO-2" }),
        event("child.added", 6, agent, { child_key: "DEMO-3" }),
        event("child.removed", 7, agent, { child_key: "DEMO-3" }),
        event("child.added", 8, agent, { child_key: "DEMO-9" }),
      ],
      origin
    );
    expect(record.childJoins).toEqual([{ key: "DEMO-2", at: ms(5) }]);
  });

  test("the assignee over time, from each record of the issue that names one", () => {
    const record = issueRecord(
      issue({ assignee: "kim@example.test" }),
      [
        event("issue.created", 0, person, { status: "todo", assignee: "avery@example.test" }),
        event("issue.updated", 2, person, { status: "todo", assignee: "avery@example.test" }),
        event("issue.updated", 5, person, { status: "todo", assignee: "kim@example.test" }),
        event("issue.updated", 6, person, { status: "in_progress" }),
      ],
      origin
    );
    expect(record.assignees).toEqual([
      { at: ms(0), who: "avery@example.test" },
      { at: ms(5), who: "kim@example.test" },
    ]);
  });

  // Fails if a session's host and title from its events are dropped: without a host, the rows'
  // link to the session opens nothing.
  test("each session keeps the host and title of the first of its events that names them", () => {
    const origin1 = {
      kind: "session",
      id: "s-1",
      origin: { session_title: "Legion tester · DEMO-1" },
    };
    const origin2 = {
      kind: "session",
      id: "s-1",
      origin: { host: "box-a", session_title: "Later" },
    };
    const bare = { kind: "session", id: "s-2" };
    const record = issueRecord(
      issue(),
      [
        event("comment.created", 1, origin1, { id: "c1" }),
        event("comment.created", 2, origin2, { id: "c2" }),
        event("comment.created", 3, bare, { id: "c3" }),
      ],
      origin
    );
    expect(record.sessions).toEqual([
      { id: "s-1", times: [ms(1), ms(2)], host: "box-a", title: "Legion tester · DEMO-1" },
      { id: "s-2", times: [ms(3)] },
    ]);
  });

  test("the agent sessions that wrote to it, and when each held it", () => {
    const other = { kind: "session", id: "s-2" };
    const record = issueRecord(
      issue(),
      [
        event("issue.claimed", 1, agent, { status: "in_progress" }),
        event("comment.created", 2, agent, { id: "c1" }),
        event("issue.released", 3, agent, { status: "in_progress" }),
        event("comment.created", 4, other, { id: "c2" }),
        event("issue.claimed", 5, other, { status: "in_progress" }),
        event("comment.created", 6, person, { id: "c3" }),
      ],
      origin
    );
    expect(record.sessions).toEqual([
      { id: "s-1", times: [ms(1), ms(2), ms(3)] },
      { id: "s-2", times: [ms(4), ms(5)] },
    ]);
    expect(record.claims.map((claim) => [claim.session, claim.from, claim.to])).toEqual([
      ["s-1", ms(1), ms(3)],
      ["s-2", ms(5), null],
    ]);
  });

  // Fails if a role a daemon gave is not kept, is kept twice, or takes the event's time over the
  // time the daemon recorded the role.
  test("each role a daemon gave a session, once, from when it was recorded", () => {
    const daemon = { kind: "session", id: "legion-daemon:DEMO" };
    const holder = (role: string, session: string, hour: number) => ({
      role,
      session,
      recorded_at: new Date(ms(hour)).toISOString(),
    });
    const record = issueRecord(
      issue(),
      [
        event("issue.role_holders_changed", 2, daemon, {
          holders: [holder("architect", "s-1", 1)],
        }),
        event("issue.role_holders_changed", 4, daemon, {
          holders: [holder("architect", "s-1", 1), holder("implementer", "s-2", 3)],
        }),
        event("issue.role_holders_changed", 5, daemon, { holders: [{ role: 7 }, null] }),
      ],
      origin
    );
    expect(record.roleHolders).toEqual([
      { session: "s-1", role: "architect", at: ms(1) },
      { session: "s-2", role: "implementer", at: ms(3) },
    ]);
  });

  test("spec and plan versions come from their documents; other documents only count as work", () => {
    const record = issueRecord(issue(), [], origin);
    expect(record.versions.map((version) => [version.doc, version.number, version.at])).toEqual([
      ["spec", 1, ms(0)],
      ["spec", 2, ms(3)],
      ["plan", 1, ms(4)],
    ]);
    expect(record.work.map((item) => item.at)).toEqual([ms(0), ms(3), ms(4), ms(5)]);
    expect(record.work[3]?.ref).toEqual({
      label: "DEMO-1 notes-md v1",
      href: `${origin}/issues/DEMO-1/artifacts/notes-md`,
    });
  });

  // Fails if a document's writer is not its first version's agent session, or a person's version
  // names a session.
  test("each document with its title, its first version's time, writer session and link, oldest first; one with no version is left out", () => {
    const record = issueRecord(
      issue({
        artifacts: [
          {
            id: "spec-id",
            slug: "spec",
            name: "spec.md",
            versions: [
              { number: 2, created_at: t(3), authors: [agent] },
              { number: 1, created_at: t(1), authors: [person] },
            ],
          },
          {
            id: "report-id",
            slug: "farm-report-md",
            name: "farm-report.md",
            versions: [{ number: 1, created_at: t(5), authors: [agent] }],
          },
          // A read that leaves out the title: the document is named by its slug.
          {
            id: "old-id",
            slug: "old-md",
            versions: [{ number: 1, created_at: t(2), authors: [] }],
          },
          { id: "empty-id", slug: "empty-md", name: "empty.md", versions: [] },
        ],
      }),
      [],
      origin
    );
    expect(record.artifacts).toEqual([
      {
        slug: "spec",
        title: "spec.md",
        at: ms(1),
        ref: { label: "DEMO-1 spec.md", href: `${origin}/issues/DEMO-1/artifacts/spec` },
        by: null,
      },
      {
        slug: "old-md",
        title: "old-md",
        at: ms(2),
        ref: { label: "DEMO-1 old-md", href: `${origin}/issues/DEMO-1/artifacts/old-md` },
        by: null,
      },
      {
        slug: "farm-report-md",
        title: "farm-report.md",
        at: ms(5),
        ref: {
          label: "DEMO-1 farm-report.md",
          href: `${origin}/issues/DEMO-1/artifacts/farm-report-md`,
        },
        by: { session: "s-1", host: null, title: null },
      },
    ]);
  });

  test("a person's approvals and change requests of the spec or plan are marks; agent plan reviews are not", () => {
    const record = issueRecord(
      issue(),
      [
        event("artifact.approved", 2, person, {
          artifact_id: "spec-id",
          name: "spec.md",
          kind: "person",
          version: 2,
        }),
        event("artifact.changes_requested", 3, person, {
          artifact_id: "spec-id",
          name: "spec.md",
          kind: "person",
          version: 2,
        }),
        event("artifact.approved", 4, agent, {
          artifact_id: "plan-id",
          name: "plan.md",
          kind: "plan_review",
          version: 1,
        }),
      ],
      origin
    );
    expect(record.approvals.map((item) => [item.doc, item.version, item.at, item.outcome])).toEqual(
      [
        ["spec", 2, ms(2), "approved"],
        ["spec", 2, ms(3), "changes"],
      ]
    );
  });

  test("comments by people are marks; every event by an agent or a person is work, a system's is not", () => {
    const record = issueRecord(
      issue({ artifacts: [] }),
      [
        event("comment.created", 1, person, { id: "c1", author: person }),
        event("comment.created", 2, agent, { id: "c2", author: agent }),
        event("issue.pull_request_attribution_changed", 3, system, {
          to: "DEMO-1",
          from: null,
          repo: "acme/app",
          number: 7,
        }),
      ],
      origin
    );
    expect(record.comments.map((comment) => [comment.at, comment.by])).toEqual([
      [ms(1), "avery@example.test"],
    ]);
    expect(
      record.work.map((item) => [item.at, item.ref.label.replace(/event \d+/, "event N")])
    ).toEqual([
      [ms(1), "DEMO-1 event N (comment.created)"],
      [ms(2), "DEMO-1 event N (comment.created)"],
    ]);
  });

  test("pull requests come from links, the issue's pull request and attribution; one moved away keeps the span the issue named it in; one no record names has no link time", () => {
    const record = issueRecord(
      issue({
        created_at: t(0),
        external_links: [
          { url: "https://github.com/acme/app/pull/3", kind: "url" },
          { url: "https://github.com/acme/app/actions/runs/99", kind: "url" },
        ],
        pull_request: { repo: "acme/app", number: 5 },
      }),
      [
        event("issue.pull_request_attribution_changed", 2, system, {
          to: "DEMO-1",
          from: null,
          repo: "acme/app",
          number: 7,
        }),
        event("issue.pull_request_attribution_changed", 3, system, {
          to: "DEMO-1",
          from: null,
          repo: "acme/lib",
          number: 8,
        }),
        event("issue.pull_request_attribution_changed", 4, system, {
          to: "DEMO-2",
          from: "DEMO-1",
          repo: "acme/lib",
          number: 8,
        }),
      ],
      origin
    );
    // #3 and #5 are on the issue now, but no record of its links or attribution names them.
    // acme/lib#8 moved to DEMO-2: it stays, with the span in which DEMO-1 named it.
    expect(record.pulls).toEqual([
      { id: "acme/app#3", linkedAt: null, links: [] },
      { id: "acme/app#5", linkedAt: null, links: [] },
      { id: "acme/app#7", linkedAt: ms(2), links: [{ from: ms(2), to: null }] },
      { id: "acme/lib#8", linkedAt: ms(3), links: [{ from: ms(3), to: ms(4) }] },
    ]);
  });

  test("a pull request counts from the first record of the issue's links that holds it, or an earlier attribution to it", () => {
    const link = (number: number) => ({
      url: `https://github.com/acme/app/pull/${number}`,
      kind: "url",
    });
    // The reader keeps a record's pull request links as their addresses (trimEvent).
    const snapshot = (changed: string[], numbers: number[]) => ({
      changed,
      status: "in_progress",
      closed_at: null,
      external_links: numbers.map((number) => link(number).url),
    });
    const record = issueRecord(
      issue({
        created_at: t(0),
        external_links: [link(3), link(4), link(6), link(9)],
      }),
      [
        event("issue.created", 0, person, snapshot(["status"], [3])),
        event("issue.updated", 2, person, {
          changed: ["title"],
          status: "in_progress",
          closed_at: null,
        }),
        event("issue.pull_request_attribution_changed", 3, system, {
          to: "DEMO-1",
          from: null,
          repo: "acme/app",
          number: 6,
        }),
        event("issue.updated", 5, agent, snapshot(["external_links"], [3, 4])),
        // A later attribution does not move the time of a link the issue already had.
        event("issue.pull_request_attribution_changed", 6, system, {
          to: "DEMO-1",
          from: null,
          repo: "acme/app",
          number: 4,
        }),
        event("issue.updated", 7, agent, snapshot(["external_links"], [3, 4, 6])),
      ],
      origin
    );
    expect(record.pulls).toEqual([
      { id: "acme/app#3", linkedAt: ms(0), links: [{ from: ms(0), to: null }] },
      { id: "acme/app#4", linkedAt: ms(5), links: [{ from: ms(5), to: null }] },
      { id: "acme/app#6", linkedAt: ms(3), links: [{ from: ms(3), to: null }] },
      { id: "acme/app#9", linkedAt: null, links: [] },
    ]);
  });

  test("a link ends when the pull request moves to another issue or a record of the links leaves it out, and starts again when it comes back", () => {
    const link = (number: number) => `https://github.com/acme/app/pull/${number}`;
    const snapshot = (numbers: number[]) => ({
      changed: ["external_links"],
      status: "in_progress",
      closed_at: null,
      external_links: numbers.map(link),
    });
    const moved = (number: number, from: string | null, to: string | null, at: number) =>
      event("issue.pull_request_attribution_changed", at, system, {
        to,
        from,
        repo: "acme/app",
        number,
      });
    const record = issueRecord(
      issue({
        created_at: t(0),
        external_links: [],
        pull_request: { repo: "acme/app", number: 7 },
      }),
      [
        event("issue.created", 0, person, snapshot([3])),
        moved(7, null, "DEMO-1", 1),
        // #7 moves to a child issue while open, then back.
        moved(7, "DEMO-1", "DEMO-2", 4),
        event("issue.updated", 5, agent, snapshot([])),
        moved(7, "DEMO-2", "DEMO-1", 6),
        // A link record that holds #7 while it is attributed here changes nothing.
        event("issue.updated", 8, agent, snapshot([7])),
        // Attributed away while the issue's links still hold it, the issue still names it.
        moved(7, "DEMO-1", "DEMO-3", 9),
      ],
      origin
    );
    // #7 was attributed away at the end, but the issue's links still hold it, so it is named now.
    expect(record.pulls).toEqual([
      { id: "acme/app#3", linkedAt: ms(0), links: [{ from: ms(0), to: ms(5) }] },
      {
        id: "acme/app#7",
        linkedAt: ms(1),
        links: [
          { from: ms(1), to: ms(4) },
          { from: ms(6), to: null },
        ],
      },
    ]);
  });

  test("a check, delivery or other machinery event is not work, even when a session wrote it", () => {
    const checker = { kind: "session", id: "s-7" };
    const record = issueRecord(
      issue(),
      [
        event("issue.created", 0, person, { status: "in_progress", closed_at: null }),
        event("issue.updated", 1, agent, {
          changed: ["title"],
          status: "in_progress",
          closed_at: null,
        }),
        event("check.state_changed", 6, checker, { check: "ci", state: "passed" }),
        event("comment.delivery", 7, checker, {}),
      ],
      origin
    );
    expect(record.sessions.map((session) => session.id)).toEqual(["s-1"]);
    expect(record.work.filter((item) => item.at >= ms(6))).toEqual([]);
    expect(record.work.map((item) => item.ref.label).join(" ")).not.toMatch(
      /check\.state_changed|comment\.delivery/
    );
  });

  test("an issue with no events, or only machinery events, is not known, with the reason", () => {
    const reason = "Dispatch returned no events for it, not even its creation";
    expect(issueRecord(issue(), [], origin).unread).toBe(reason);
    expect(
      issueRecord(issue(), [event("check.state_changed", 1, agent, { state: "passed" })], origin)
        .unread
    ).toBe(reason);
    expect(
      issueRecord(
        issue(),
        [event("issue.created", 0, person, { status: "in_progress", closed_at: null })],
        origin
      ).unread
    ).toBeUndefined();
  });
});
