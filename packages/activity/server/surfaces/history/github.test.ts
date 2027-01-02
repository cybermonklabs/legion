import { describe, expect, test } from "bun:test";
import {
  attemptsToRead,
  type CheckRun,
  commitsQuery,
  type PullRecord,
  parsePull,
  partsLeftOut,
  pullQuery,
  pullStandstill,
  pullWaits,
  pullWork,
  pushesToRead,
  type Suite,
  suiteName,
  suitesCut,
  suitesQuery,
  withEarlierCommits,
} from "./github";

const t = (minute: number) => new Date(Date.UTC(2026, 0, 1, 0, minute)).toISOString();
const ms = (minute: number) => Date.UTC(2026, 0, 1, 0, minute);

/** A check suite; an Actions one is of workflow run 1 of workflow "CI", another app's has none. */
function suite(
  created: number,
  updated: number,
  conclusion: string | null,
  slug = "github-actions"
): Suite {
  return {
    createdAt: t(created),
    updatedAt: t(updated),
    status: conclusion === null ? "IN_PROGRESS" : "COMPLETED",
    conclusion,
    app: { slug },
    workflowRun:
      slug === "github-actions" ? { databaseId: 1, runAttempt: 1, workflow: { name: "CI" } } : null,
  };
}

function node(overrides: Record<string, unknown> = {}) {
  return {
    number: 7,
    title: "Add the widget",
    url: "https://github.com/acme/app/pull/7",
    state: "OPEN",
    isDraft: false,
    createdAt: t(0),
    mergedAt: null,
    closedAt: null,
    commits: { totalCount: 0, nodes: [] },
    timelineItems: { pageInfo: { hasNextPage: false }, nodes: [] },
    ...overrides,
  };
}

function commit(oid: string, suites: ReturnType<typeof suite>[]) {
  return {
    commit: { oid, committedDate: suites[0]?.createdAt ?? t(0), checkSuites: { nodes: suites } },
  };
}

const pull = (overrides: Record<string, unknown> = {}): PullRecord =>
  parsePull("acme/app#7", node(overrides));

describe("pullQuery", () => {
  test("asks for each pull request under its own alias in one query", () => {
    const { query, aliases } = pullQuery(["acme/app#7", "acme/lib#12"]);
    expect(aliases).toEqual(["p0", "p1"]);
    expect(query).toContain('p0: repository(owner: "acme", name: "app") { pullRequest(number: 7)');
    expect(query).toContain('p1: repository(owner: "acme", name: "lib") { pullRequest(number: 12)');
  });

  test("asks for the first 20 check suites of each push, how many GitHub lists, and each one's workflow run", () => {
    const { query } = pullQuery(["acme/app#7"]);
    expect(query).toContain("checkSuites(first: 20) { totalCount nodes {");
    expect(commitsQuery("acme/app#7", "CURSOR")).toContain(
      "checkSuites(first: 20) { totalCount nodes {"
    );
    const named = "workflowRun { databaseId runAttempt workflow { name } } } }";
    for (const asked of [
      query,
      commitsQuery("acme/app#7", "CURSOR"),
      suitesQuery("acme/app#7", ["a1"]).query,
    ])
      expect(asked).toContain(named);
  });

  test("asks again for the first hundred check suites of named pushes of one pull request, each under its own alias", () => {
    const { query, aliases } = suitesQuery("acme/app#7", ["a1", "b2"]);
    expect(aliases).toEqual(["c0", "c1"]);
    expect(query).toContain(
      'query { repository(owner: "acme", name: "app") { c0: object(oid: "a1")'
    );
    expect(query).toContain(
      'c1: object(oid: "b2") { ... on Commit { checkSuites(first: 100) { totalCount nodes {'
    );
  });
});

describe("suite names and re-run attempts", () => {
  test("a suite is named by its workflow; another app's suite by its app; an Actions suite with no workflow, or one read before names, has none", () => {
    const run = (name: string | null) => ({
      databaseId: 5,
      runAttempt: 1,
      workflow: name === null ? null : { name },
    });
    expect(suiteName({ ...suite(0, 1, "SUCCESS"), workflowRun: run("Full CI") })).toBe("Full CI");
    expect(suiteName(suite(0, 1, "SUCCESS", "legion-envoy"))).toBe("legion-envoy");
    expect(suiteName({ ...suite(0, 1, "SUCCESS"), workflowRun: null })).toBeNull();
    expect(suiteName({ ...suite(0, 1, "SUCCESS"), workflowRun: run(null) })).toBeNull();
    const { workflowRun: _, ...older } = suite(0, 1, "SUCCESS", "legion-envoy");
    expect(suiteName(older)).toBeNull();
  });

  test("a workflow run that ran more than once on its commit has its attempts read, until every one is read and done", () => {
    const rerun = (databaseId: number, runAttempt: number) => ({
      ...suite(0, 30, "SUCCESS"),
      workflowRun: { databaseId, runAttempt, workflow: { name: "CI" } },
    });
    const attempt = (number: number, status = "completed") => ({
      attempt: number,
      startedAt: t(number * 10),
      updatedAt: t(number * 10 + 5),
      status,
      conclusion: status === "completed" ? "failure" : null,
    });
    const record = (attempts: PullRecord["attempts"]) => ({
      ...pull({
        commits: {
          totalCount: 2,
          nodes: [commit("a1", [rerun(11, 2), rerun(12, 1)]), commit("b2", [rerun(13, 3)])],
        },
      }),
      attempts,
    });
    expect(attemptsToRead(record(undefined))).toEqual([
      { run: 11, count: 2 },
      { run: 13, count: 3 },
    ]);
    const readAt = t(60);
    expect(
      attemptsToRead(
        record({
          "11": { readAt, attempts: [attempt(1), attempt(2)] },
          // Read before its third attempt.
          "13": { readAt, attempts: [attempt(1), attempt(2)] },
        })
      )
    ).toEqual([{ run: 13, count: 3 }]);
    expect(
      attemptsToRead(
        record({
          // An attempt still going, and attempts GitHub did not return.
          "11": { readAt, attempts: [attempt(1), attempt(2, "in_progress")] },
          "13": { readAt, error: "HTTP 502" },
        })
      )
    ).toEqual([
      { run: 11, count: 2 },
      { run: 13, count: 3 },
    ]);
  });
});

