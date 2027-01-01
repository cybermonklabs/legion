import { describe, expect, test } from "bun:test";
import { issueRowsSchema } from "../../../shared/issue-rows";
import type { CommentText } from "./comments";
import type { IssueRecord } from "./dispatch";
import { type PullRecord, parsePull } from "./github";
import { issueRows } from "./rows";
import { type ReadRecords, textShown, type Visibility, visibleInputs } from "./visible";

const hour = 3_600_000;
const t0 = Date.UTC(2026, 0, 1);
const h = (hours: number) => t0 + hours * hour;
const ref = (label: string) => ({ label, href: `https://dispatch.example.test/${label}` });
const s = (n: number) => `00000000-0000-4000-8000-00000000000${n}`;
const link = (id: string) => ({ id, linkedAt: h(0), links: [{ from: h(0), to: null }] });

function issue(key: string, overrides: Partial<IssueRecord> = {}): IssueRecord {
  return {
    key,
    title: `Title of ${key}`,
    parent: null,
    assignee: null,
    status: "in_progress",
    createdAt: h(0),
    ref: ref(key),
    closes: [],
    statusChanges: [],
    asks: [],
    assignees: [],
    versions: [],
    approvals: [],
    comments: [],
    work: [],
    pulls: [],
    children: [],
    sessions: [],
    claims: [],
    ...overrides,
  };
}
const pull = (id: string): PullRecord =>
  parsePull(id, {
    number: Number(id.split("#")[1]),
    title: `Change ${id}`,
    url: `https://github.com/${id.replace("#", "/pull/")}`,
    state: "MERGED",
    isDraft: false,
    createdAt: new Date(h(0)).toISOString(),
    mergedAt: new Date(h(9)).toISOString(),
    closedAt: new Date(h(9)).toISOString(),
    headRefName: `branch-${id.split("#")[1]}`,
    commits: {
      totalCount: 1,
      nodes: [
        {
          commit: {
            oid: `oid-${id}`,
            committedDate: new Date(h(1)).toISOString(),
            checkSuites: {
              totalCount: 1,
              nodes: [
                {
                  createdAt: new Date(h(1)).toISOString(),
                  updatedAt: new Date(h(2)).toISOString(),
                  status: "COMPLETED",
                  conclusion: "SUCCESS",
                  app: { slug: "github-actions" },
                  workflowRun: null,
                },
              ],
            },
          },
        },
      ],
    },
    timelineItems: { pageInfo: { hasNextPage: false }, nodes: [] },
  });
const text = (by: string, on: string, at: number, pulls: string[], cites: string[] = []) =>
  ({
    id: `${by}-${at}`,
    issue: on,
    at: h(at),
    by,
    byKind: "session",
    ref: ref(`comment-${by}-${at}`),
    pulls,
    cites,
    words: "A comment.",
  }) satisfies CommentText;