describe("pullWaits", () => {
  test("a ready pull request waits for review until its first approval", () => {
    const record = pull({
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [
          {
            __typename: "PullRequestReview",
            submittedAt: t(10),
            state: "COMMENTED",
            author: { login: "bot" },
          },
          {
            __typename: "PullRequestReview",
            submittedAt: t(30),
            state: "APPROVED",
            author: { login: "kim" },
          },
        ],
      },
    });
    const waits = pullWaits(record, ms(60)).filter((item) => item.state === "review");
    expect(waits.map((item) => [item.from, item.to])).toEqual([[ms(0), ms(30)]]);
  });

  test("a draft does not wait for review until it is marked ready", () => {
    const record = pull({
      isDraft: false,
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [{ __typename: "ReadyForReviewEvent", createdAt: t(20) }],
      },
    });
    const waits = pullWaits(record, ms(60)).filter((item) => item.state === "review");
    expect(waits.map((item) => [item.from, item.to])).toEqual([[ms(20), null]]);
  });

  test("a pull request still a draft now never waits for review; it is a draft from its opening", () => {
    const record = pull({ isDraft: true });
    expect(pullWaits(record, ms(60)).filter((item) => item.state === "review")).toEqual([]);
    expect(
      pullWaits(record, ms(60))
        .filter((item) => item.state === "draft")
        .map((item) => [item.from, item.to, item.what])
    ).toEqual([[ms(0), null, "A draft, not ready"]]);
  });

  test("review waits end when the pull request merges or closes", () => {
    const record = pull({ state: "MERGED", mergedAt: t(40), closedAt: t(40) });
    const waits = pullWaits(record, ms(60)).filter((item) => item.state === "review");
    expect(waits.map((item) => [item.from, item.to])).toEqual([[ms(0), ms(40)]]);
  });

  test("CI runs while a run is going; a failed run with no newer push is its own wait, not CI running", () => {
    const record = pull({
      commits: {
        totalCount: 2,
        nodes: [
          commit("a1", [suite(1, 9, "FAILURE"), suite(1, 2, "SUCCESS", "other-app")]),
          commit("b2", [suite(20, 25, "SUCCESS")]),
        ],
      },
    });
    const of = (state: string) =>
      pullWaits(record, ms(60))
        .filter((item) => item.state === state)
        .map((item) => [item.from, item.to, item.what]);
    expect(of("ci")).toEqual([
      [ms(1), ms(9), "Checks ran"],
      [ms(20), ms(25), "Checks ran"],
    ]);
    expect(of("failed")).toEqual([[ms(9), ms(20), "A check failed, waiting for a fix"]]);
  });

  test("a run still going waits until now", () => {
    const record = pull({
      commits: { totalCount: 1, nodes: [commit("a1", [suite(5, 6, null)])] },
    });
    const [ci] = pullWaits(record, ms(60)).filter((item) => item.state === "ci");
    expect([ci?.from, ci?.to]).toEqual([ms(5), null]);
  });

  test("a skipped or cancelled run is not a failure", () => {
    const record = pull({
      commits: {
        totalCount: 1,
        nodes: [commit("a1", [suite(5, 6, "SKIPPED"), suite(5, 7, "CANCELLED")])],
      },
    });
    const waits = pullWaits(record, ms(60));
    expect(waits.filter((item) => item.state === "failed")).toEqual([]);
    expect(waits.filter((item) => item.state === "ci").map((item) => [item.from, item.to])).toEqual(
      [[ms(5), ms(7)]]
    );
  });

  test("overlapping runs show as one CI wait, and so do overlapping failures; a run still going keeps it open", () => {
    const record = pull({
      commits: {
        totalCount: 2,
        nodes: [
          commit("a1", [suite(1, 5, "SUCCESS"), suite(3, 9, "FAILURE"), suite(4, 9, "FAILURE")]),
          commit("b2", [suite(20, 22, "SUCCESS"), suite(21, 23, null), suite(30, 31, "SUCCESS")]),
        ],
      },
    });
    const of = (state: string) =>
      pullWaits(record, ms(60))
        .filter((item) => item.state === state)
        .map((item) => [item.from, item.to]);
    expect(of("ci")).toEqual([
      [ms(1), ms(9)],
      [ms(20), null],
    ]);
    expect(of("failed")).toEqual([[ms(9), ms(20)]]);
  });

  test("the merge queue holds a pull request from added to removed or merged", () => {
    const record = pull({
      state: "MERGED",
      mergedAt: t(50),
      closedAt: t(50),
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [
          { __typename: "AddedToMergeQueueEvent", createdAt: t(10) },
          { __typename: "RemovedFromMergeQueueEvent", createdAt: t(15) },
          { __typename: "AddedToMergeQueueEvent", createdAt: t(40) },
        ],
      },
    });
    const waits = pullWaits(record, ms(60)).filter((item) => item.state === "queue");
    expect(waits.map((item) => [item.from, item.to])).toEqual([
      [ms(10), ms(15)],
      [ms(40), ms(50)],
    ]);
  });

  test("a run counts only until the next push, and a failed run that ends after the next push started waits on nothing", () => {
    const record = pull({
      commits: {
        totalCount: 2,
        nodes: [commit("a1", [suite(1, 30, "FAILURE")]), commit("b2", [suite(20, 25, "SUCCESS")])],
      },
    });
    const waits = pullWaits(record, ms(60));
    expect(
      waits.filter((item) => item.state === "ci").map((item) => [item.from, item.to, item.what])
    ).toEqual([[ms(1), ms(25), "Checks ran"]]);
    expect(waits.filter((item) => item.state === "failed")).toEqual([]);
  });

  test("a run that never started adds no CI time, and one still going stops at the next push", () => {
    const queued = { ...suite(1, 1, null), status: "QUEUED" };
    const stale = { ...suite(2, 900, "STALE"), status: "COMPLETED" };
    const record = pull({
      commits: {
        totalCount: 3,
        nodes: [
          commit("a1", [queued, stale]),
          commit("b2", [suite(10, 12, null)]),
          commit("c3", [suite(40, 45, "SUCCESS")]),
        ],
      },
    });
    const waits = pullWaits(record, ms(60));
    // b2's run is still going but stops at c3's push; touching runs join into one wait.
    expect(waits.filter((item) => item.state === "ci").map((item) => [item.from, item.to])).toEqual(
      [[ms(10), ms(45)]]
    );
  });

  test("an approved pull request is approved and not merged until it merges or closes", () => {
    const approval = {
      __typename: "PullRequestReview",
      submittedAt: t(20),
      state: "APPROVED",
      author: { login: "kim" },
    };
    const merged = pull({
      state: "MERGED",
      mergedAt: t(50),
      closedAt: t(50),
      timelineItems: { pageInfo: { hasNextPage: false }, nodes: [approval] },
    });
    const open = pull({ timelineItems: { pageInfo: { hasNextPage: false }, nodes: [approval] } });
    const notApproved = pull({ state: "MERGED", mergedAt: t(50), closedAt: t(50) });
    const queue = (record: PullRecord) =>
      pullWaits(record, ms(60))
        .filter((item) => item.state === "approved")
        .map((item) => [item.from, item.to, item.what]);
    expect(queue(merged)).toEqual([[ms(20), ms(50), "Approved, nothing pushed since"]]);
    expect(queue(open)).toEqual([[ms(20), null, "Approved, nothing pushed since"]]);
    expect(queue(notApproved)).toEqual([]);
  });

  const review = (minute: number, state: string) => ({
    __typename: "PullRequestReview",
    submittedAt: t(minute),
    state,
    author: { login: "kim" },
  });
  const phases = (record: PullRecord) =>
    pullWaits(record, ms(100))
      .filter((item) => item.state === "review" || item.state === "approved")
      .map((item) => [item.state, item.from, item.to]);

  test("a review asking for changes ends the wait for review; the next push starts it again", () => {
    const record = pull({
      commits: {
        totalCount: 2,
        nodes: [commit("a1", [suite(0, 1, "SUCCESS")]), commit("b2", [suite(30, 31, "SUCCESS")])],
      },
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [review(10, "CHANGES_REQUESTED"), review(50, "APPROVED")],
      },
    });
    expect(phases(record)).toEqual([
      ["review", ms(0), ms(10)],
      ["review", ms(30), ms(50)],
      ["approved", ms(50), null],
    ]);
  });

  test("a push after an approval ends the wait to merge; a new approval starts it again", () => {
    const record = pull({
      state: "MERGED",
      mergedAt: t(80),
      closedAt: t(80),
      commits: {
        totalCount: 2,
        nodes: [commit("a1", [suite(0, 1, "SUCCESS")]), commit("b2", [suite(40, 41, "SUCCESS")])],
      },
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [review(20, "APPROVED"), review(60, "APPROVED")],
      },
    });
    expect(phases(record)).toEqual([
      ["review", ms(0), ms(20)],
      ["approved", ms(20), ms(40)],
      ["approved", ms(60), ms(80)],
    ]);
  });

  test("an approval before the first push read waits on nothing, since unread pushes may follow it", () => {
    const record = pull({
      commits: { totalCount: 150, nodes: [commit("z9", [suite(40, 41, "SUCCESS")])] },
      timelineItems: { pageInfo: { hasNextPage: false }, nodes: [review(20, "APPROVED")] },
    });
    expect(phases(record).filter(([state]) => state === "approved")).toEqual([]);
  });

  test("a merge queue record is its own wait beside an approval, and is kept when early pushes are not read", () => {
    const record = pull({
      state: "MERGED",
      mergedAt: t(70),
      closedAt: t(70),
      commits: { totalCount: 150, nodes: [commit("z9", [suite(40, 41, "SUCCESS")])] },
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [
          { __typename: "AddedToMergeQueueEvent", createdAt: t(10) },
          { __typename: "RemovedFromMergeQueueEvent", createdAt: t(15) },
          review(50, "APPROVED"),
          { __typename: "AddedToMergeQueueEvent", createdAt: t(60) },
        ],
      },
    });
    const waits = pullWaits(record, ms(100));
    expect(
      waits
        .filter((item) => item.state === "queue" || item.state === "approved")
        .map((item) => [item.state, item.from, item.to, item.what])
    ).toEqual([
      ["approved", ms(50), ms(70), "Approved, nothing pushed since"],
      ["queue", ms(10), ms(15), "In the merge queue"],
      ["queue", ms(60), ms(70), "In the merge queue"],
    ]);
  });

  test("an approved pull request whose last run failed waits on CI, not to merge", () => {
    const before = pull({
      commits: { totalCount: 1, nodes: [commit("a1", [suite(0, 10, "FAILURE")])] },
      timelineItems: { pageInfo: { hasNextPage: false }, nodes: [review(20, "APPROVED")] },
    });
    expect(phases(before)).toEqual([["review", ms(0), ms(20)]]);
    const after = pull({
      commits: { totalCount: 1, nodes: [commit("a1", [suite(0, 30, "FAILURE")])] },
      timelineItems: { pageInfo: { hasNextPage: false }, nodes: [review(20, "APPROVED")] },
    });
    expect(phases(after)).toEqual([
      ["review", ms(0), ms(20)],
      ["approved", ms(20), ms(30)],
    ]);
  });

  test("a failed run of an older push that ends after a newer push does not stop the wait to merge", () => {
    const record = pull({
      state: "MERGED",
      mergedAt: t(80),
      closedAt: t(80),
      commits: {
        totalCount: 2,
        nodes: [commit("a1", [suite(0, 50, "FAILURE")]), commit("b2", [suite(10, 15, "SUCCESS")])],
      },
      timelineItems: { pageInfo: { hasNextPage: false }, nodes: [review(20, "APPROVED")] },
    });
    expect(phases(record)).toEqual([
      ["review", ms(0), ms(20)],
      ["approved", ms(20), ms(80)],
    ]);
  });

  test("each wait names the pull request by its title", () => {
    const record = pull({
      commits: { totalCount: 1, nodes: [commit("a1", [suite(1, 9, "FAILURE")])] },
    });
    const subjects = new Set(pullWaits(record, ms(60)).map((item) => item.subject));
    expect([...subjects]).toEqual(["Add the widget"]);
    expect(pullWaits(parsePull("acme/app#8", null, "Could not resolve"), ms(60))[0]?.subject).toBe(
      "acme/app#8"
    );
  });

  test("CI before the commits read is unknown, with the reason", () => {
    const record = pull({
      commits: { totalCount: 150, nodes: [commit("z9", [suite(30, 31, "SUCCESS")])] },
    });
    const unknown = pullWaits(record, ms(60)).filter((item) => item.state === "unknown");
    expect(unknown.map((item) => [item.from, item.to])).toEqual([[ms(0), ms(30)]]);
    expect(unknown[0]?.reason).toContain("150");
    expect(unknown[0]?.hides).toBe("ci");
  });

  test("CI is unknown only until the first push read, even when that push started no run", () => {
    const record = pull({
      commits: {
        totalCount: 150,
        nodes: [
          { commit: { oid: "y8", committedDate: t(20), checkSuites: { nodes: [] } } },
          commit("z9", [suite(30, 31, "SUCCESS")]),
        ],
      },
    });
    const unknown = pullWaits(record, ms(60)).filter((item) => item.state === "unknown");
    expect(unknown.map((item) => [item.from, item.to])).toEqual([[ms(0), ms(20)]]);
  });

  test("a pull request GitHub did not return is unknown from its link to now", () => {
    const record = parsePull("acme/app#7", null, "API rate limit exceeded");
    const waits = pullWaits(record, ms(60), ms(5));
    expect(waits.map((item) => [item.state, item.from, item.to])).toEqual([
      ["unknown", ms(5), null],
    ]);
    expect(waits[0]?.reason).toContain("rate limit");
  });

  test("a link GitHub says is not a pull request has no waits at all", () => {
    for (const error of [
      "Could not resolve to a PullRequest with the number of 7.",
      "Could not resolve to a Repository with the name 'acme/gone'.",
      "Pull requests are disabled for this repository.",
    ])
      expect(pullWaits(parsePull("acme/app#7", null, error), ms(60), ms(5))).toEqual([]);
  });
});

describe("pullWaits: closes, drafts, skipped runs and reviewers' comments", () => {
  const review = (minute: number, state: string, login = "kim") => ({
    __typename: "PullRequestReview",
    submittedAt: t(minute),
    state,
    author: { login },
  });
  const spans = (record: PullRecord, ...states: string[]) =>
    pullWaits(record, ms(100))
      .filter((item) => states.includes(item.state))
      .map((item) => [item.state, item.from, item.to]);

  test("a closed pull request waits on nothing until it reopens, and a run after its merge counts for nothing", () => {
    const record = pull({
      state: "MERGED",
      mergedAt: t(80),
      closedAt: t(80),
      commits: {
        totalCount: 2,
        nodes: [commit("a1", [suite(0, 1, "SUCCESS")]), commit("b2", [suite(85, 90, "FAILURE")])],
      },
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [
          { __typename: "ClosedEvent", createdAt: t(20) },
          { __typename: "ReopenedEvent", createdAt: t(50) },
          { __typename: "MergedEvent", createdAt: t(80) },
        ],
      },
    });
    expect(pullWaits(record, ms(100)).map((item) => [item.state, item.from, item.to])).toEqual([
      ["review", ms(0), ms(20)],
      ["review", ms(50), ms(80)],
      ["ci", ms(0), ms(1)],
    ]);
  });

  test("a run after the merge counts for nothing, also when the merge is not among the events read", () => {
    const record = pull({
      state: "MERGED",
      mergedAt: t(80),
      closedAt: t(80),
      commits: {
        totalCount: 2,
        nodes: [commit("a1", [suite(0, 1, "SUCCESS")]), commit("b2", [suite(85, 90, "SUCCESS")])],
      },
    });
    expect(spans(record, "ci")).toEqual([["ci", ms(0), ms(1)]]);
  });

  test("a pull request closed and not reopened waits on nothing after the close, also when still open runs went on", () => {
    const record = pull({
      state: "CLOSED",
      closedAt: t(70),
      commits: { totalCount: 1, nodes: [commit("a1", [suite(0, 5, "FAILURE")])] },
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [
          { __typename: "ClosedEvent", createdAt: t(30) },
          { __typename: "ReopenedEvent", createdAt: t(40) },
          { __typename: "ClosedEvent", createdAt: t(70) },
        ],
      },
    });
    expect(spans(record, "failed")).toEqual([
      ["failed", ms(5), ms(30)],
      ["failed", ms(40), ms(70)],
    ]);
  });

  test("a skipped run did not run, so it is not CI", () => {
    const record = pull({
      commits: {
        totalCount: 1,
        nodes: [commit("a1", [suite(0, 1, "SUCCESS"), suite(30, 31, "SKIPPED")])],
      },
    });
    expect(spans(record, "ci")).toEqual([["ci", ms(0), ms(1)]]);
  });

  test("a check that failed while the pull request was a draft shows as the draft, not as a failed check", () => {
    const record = pull({
      commits: { totalCount: 1, nodes: [commit("a1", [suite(0, 5, "FAILURE")])] },
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [
          { __typename: "ConvertToDraftEvent", createdAt: t(10) },
          { __typename: "ReadyForReviewEvent", createdAt: t(40) },
        ],
      },
    });
    expect(spans(record, "draft", "failed")).toEqual([
      ["draft", ms(10), ms(40)],
      ["failed", ms(5), ms(10)],
      ["failed", ms(40), null],
    ]);
  });

  test("a reviewer's comment ends the wait for review and the next push starts it again; the author's own comment does not end it, nor does any comment when no author was read", () => {
    const timelineItems = {
      pageInfo: { hasNextPage: false },
      nodes: [review(10, "COMMENTED", "dev"), review(30, "COMMENTED", "kim")],
    };
    const commits = {
      totalCount: 2,
      nodes: [commit("a1", [suite(0, 1, "SUCCESS")]), commit("b2", [suite(50, 51, "SUCCESS")])],
    };
    const read = pull({ author: { login: "dev" }, timelineItems, commits });
    expect(spans(read, "review")).toEqual([
      ["review", ms(0), ms(30)],
      ["review", ms(50), null],
    ]);
    const unread = pull({ timelineItems, commits });
    expect(spans(unread, "review")).toEqual([["review", ms(0), null]]);
  });
});