// PUB is shown and PRIV is not; acme/app is shown and secret/repo is not. PRIV-2 sits between the
// root and PUB-4. Session 2 wrote only on PRIV-2; session 3's title names PRIV-2.
function records(): ReadRecords & { now: number } {
  return {
    root: "PUB-1",
    now: h(10),
    issues: new Map([
      [
        "PUB-1",
        issue("PUB-1", {
          repository: "acme/app",
          children: ["PRIV-2", "PUB-3"],
          childJoins: [
            { key: "PRIV-2", at: h(0) },
            { key: "PUB-3", at: h(0) },
          ],
          pulls: [link("acme/app#1"), link("secret/repo#2"), link("acme/app#6")],
          sessions: [{ id: s(1), times: [h(1), h(2)] }],
        }),
      ],
      [
        "PRIV-2",
        issue("PRIV-2", {
          parent: "PUB-1",
          children: ["PUB-4"],
          pulls: [link("acme/app#5")],
          sessions: [
            { id: s(1), times: [h(3)] },
            { id: s(2), times: [h(4), h(5)] },
          ],
          artifacts: [
            { slug: "secret-md", title: "secret.md", at: h(4), ref: ref("secret"), by: null },
          ],
        }),
      ],
      ["PUB-3", issue("PUB-3", { parent: "PUB-1" })],
      [
        "PUB-4",
        issue("PUB-4", {
          parent: "PRIV-2",
          sessions: [{ id: s(3), times: [h(6)] }],
          artifacts: [
            {
              slug: "log-md",
              title: "log.md",
              at: h(6),
              ref: ref("log"),
              by: { session: s(3), host: "box-a", title: "Legion implementer · PRIV-2" },
            },
            {
              slug: "plan-md",
              title: "plan.md",
              at: h(7),
              ref: ref("plan"),
              by: { session: s(4), host: "box-a", title: "Legion tester · PUB-4" },
            },
          ],
        }),
      ],
    ]),
    pulls: new Map(
      ["acme/app#1", "secret/repo#2", "acme/app#5"].map((id) => [id, pull(id)] as const)
    ),
    texts: [
      text(
        s(1),
        "PUB-1",
        2,
        ["acme/app#1", "secret/repo#2"],
        ["PRIV-2/comment/x", "PUB-3/comment/y"]
      ),
      text(s(2), "PRIV-2", 5, ["acme/app#5"]),
    ],
    tasks: [
      {
        key: "task-a",
        pulls: ["acme/app#1", "secret/repo#2"],
        branches: [],
        issues: ["PUB-3", "PRIV-2"],
      },
    ],
    milestones: {
      asOf: new Date(h(10)).toISOString(),
      source: ref("milestones"),
      items: [
        {
          id: "m1",
          name: "First",
          status: "done",
          startedAt: null,
          doneAt: new Date(h(9)).toISOString(),
          ref: { label: "#2", href: "https://github.com/secret/repo/pull/2" },
        },
        {
          id: "m2",
          name: "Second",
          status: "done",
          startedAt: null,
          doneAt: new Date(h(9)).toISOString(),
          ref: { label: "#1", href: "https://github.com/acme/app/pull/1" },
        },
      ],
    },
    deploys: [{ program: "app", commit: "a".repeat(40), at: h(8), href: "https://deploys/1" }],
    unknowns: [
      { what: "The comments of PRIV-2", reason: "Dispatch refused." },
      { what: "The checks of acme/app#6", reason: "Not read: secret/repo#2 came first." },
      { what: "Production deploys", reason: "Dispatch refused." },
    ],
  };
}
const shown: Visibility = {
  projects: new Set(["PUB"]),
  repositories: new Set(["acme/app"]),
};
const rowsOf = (input: ReturnType<typeof records>) =>
  issueRowsSchema.parse(
    issueRows({ ...input, sessionLink: ({ id }) => `/timeline?session=${id}` })
  );