describe("earlier pushes", () => {
  test("a query reads the hundred pushes before a cursor", () => {
    const query = commitsQuery("acme/app#7", "CURSOR");
    expect(query).toContain('repository(owner: "acme", name: "app")');
    expect(query).toContain('commits(last: 100, before: "CURSOR")');
  });

  test("earlier pushes go before the pushes already read", () => {
    const record = pull({
      commits: {
        totalCount: 2,
        pageInfo: { hasPreviousPage: true, startCursor: "c2" },
        nodes: [commit("b2", [])],
      },
    });
    const merged = withEarlierCommits(record, {
      totalCount: 2,
      pageInfo: { hasPreviousPage: false, startCursor: "c1" },
      nodes: [commit("a1", [])],
    });
    expect(merged.node?.commits.nodes.map((item) => item.commit.oid)).toEqual(["a1", "b2"]);
    expect(merged.node?.commits.pageInfo?.hasPreviousPage).toBe(false);
  });
});

describe("pullWork", () => {
  test("pushes and reviews are recorded work", () => {
    const record = pull({
      commits: { totalCount: 1, nodes: [commit("a1", [suite(5, 6, "SUCCESS")])] },
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [
          {
            __typename: "PullRequestReview",
            submittedAt: t(30),
            state: "APPROVED",
            author: { login: "kim" },
          },
        ],
      },
    });
    expect(pullWork(record).map((item) => [item.at, item.ref.label])).toEqual([
      [ms(0), `${record.id} opened`],
      [ms(5), `${record.id} push a1`],
      [ms(30), `${record.id} review`],
    ]);
    expect(pullWork(record).every((item) => item.ref.href === record.url)).toBe(true);
  });
});

describe("pullWaits: red team and tester cases", () => {
  const review = (minute: number, state: string, login: string, type = "User") => ({
    __typename: "PullRequestReview",
    submittedAt: t(minute),
    state,
    author: { __typename: type, login },
  });
  const reviewWaits = (record: PullRecord) =>
    pullWaits(record, ms(60))
      .filter((item) => item.state === "review")
      .map((item) => [
        item.state,
        (item.from - ms(0)) / 60_000,
        item.to === null ? null : (item.to - ms(0)) / 60_000,
      ]);

  test("a reviewer's word on a draft, then ready with no push: it waits for review from ready", () => {
    const record = pull({
      isDraft: false,
      author: { login: "avery" },
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [
          { __typename: "ConvertToDraftEvent", createdAt: t(5) },
          review(20, "CHANGES_REQUESTED", "kim"),
          { __typename: "ReadyForReviewEvent", createdAt: t(40) },
        ],
      },
    });
    expect(reviewWaits(record).at(-1)).toEqual(["review", 40, null]);
  });

  test("a bot's review comment does not end the wait for review", () => {
    const record = pull({
      author: { login: "avery" },
      timelineItems: {
        pageInfo: { hasNextPage: false },
        nodes: [review(10, "COMMENTED", "code-scanner", "Bot"), review(30, "APPROVED", "kim")],
      },
    });
    expect(reviewWaits(record)).toEqual([["review", 0, 30]]);
  });

  test("with later events not read, reviews stop at the last event read and the rest is not known", () => {
    const record = pull({
      author: { login: "avery" },
      timelineItems: {
        pageInfo: { hasNextPage: true, endCursor: "c1" },
        nodes: [
          review(10, "COMMENTED", "kim", "User"),
          { __typename: "ReadyForReviewEvent", createdAt: t(20) },
        ],
      },
    });
    const waits = pullWaits(record, ms(60));
    expect(
      waits
        .filter((item) => item.state === "review")
        .every((item) => item.to !== null && item.to <= ms(20))
    ).toBe(true);
    const unknown = waits.find((item) => item.state === "unknown");
    expect([unknown?.from, unknown?.to, unknown?.reason]).toEqual([
      ms(20),
      null,
      "GitHub returned the first 2 events of this pull request; reviews, drafts and merge queue entries after them are not read.",
    ]);
  });
});