describe("visibleInputs", () => {
  // Fails if any record of a project or repository not shown reaches the rows: an issue key, its
  // title, a document, a pull request, a session only on it, or a title or note that names it.
  // The control builds the same records unfiltered and finds each of them.
  test("the rows of a tree hold nothing of a project or repository not shown", () => {
    const hidden = ["PRIV-", "secret/repo", "secret.md", "acme/app#5", s(2)];
    const all = JSON.stringify(rowsOf(records()));
    for (const word of hidden) expect(all).toContain(word);
    const visible = JSON.stringify(rowsOf(visibleInputs(records(), shown)));
    for (const word of hidden) expect(visible).not.toContain(word);
  });

  // Fails if what was left out is counted: as a session, a span, a pull request not read, or an
  // entry of the missing list.
  test("what is left out is not counted", () => {
    const all = rowsOf(records());
    const visible = rowsOf(visibleInputs(records(), shown));
    // Session 4 wrote no record, so it is no row in either.
    expect(all.attribution.agent_sessions).toBe(3);
    expect(visible.attribution.agent_sessions).toBe(2);
    expect(visible.rows.filter((row) => row.kind === "ci").map((row) => row.key)).toEqual([
      "ci:acme/app#1",
    ]);
    const missing = JSON.stringify(visible.missing);
    expect(missing).not.toContain("PRIV");
    expect(missing).not.toContain("secret");
    expect(visible.missing.map((item) => item.what)).toContain("Production deploys");
    // acme/app#6 is linked and not read: that is counted, as it is shown.
    expect(missing).toContain("acme/app#6");
  });

  // Fails if a shown issue under one not shown loses its place in the tree, or the tree keeps a
  // key not shown.
  test("a shown issue under one not shown hangs from the nearest shown issue above it", () => {
    const { issues } = visibleInputs(records(), shown);
    expect([...issues.keys()]).toEqual(["PUB-1", "PUB-3", "PUB-4"]);
    expect(issues.get("PUB-1")?.children).toEqual(["PUB-4", "PUB-3"]);
    expect(issues.get("PUB-1")?.childJoins).toEqual([{ key: "PUB-3", at: h(0) }]);
    expect(issues.get("PUB-4")?.parent).toBe("PUB-1");
    expect(issues.get("PUB-1")?.pulls.map((item) => item.id)).toEqual(["acme/app#1", "acme/app#6"]);
  });

  // Fails if a session title that names nothing hidden is dropped, or one that does is kept.
  test("a session's title shows only when it names nothing left out", () => {
    const artifacts = visibleInputs(records(), shown).issues.get("PUB-4")?.artifacts ?? [];
    expect(artifacts.map((artifact) => artifact.by?.title)).toEqual([
      null,
      "Legion tester · PUB-4",
    ]);
    expect(textShown(shown, "Work on PUB-1 and acme/app#1")).toBe(true);
    expect(textShown(shown, "Work on PRIV-9")).toBe(false);
    expect(textShown(shown, "See secret/repo#4")).toBe(false);
    expect(textShown(shown, "See https://github.com/secret/repo/pull/4")).toBe(false);
    expect(textShown(shown, "See https://github.com/acme/app/pull/4")).toBe(true);
  });

  // Fails if an issue title, document title or milestone name that names something left out
  // reaches the rows, or one that names nothing left out is changed.
  test("titles and names that name something left out give way to a key, a word or an id", () => {
    const input = records();
    const root = input.issues.get("PUB-1") as IssueRecord;
    const sub = input.issues.get("PUB-4") as IssueRecord;
    const issues = new Map(input.issues);
    issues.set("PUB-1", { ...root, title: "Port the PRIV-2 fix" });
    issues.set("PUB-4", {
      ...sub,
      title: "Test the PRIV-2 fix",
      artifacts: [
        ...(sub.artifacts ?? []),
        {
          slug: "notes-md",
          title: "Notes on secret/repo#2",
          at: h(7),
          ref: ref("notes"),
          by: null,
        },
      ],
    });
    const milestones = input.milestones as NonNullable<typeof input.milestones>;
    const changed = {
      ...input,
      issues,
      milestones: {
        ...milestones,
        items: milestones.items.map((item) =>
          item.id === "m2" ? { ...item, name: "After PRIV-2" } : item
        ),
      },
    };
    const visible = visibleInputs(changed, shown);
    expect(visible.issues.get("PUB-1")?.title).toBe("PUB-1");
    expect(visible.issues.get("PUB-4")?.title).toBe("PUB-4");
    expect(visible.issues.get("PUB-3")?.title).toBe("Title of PUB-3");
    expect(visible.issues.get("PUB-4")?.artifacts?.map((artifact) => artifact.title)).toEqual([
      "log.md",
      "plan.md",
      "A document",
    ]);
    expect(visible.milestones?.items.map((item) => item.name)).toEqual(["First", "m2"]);
    const text = JSON.stringify(rowsOf(visible));
    for (const word of ["PRIV", "secret"]) expect(text).not.toContain(word);
    // The issue's own label gives its key, where its title named something left out.
    expect(rowsOf(visible).parents["PUB-4"]).toBe("PUB-4: PUB-4");
    // The control: the same records, all shown, hold the document's title.
    expect(JSON.stringify(rowsOf(changed))).toContain("Notes on secret/repo#2");
  });

  // Fails if a comment, task, milestone or deploy keeps what is not shown, or a shown root
  // repository's deploys are dropped.
  test("comments, tasks, milestones and deploys keep only what is shown", () => {
    const input = visibleInputs(records(), shown);
    expect(input.texts).toEqual([text(s(1), "PUB-1", 2, ["acme/app#1"], ["PUB-3/comment/y"])]);
    expect(input.tasks).toEqual([
      { key: "task-a", pulls: ["acme/app#1"], branches: [], issues: ["PUB-3"] },
    ]);
    expect(input.milestones?.items.map((item) => item.ref?.label ?? null)).toEqual([null, "#1"]);
    expect(input.deploys).toHaveLength(1);
    const hiddenRepository = visibleInputs(records(), { ...shown, repositories: new Set() });
    expect(hiddenRepository.deploys).toEqual([]);
    expect(visibleInputs(records(), { projects: null, repositories: null })).toEqual(records());
  });
});