describe("pullWaits: check runs", () => {
  const run = (
    started: number | null,
    completed: number | null,
    conclusion: string | null = "success",
    status = completed === null ? "in_progress" : "completed"
  ): CheckRun => ({
    startedAt: started === null ? null : t(started),
    completedAt: completed === null ? null : t(completed),
    status,
    conclusion: completed === null ? null : conclusion,
  });
  const read = (runs: CheckRun[]) => ({ readAt: t(1000), runs });
  const ci = (record: PullRecord) =>
    pullWaits(record, ms(1000))
      .filter((item) => item.state === "ci")
      .map((item) => [item.from, item.to, item.what]);

  test("a push with check runs runs CI for their union, each stopped at the next push; a run that never started adds none", () => {
    const record: PullRecord = {
      ...pull({
        commits: {
          totalCount: 2,
          nodes: [
            commit("a1", [suite(0, 300, "SUCCESS")]),
            commit("b2", [suite(290, 295, "SUCCESS")]),
          ],
        },
      }),
      checkRuns: {
        a1: read([
          run(0, 10),
          run(5, 20),
          run(200, 300),
          // Queued with a start time, and one with none: neither ran.
          run(30, null, null, "queued"),
          run(null, null, null, "queued"),
          run(40, 40, "skipped"),
        ]),
      },
    };
    expect(ci(record)).toEqual([
      [ms(0), ms(20), "Checks ran"],
      [ms(200), ms(295), "Checks ran"],
    ]);
  });

  test("a check run still going runs on while the pull request is open", () => {
    const going = { ...suite(10, 11, null) };
    const record: PullRecord = {
      ...pull({ commits: { totalCount: 1, nodes: [commit("a1", [going])] } }),
      checkRuns: { a1: read([run(10, 12), run(20, null)]) },
    };
    expect(ci(record)).toEqual([
      [ms(10), ms(12), "Checks ran"],
      [ms(20), null, "Checks ran"],
    ]);
  });

  test("CI from a suite span over an hour says so, with why its check runs are missing; a shorter one does not", () => {
    const record: PullRecord = {
      ...pull({
        commits: {
          totalCount: 4,
          nodes: [
            commit("a1", [suite(0, 180, "SUCCESS")]),
            commit("b2", [suite(200, 230, "SUCCESS")]),
            commit("c3", [suite(300, 500, "SUCCESS")]),
            commit("d4", [suite(600, 800, "SUCCESS")]),
          ],
        },
      }),
      checkRuns: { c3: { readAt: t(1000), error: "HTTP 502" }, d4: read([]) },
    };
    const waits = pullWaits(record, ms(1000)).filter((item) => item.state === "ci");
    expect(waits.map((item) => [item.from, item.to, item.what])).toEqual([
      [ms(0), ms(180), "Checks ran (may include idle time)"],
      [ms(200), ms(230), "Checks ran"],
      [ms(300), ms(500), "Checks ran (may include idle time)"],
      [ms(600), ms(800), "Checks ran (may include idle time)"],
    ]);
    expect(waits.map((item) => item.reason?.split(".")[0])).toEqual([
      "Push a1: its check runs were not read",
      undefined,
      "Push c3: GitHub did not return its check runs (HTTP 502)",
      "Push d4: GitHub listed no Actions check runs for it",
    ]);
    expect(waits[1]?.reason).toBeNull();
  });

  test("a failed run waits from the end of a failed check run, not the suite's later update", () => {
    const record: PullRecord = {
      ...pull({
        commits: {
          totalCount: 2,
          nodes: [
            commit("a1", [suite(0, 300, "FAILURE")]),
            commit("b2", [suite(400, 410, "SUCCESS")]),
          ],
        },
      }),
      checkRuns: { a1: read([run(0, 1, "failure"), run(240, 300, "success")]) },
    };
    const failures = (item: PullRecord) =>
      pullWaits(item, ms(1000))
        .filter((wait) => wait.state === "failed")
        .map((wait) => [wait.from, wait.to]);
    expect(failures(record)).toEqual([[ms(1), ms(400)]]);
    // With no failed check run read, the suite's last update stands.
    expect(failures({ ...record, checkRuns: { a1: read([run(0, 1, "success")]) } })).toEqual([
      [ms(300), ms(400)],
    ]);
    expect(failures({ ...record, checkRuns: undefined })).toEqual([[ms(300), ms(400)]]);
  });

  test("a failed run waits for a fix from the end of the first failed check run; a re-run shows as checks running", () => {
    const record: PullRecord = {
      ...pull({
        commits: {
          totalCount: 2,
          nodes: [
            commit("a1", [suite(0, 300, "FAILURE")]),
            commit("b2", [suite(400, 410, "SUCCESS")]),
          ],
        },
      }),
      // The job failed at 40, nobody looked until 250, and its re-run failed again at 290.
      checkRuns: { a1: read([run(0, 40, "failure"), run(250, 290, "failure")]) },
    };
    const waits = pullWaits(record, ms(1000));
    expect(
      waits.filter((wait) => wait.state === "failed").map((wait) => [wait.from, wait.to, wait.what])
    ).toEqual([[ms(40), ms(400), "A check failed, waiting for a fix"]]);
    expect(ci(record)).toEqual([
      [ms(0), ms(40), "Checks ran"],
      [ms(250), ms(290), "Checks ran"],
      [ms(400), ms(410), "Checks ran"],
    ]);
  });

  test("a push whose checks were open for over an hour in all has its check runs read, and without them may include idle time; an hour or less does neither", () => {
    const record = pull({
      commits: {
        totalCount: 3,
        nodes: [
          commit("a1", [suite(0, 60, "SUCCESS")]),
          commit("b2", [suite(100, 161, "SUCCESS")]),
          // 70 minutes from the first start to the last end, 60 of them with a check open.
          commit("c3", [suite(200, 230, "SUCCESS"), suite(240, 270, "SUCCESS")]),
        ],
      },
    });
    expect(pushesToRead(record, ms(1000))).toEqual(["b2"]);
    expect(ci(record)).toEqual([
      [ms(0), ms(60), "Checks ran"],
      [ms(100), ms(161), "Checks ran (may include idle time)"],
      [ms(200), ms(230), "Checks ran"],
      [ms(240), ms(270), "Checks ran"],
    ]);
  });

  test("a push with more groups of checks than were read is cut: one page short of GitHub's count, or 20 in an older record", () => {
    const groups = (count: number) => Array.from({ length: count }, () => suite(0, 5, "SUCCESS"));
    expect(suitesCut({ totalCount: 130, nodes: groups(100) })).toBe(true);
    expect(suitesCut({ totalCount: 100, nodes: groups(100) })).toBe(false);
    expect(suitesCut({ totalCount: 0, nodes: [] })).toBe(false);
    expect(suitesCut({ nodes: groups(20) })).toBe(true);
    expect(suitesCut({ nodes: groups(19) })).toBe(false);
  });

  test("a cut push has its check runs read however short; without them its checks are not known from the push to the next, never a span or zero", () => {
    const cut = (oid: string, at: number, totalCount?: number) => ({
      commit: {
        oid,
        committedDate: t(at),
        checkSuites: {
          totalCount,
          nodes: Array.from({ length: totalCount === undefined ? 20 : 2 }, () =>
            suite(at, at + 5, "SUCCESS")
          ),
        },
      },
    });
    const record = pull({
      commits: {
        totalCount: 3,
        nodes: [cut("a1", 0, 130), cut("b2", 100), commit("c3", [suite(200, 210, "SUCCESS")])],
      },
    });
    expect(pushesToRead(record, ms(1000))).toEqual(["a1", "b2"]);
    const waits = pullWaits(record, ms(1000));
    expect(
      waits
        .filter((item) => item.state === "unknown")
        .map((item) => [item.from, item.to, item.what, item.reason, item.hides])
    ).toEqual([
      [
        ms(0),
        ms(100),
        "Checks of acme/app#7",
        "Push a1: GitHub listed 130 groups of checks and the page read 2, and its check runs were not read, so the time its checks ran is not known.",
        "ci",
      ],
      [
        ms(100),
        ms(200),
        "Checks of acme/app#7",
        "Push b2: GitHub listed more than 20 groups of checks and the page read 20, and its check runs were not read, so the time its checks ran is not known.",
        "ci",
      ],
    ]);
    expect(ci(record)).toEqual([[ms(200), ms(210), "Checks ran"]]);

    // With its check runs read, a cut push's checks are their runs, and nothing is unknown.
    const withRuns: PullRecord = { ...record, checkRuns: { a1: read([run(1, 4)]) } };
    expect(ci(withRuns)).toEqual([
      [ms(1), ms(4), "Checks ran"],
      [ms(200), ms(210), "Checks ran"],
    ]);
    expect(
      pullWaits(withRuns, ms(1000))
        .filter((item) => item.state === "unknown")
        .map((item) => item.reason?.split(":")[0])
    ).toEqual(["Push b2"]);
  });

  // GitHub answers a query that runs past its resource limits with null in place of a push's
  // check suites, or of their list, and an error "Resource limits for this query exceeded."
  const missing = (oid: string, at: number, shape: "suites" | "list") => ({
    commit: {
      oid,
      committedDate: t(at),
      checkSuites: shape === "suites" ? null : { totalCount: 3, nodes: null },
    },
  });
  const limits = "Resource limits for this query exceeded.";

  test("a push whose check suites GitHub did not return (null, or a null list) is cut, has its check runs read, and counts them", () => {
    expect(suitesCut(null)).toBe(true);
    expect(suitesCut({ totalCount: 3, nodes: null })).toBe(true);
    const record: PullRecord = {
      ...pull({
        commits: {
          totalCount: 3,
          nodes: [
            missing("n1", 0, "suites"),
            missing("n2", 100, "list"),
            commit("c3", [suite(200, 210, "SUCCESS")]),
          ],
        },
      }),
      suitesErrors: { n1: limits, n2: limits },
    };
    expect(pushesToRead(record, ms(1000))).toEqual(["n1", "n2"]);
    // Each push stands at its commit time; work counts each push.
    expect(pullWork(record).map((item) => [item.at, item.ref.label])).toEqual([
      [ms(0), "acme/app#7 opened"],
      [ms(0), "acme/app#7 push n1"],
      [ms(100), "acme/app#7 push n2"],
      [ms(200), "acme/app#7 push c3"],
    ]);
    const withRuns: PullRecord = {
      ...record,
      checkRuns: { n1: read([run(1, 4)]), n2: read([run(101, 130)]) },
    };
    expect(pushesToRead(withRuns, ms(1000))).toEqual([]);
    expect(ci(withRuns)).toEqual([
      [ms(1), ms(4), "Checks ran"],
      [ms(101), ms(130), "Checks ran"],
      [ms(200), ms(210), "Checks ran"],
    ]);
    expect(pullWaits(withRuns, ms(1000)).filter((item) => item.state === "unknown")).toEqual([]);
  });

  test("a push whose check suites GitHub did not return and whose check runs it did not return either is not known, with GitHub's words, never zero", () => {
    const record: PullRecord = {
      ...pull({
        commits: {
          totalCount: 3,
          nodes: [
            missing("n1", 0, "suites"),
            missing("n2", 100, "list"),
            commit("c3", [suite(200, 210, "SUCCESS")]),
          ],
        },
      }),
      suitesErrors: { n1: limits },
      checkRuns: { n1: { readAt: t(1000), error: "GitHub refused it: HTTP 502" } },
    };
    expect(
      pullWaits(record, ms(1000))
        .filter((item) => item.state === "unknown")
        .map((item) => [item.from, item.to, item.what, item.reason, item.hides])
    ).toEqual([
      [
        ms(0),
        ms(100),
        "Checks of acme/app#7",
        "Push n1: GitHub returned no groups of checks for it (Resource limits for this query exceeded), and GitHub did not return its check runs (GitHub refused it: HTTP 502), so the time its checks ran is not known.",
        "ci",
      ],
      [
        ms(100),
        ms(200),
        "Checks of acme/app#7",
        "Push n2: GitHub returned no groups of checks for it, and its check runs were not read, so the time its checks ran is not known.",
        "ci",
      ],
    ]);
    expect(ci(record)).toEqual([[ms(200), ms(210), "Checks ran"]]);
  });

  test("a failed check run on a push whose check suites GitHub did not return leaves the time to the next push not known, as a re-run may have fixed it", () => {
    const record: PullRecord = {
      ...pull({
        commits: {
          totalCount: 2,
          nodes: [missing("n1", 0, "list"), commit("c2", [suite(300, 310, "SUCCESS")])],
        },
      }),
      suitesErrors: { n1: limits },
      checkRuns: { n1: read([run(1, 20, "failure"), run(1, 30), run(40, 60, "failure")]) },
    };
    const waits = pullWaits(record, ms(1000));
    expect(waits.filter((item) => item.state === "failed")).toEqual([]);
    expect(
      waits
        .filter((item) => item.state === "unknown")
        .map((item) => [item.from, item.to, item.reason, item.hides])
    ).toEqual([
      [
        ms(20),
        ms(300),
        "Push n1: a check failed, and GitHub returned no groups of checks for it (Resource limits for this query exceeded), so whether a re-run fixed it is not known.",
        "ci",
      ],
    ]);
    expect(ci(record)).toEqual([
      [ms(1), ms(30), "Checks ran"],
      [ms(40), ms(60), "Checks ran"],
      [ms(300), ms(310), "Checks ran"],
    ]);
  });

  test("a push with one of its check suites left out (null) counts as its suites not returned", () => {
    const groups = [null, suite(0, 5, "SUCCESS")];
    expect(suitesCut({ totalCount: 2, nodes: groups })).toBe(true);
    const record: PullRecord = {
      ...pull({
        commits: {
          totalCount: 2,
          nodes: [
            {
              commit: {
                oid: "h1",
                committedDate: t(0),
                checkSuites: { totalCount: 2, nodes: groups },
              },
            },
            commit("c2", [suite(300, 310, "SUCCESS")]),
          ],
        },
      }),
      suitesErrors: { h1: limits },
    };
    expect(pushesToRead(record, ms(1000))).toEqual(["h1"]);
    expect(
      pullWaits(record, ms(1000))
        .filter((item) => item.state === "unknown")
        .map((item) => [item.from, item.to, item.reason])
    ).toEqual([
      [
        ms(0),
        ms(300),
        "Push h1: GitHub returned no groups of checks for it (Resource limits for this query exceeded), and its check runs were not read, so the time its checks ran is not known.",
      ],
    ]);
  });
});

describe("partsLeftOut", () => {
  test("names the pushes or events GitHub left out: the list null, or one of them null", () => {
    const one = commit("a1", [suite(0, 5, "SUCCESS")]);
    const event = { __typename: "ReadyForReviewEvent", createdAt: t(1) };
    const events = (nodes: unknown) => ({ pageInfo: { hasNextPage: false }, nodes });
    expect(partsLeftOut(pull({ commits: { totalCount: 1, nodes: [one] } }))).toBeNull();
    expect(partsLeftOut(pull({ commits: { totalCount: 1, nodes: null } }))).toBe("pushes");
    expect(partsLeftOut(pull({ commits: { totalCount: 2, nodes: [null, one] } }))).toBe("pushes");
    expect(partsLeftOut(pull({ commits: { totalCount: 1, nodes: [{ commit: null }] } }))).toBe(
      "pushes"
    );
    expect(partsLeftOut(pull({ timelineItems: events(null) }))).toBe("events");
    expect(partsLeftOut(pull({ timelineItems: events([event, null]) }))).toBe("events");
    expect(partsLeftOut(pull({ timelineItems: events([event]) }))).toBeNull();
    expect(partsLeftOut(parsePull("acme/app#7", null, "gone"))).toBeNull();
  });
});

describe("pullStandstill", () => {
  const own = (overrides: Record<string, unknown>) =>
    pull({ author: { login: "sam" }, ...overrides });
  const review = (minute: number, state: string, kind = "User") => ({
    __typename: "PullRequestReview",
    submittedAt: t(minute),
    state,
    author: { login: kind === "Bot" ? "ci-bot" : "avery", __typename: kind },
  });
  const events = (nodes: unknown[], hasNextPage = false) => ({
    pageInfo: { hasNextPage },
    nodes,
  });

  test("the longest is from the last review to the next push: a bot account's approval counts, a draft does not end it, nor a code scanner's comment", () => {
    const found = pullStandstill(
      own({
        commits: {
          totalCount: 2,
          nodes: [
            commit("c1", [suite(10, 15, "SUCCESS")]),
            commit("c2", [suite(200, 205, "SUCCESS")]),
          ],
        },
        timelineItems: events([
          // Agents' reviews come from bot accounts.
          review(20, "APPROVED", "Bot"),
          { __typename: "ConvertToDraftEvent", createdAt: t(30) },
          review(40, "COMMENTED", "Bot"),
          review(210, "COMMENTED"),
        ]),
      }),
      ms(300)
    );
    expect(found).toEqual({
      longest: { from: ms(20), to: ms(200), open: false, after: "an approval" },
      pushesFrom: null,
    });
  });

  test("with earlier commits left out, none before the first push read counts, and push times read apart reach them", () => {
    const record = own({
      commits: { totalCount: 5, nodes: [commit("c5", [suite(200, 205, "SUCCESS")])] },
      timelineItems: events([review(20, "APPROVED"), review(210, "COMMENTED")]),
    });
    // From the commits alone the approval's 180 minutes are not known: pushes before 200 are not read.
    expect(pullStandstill(record, ms(300))).toEqual({
      longest: { from: ms(210), to: ms(300), open: true, after: "a review" },
      pushesFrom: ms(200),
    });
    expect(pullStandstill(record, ms(300), { times: [ms(10), ms(150)], complete: true })).toEqual({
      longest: { from: ms(20), to: ms(150), open: false, after: "an approval" },
      pushesFrom: null,
    });
    // Runs that do not reach back (GitHub listed more): pushes before the earliest run read are not known.
    expect(pullStandstill(record, ms(300), { times: [ms(150)], complete: false })).toEqual({
      longest: { from: ms(210), to: ms(300), open: true, after: "a review" },
      pushesFrom: ms(150),
    });
  });

  test("only the time in which an issue named it counts", () => {
    const record = own({
      commits: {
        totalCount: 2,
        nodes: [
          commit("c1", [suite(10, 15, "SUCCESS")]),
          commit("c2", [suite(200, 205, "SUCCESS")]),
        ],
      },
      timelineItems: events([review(20, "APPROVED")]),
    });
    expect(
      pullStandstill(record, ms(300), null, [{ from: ms(100), to: ms(180) }])?.longest
    ).toEqual({
      from: ms(100),
      to: ms(180),
      open: false,
      after: "the issue named it",
    });
    expect(pullStandstill(record, ms(300), null, [{ from: ms(250), to: null }])?.longest).toEqual({
      from: ms(250),
      to: ms(300),
      open: true,
      after: "the issue named it",
    });
    expect(pullStandstill(record, ms(300), null, [])?.longest).toBeNull();
  });

  test("it ends at the merge, and with later events not read none past the last event read counts", () => {
    const merged = own({
      mergedAt: t(100),
      closedAt: t(100),
      commits: { totalCount: 1, nodes: [commit("c1", [suite(5, 8, "SUCCESS")])] },
      timelineItems: events([
        review(20, "APPROVED"),
        { __typename: "MergedEvent", createdAt: t(100) },
      ]),
    });
    expect(pullStandstill(merged, ms(300))?.longest).toEqual({
      from: ms(20),
      to: ms(100),
      open: false,
      after: "an approval",
    });
    const cut = own({
      commits: { totalCount: 1, nodes: [commit("c1", [suite(5, 8, "SUCCESS")])] },
      timelineItems: events([review(20, "APPROVED")], true),
    });
    expect(pullStandstill(cut, ms(300))?.longest).toEqual({
      from: ms(5),
      to: ms(20),
      open: false,
      after: "a push",
    });
  });
});
