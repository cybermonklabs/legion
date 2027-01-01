import { describe, expect, test } from "bun:test";
import { issueRowsSchema } from "../../../shared/issue-rows";
import type { CommentText } from "./comments";
import type { IssueRecord } from "./dispatch";
import { type PullRecord, parsePull } from "./github";
import { issueRows } from "./rows";
import {
  hiddenNames,
  namedRepositories,
  type ReadRecords,
  slugOf,
  textShown,
  type Visibility,
  visibleInputs,
} from "./visible";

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

describe("visibleInputs: names in any form", () => {
  const hidden = { projects: new Set(["PRIV"]), repositories: new Set(["secret/repo"]) };
  // Fails if a form of a hidden key or repository passes as shown. The controls: shown names in
  // the same forms pass, and so do words that only look like keys.
  test("a text that names a hidden key or repository in any form is not shown", () => {
    for (const text of [
      "Follow-up to PRIV-2_notes",
      "Fix from xPRIV-2",
      "PRIV-2a regression",
      "priv-2 cleanup",
      "port-priv-2-notes-md",
      "Port repo#2 to the new API",
      "Clone git@github.com:secret/repo.git",
      "Read raw.githubusercontent.com/secret/repo/main/x",
      "Mirror secret/repo into acme/app",
      "Mirror Secret/Repo into acme/app",
      "Clone git@github.com:other/thing.git",
    ])
      expect([text, textShown(shown, text, hidden)]).toEqual([text, false]);
    // A key in capitals of a project the records do not name is found in any word too.
    for (const text of [
      "Follow-up to OTHER-2_notes",
      "Fix from xOTHER-2",
      "OTHER-2a regression",
      "Fix from v2OTHER-5",
    ])
      expect([text, textShown(shown, text)]).toEqual([text, false]);
    // A hidden project's key alone, in capitals, as a Legion controller's title has it.
    for (const text of ["Legion controller · PRIV", "PRIV board", "(PRIV)"])
      expect([text, textShown(shown, text, hidden)]).toEqual([text, false]);
    for (const text of ["PRIVATE notes", "a priv word", "Legion controller · PUB"])
      expect([text, textShown(shown, text, hidden)]).toEqual([text, true]);
    for (const text of [
      "Follow-up to PUB-2_notes",
      "pub-2 cleanup",
      "Port app#2 to the new API",
      "Clone git@github.com:acme/app.git",
      "Mirror acme/app",
      "p-9410-goal-context",
      "Use UTF8 and a repository",
    ])
      expect([text, textShown(shown, text, hidden)]).toEqual([text, true]);
  });

  // Fails if the read's hidden names miss a project or repository the records name, or if a
  // repository the records name is not asked about.
  test("the hidden names are those the records name that are not shown", () => {
    expect(hiddenNames(records(), shown)).toEqual({
      projects: new Set(["PRIV"]),
      repositories: new Set(["secret/repo"]),
    });
    expect(namedRepositories(records())).toEqual(["acme/app", "secret/repo"]);
  });

  // Fails if a project or repository that only the records' words name is not a hidden name, so
  // that its other forms show elsewhere, or if such a repository is not asked about.
  test("the projects and repositories the records' words name are hidden names too", () => {
    const input = records();
    const root = input.issues.get("PUB-1") as IssueRecord;
    const issues = new Map(input.issues);
    issues.set("PUB-1", {
      ...root,
      title: "Move github.com/acme/other after ZED-9",
      sessions: [{ id: s(1), times: [h(1), h(2)], title: "Port acme/third#3" }],
      artifacts: [
        { slug: "zed-9-review-md", title: "zed-9 review.md", at: h(2), ref: ref("z"), by: null },
        { slug: "other-5-notes", title: "other#5 notes", at: h(2), ref: ref("o"), by: null },
      ],
    });
    const changed = { ...input, issues };
    expect(hiddenNames(changed, shown)).toEqual({
      projects: new Set(["PRIV", "ZED"]),
      repositories: new Set(["secret/repo", "acme/other", "acme/third"]),
    });
    expect(namedRepositories(changed)).toEqual([
      "acme/app",
      "acme/other",
      "acme/third",
      "secret/repo",
    ]);
    const documents = visibleInputs(changed, shown).issues.get("PUB-1")?.artifacts ?? [];
    expect(documents.map((artifact) => artifact.title)).toEqual(["A document", "A document"]);
    // The control: with the title naming neither, both documents show as they are.
    issues.set("PUB-1", { ...(issues.get("PUB-1") as IssueRecord), title: "Title of PUB-1" });
    const plain = visibleInputs({ ...input, issues }, shown).issues.get("PUB-1")?.artifacts ?? [];
    expect(plain.map((artifact) => artifact.title)).toEqual(["zed-9 review.md", "other#5 notes"]);
  });

  // Fails if a document whose title or slug names something hidden keeps its slug in the key or
  // the link, or if two such documents get one key.
  test("a document that names something hidden is a numbered document of its issue, linked to the issue", () => {
    const input = records();
    const sub = input.issues.get("PUB-4") as IssueRecord;
    const issues = new Map(input.issues);
    issues.set("PUB-4", {
      ...sub,
      artifacts: [
        ...(sub.artifacts ?? []),
        {
          slug: "notes-on-secret-repo-2",
          title: "Notes on secret/repo#2",
          at: h(7),
          ref: ref("PUB-4/artifacts/notes-on-secret-repo-2"),
          by: null,
        },
        {
          slug: "priv-2-notes-md",
          title: "priv-2-notes-md",
          at: h(8),
          ref: ref("PUB-4/artifacts/priv-2-notes-md"),
          by: null,
        },
      ],
    });
    const changed = { ...input, issues };
    const rows = rowsOf(visibleInputs(changed, shown)).rows.filter(
      (row) => row.kind === "document"
    );
    expect(rows.map((row) => [row.key, row.label, row.link])).toEqual([
      ["PUB-4/log-md", "log.md", "https://dispatch.example.test/log"],
      ["PUB-4/plan-md", "plan.md", "https://dispatch.example.test/plan"],
      ["PUB-4/document#3", "A document", "https://dispatch.example.test/PUB-4"],
      ["PUB-4/document#4", "A document", "https://dispatch.example.test/PUB-4"],
    ]);
    // The control: unfiltered, the slugs are in the rows.
    const all = JSON.stringify(rowsOf(changed));
    for (const word of ["notes-on-secret-repo-2", "priv-2-notes-md"]) expect(all).toContain(word);
  });

  // Fails if a renamed document's slug, which Dispatch keeps, names a hidden repository or project
  // in the slug's form and reaches the key or link. The controls: shown names in the same form stay.
  test("a renamed document keeps its slug, so a slug that names something hidden in its own form is hidden", () => {
    const input = records();
    const root = input.issues.get("PUB-1") as IssueRecord;
    const issues = new Map(input.issues);
    const document = (slug: string, title: string) => ({
      slug,
      title,
      at: h(2),
      ref: ref(`PUB-1/artifacts/${slug}`),
      by: null,
    });
    issues.set("PUB-1", {
      ...root,
      artifacts: [
        document(slugOf("Notes on secret/repo#2"), "Port notes.md"),
        document(slugOf("repo#2 notes"), "Notes.md"),
        document(slugOf("PRIV board"), "Board.md"),
        // The repository with no number: only the `owner-name` form finds it.
        document(slugOf("Move secret/repo"), "Move.md"),
        document(slugOf("Notes on acme/app#2"), "App notes.md"),
        document(slugOf("private notes"), "Private notes.md"),
        document(slugOf("Move acme/app"), "Move app.md"),
      ],
    });
    expect(slugOf("Notes on secret/repo#2")).toBe("notes-on-secret-repo-2");
    const changed = { ...input, issues };
    const rows = rowsOf(visibleInputs(changed, shown)).rows.filter(
      (row) => row.kind === "document" && row.key.startsWith("PUB-1/")
    );
    expect(rows.map((row) => row.key)).toEqual([
      "PUB-1/document#1",
      "PUB-1/document#2",
      "PUB-1/document#3",
      "PUB-1/document#4",
      "PUB-1/notes-on-acme-app-2",
      "PUB-1/private-notes",
      "PUB-1/move-acme-app",
    ]);
    const text = JSON.stringify(rows);
    for (const word of ["secret", "repo-2", "priv-board"]) expect(text).not.toContain(word);
  });

  // Fails if a session's host, or a document author's host, that names something hidden reaches
  // the rows.
  test("a session's host that names something hidden is left out", () => {
    const input = records();
    const root = input.issues.get("PUB-1") as IssueRecord;
    const issues = new Map(input.issues);
    issues.set("PUB-1", {
      ...root,
      sessions: [
        { id: s(1), times: [h(1), h(2)], host: "PRIV-2-box", title: "Legion tester · PUB-1" },
      ],
      artifacts: [
        {
          slug: "plan-md",
          title: "plan.md",
          at: h(2),
          ref: ref("plan"),
          by: { session: s(1), host: "PRIV-2-box", title: "Legion tester · PUB-1" },
        },
      ],
    });
    const changed = { ...input, issues };
    const author = (records: ReadRecords) => records.issues.get("PUB-1")?.artifacts?.[0]?.by;
    expect(author(visibleInputs(changed, shown))).toEqual({
      session: s(1),
      host: null,
      title: "Legion tester · PUB-1",
    });
    expect(author(changed)?.host).toBe("PRIV-2-box");
    const link = (records: ReadRecords) =>
      issueRowsSchema
        .parse(
          issueRows({
            ...records,
            sessionLink: ({ id, host }) => `/timeline?session=${id}&host=${host ?? ""}`,
          })
        )
        .rows.find((row) => row.key === s(1))?.link;
    expect(link(visibleInputs(changed, shown))).toBe(`/timeline?session=${s(1)}&host=`);
    expect(link(changed)).toBe(`/timeline?session=${s(1)}&host=PRIV-2-box`);
  });

  // Fails if a deploy of a program that runs a hidden project's work is shown, or a deploy's link
  // to a hidden repository's run reaches the rows.
  test("a deploy of a program named for a hidden project is left out, and a link to a hidden repository gives way to the commit's", () => {
    const deploy = (program: string, href = "https://deploys/1") => ({
      program,
      commit: "a".repeat(40),
      at: h(8),
      href,
    });
    const input = {
      ...records(),
      deploys: [
        deploy("legion-priv"),
        deploy("legion-pub"),
        deploy("app"),
        deploy("app", "https://github.com/secret/repo/actions/runs/1"),
        deploy("app", "https://github.com/acme/app/actions/runs/2"),
      ],
    };
    const visible = visibleInputs(input, shown);
    expect(visible.deploys?.map((item) => [item.program, item.href])).toEqual([
      ["legion-pub", "https://deploys/1"],
      ["app", "https://deploys/1"],
      ["app", `https://github.com/acme/app/commit/${"a".repeat(40)}`],
      ["app", "https://github.com/acme/app/actions/runs/2"],
    ]);
    expect(JSON.stringify(rowsOf(visible))).not.toContain("secret");
    // The controls: with every project shown, each deploy shows; with everything shown, each link.
    expect(visibleInputs(input, { ...shown, projects: null }).deploys).toHaveLength(5);
    expect(JSON.stringify(rowsOf(input))).toContain("github.com/secret/repo/actions/runs/1");
  });

  // Fails if a plan task id or milestone id that names something hidden is sent as a parent or a
  // parents key.
  test("a plan task id or milestone id that names something hidden gives way to its place", () => {
    const input = records();
    const milestones = input.milestones as NonNullable<typeof input.milestones>;
    // Session 5 works on PUB-3, the task's issue, so the task is its span's parent.
    const issues = new Map(input.issues);
    issues.set("PUB-3", {
      ...(issues.get("PUB-3") as IssueRecord),
      sessions: [{ id: s(5), times: [h(3)] }],
    });
    const changed = {
      ...input,
      issues,
      tasks: [{ key: "port-PRIV-2", pulls: [], branches: [], issues: ["PUB-3"], current: false }],
      milestones: {
        ...milestones,
        items: milestones.items.map((item) =>
          item.id === "m2" ? { ...item, id: "priv-2-done" } : item
        ),
      },
    };
    const visible = visibleInputs(changed, shown);
    expect(visible.tasks.map((task) => task.key)).toEqual(["task#1"]);
    expect(visible.milestones?.items.map((item) => [item.id, item.name])).toEqual([
      ["m1", "First"],
      ["milestone#2", "Second"],
    ]);
    const rows = rowsOf(visible);
    expect(rows.parents["task#1"]).toBe("task#1, a task of an earlier version of the plan");
    expect(JSON.stringify(rows).toLowerCase()).not.toContain("priv");
    // The control: unfiltered, the task's id is a parent.
    expect(rowsOf(changed).parents["port-PRIV-2"]).toBeDefined();
  });

  // Fails if an unknown about a shown thing is dropped whole for its reason, if one about a hidden
  // issue that was not read leaves no word that issues under it are missing, or if a repository
  // left out is not said to be.
  test("unknowns keep what they are about, and fixed words say what was left out", () => {
    const input = {
      ...records(),
      unknowns: [
        { what: "The comments of PUB-1", reason: "Dispatch refused: it cites PRIV-2" },
        { what: "Issue PRIV-9", reason: "Dispatch did not return it: 502" },
      ],
    };
    const missing = visibleInputs(input, shown).unknowns;
    expect(missing).toEqual([
      {
        what: "The comments of PUB-1",
        reason: "Not read, for a reason that names what Activity does not show.",
      },
      {
        what: "Issues under an issue Activity does not show",
        reason: "That issue was not read, so the issues under it are not in the rows.",
      },
      {
        what: "Records of repositories Activity does not show",
        reason:
          "A repository's pull requests, checks, deploys and milestone changes show only where the store shows a workflow run of it; the others are left out and not counted.",
      },
    ]);
    // The control: everything shown keeps both as they are, and adds no words.
    expect(visibleInputs(input, { projects: null, repositories: null }).unknowns).toEqual(
      input.unknowns
    );
  });

  // Fails if the fixed words about repositories left out say that only an issue left out named
  // one: that tells the reader something of the issues left out.
  test("the words about repositories left out come from the records the reader sees", () => {
    const only = (rootPulls: string[]): ReadRecords => ({
      ...records(),
      issues: new Map([
        ["PUB-1", issue("PUB-1", { children: ["PRIV-2"], pulls: rootPulls.map(link) })],
        ["PRIV-2", issue("PRIV-2", { parent: "PUB-1", pulls: [link("secret/repo#7")] })],
      ]),
      pulls: new Map([["secret/repo#7", pull("secret/repo#7")]]),
      texts: [],
      tasks: [],
      milestones: null,
      unknowns: [],
    });
    const words = (input: ReadRecords) =>
      (visibleInputs(input, shown).unknowns ?? []).map((item) => item.what);
    expect(words(only([]))).not.toContain("Records of repositories Activity does not show");
    // The control: the shown root names it too.
    expect(words(only(["secret/repo#7"]))).toContain(
      "Records of repositories Activity does not show"
    );
  });

  // Fails if a session's title from its events that names something hidden reaches the rows, or a
  // service whose id names a hidden project is listed.
  test("session titles from events and service ids that name something hidden are left out", () => {
    const input = records();
    const root = input.issues.get("PUB-1") as IssueRecord;
    const issues = new Map(input.issues);
    issues.set("PUB-1", {
      ...root,
      sessions: [
        { id: s(1), times: [h(1), h(2)], host: "box-a", title: "Legion implementer · port priv-2" },
        { id: "legion-daemon:PRIV", times: [h(1)] },
        { id: "legion-daemon:PUB", times: [h(1)] },
      ],
    });
    const changed = { ...input, issues };
    const rows = rowsOf(visibleInputs(changed, shown));
    const text = JSON.stringify(rows).toLowerCase();
    expect(text).not.toContain("priv");
    expect(rows.missing).toContainEqual({
      what: "1 services that wrote records",
      reason: "Not agent sessions, so no row: legion-daemon:PUB.",
    });
    expect(JSON.stringify(rowsOf(changed)).toLowerCase()).toContain("port priv-2");
  });

  // Fails if a session's transcript hours on a hidden issue are counted.
  test("a transcript span that holds only work on a hidden issue is left out", () => {
    const input = {
      ...records(),
      sessionSpans: new Map([
        [
          s(1),
          [
            {
              from: new Date(h(1)).toISOString(),
              to: new Date(h(2)).toISOString(),
              state: "active" as const,
            },
            {
              from: new Date(h(2.5)).toISOString(),
              to: new Date(h(3.5)).toISOString(),
              state: "active" as const,
            },
            {
              from: new Date(h(3.6)).toISOString(),
              to: new Date(h(3.9)).toISOString(),
              state: "active" as const,
            },
          ],
        ],
      ]),
    };
    // Session 1 wrote on PUB-1 at h1 and h2 and on PRIV-2 at h3: the second span holds only the
    // PRIV-2 record, and the third holds none, after it.
    expect(rowsOf(visibleInputs(input, shown)).attribution.active_hours).toBe(1);
    expect(rowsOf(input).attribution.active_hours).toBe(2.3);
  });

  // Fails if a transcript span that holds work on a shown issue and then on a hidden one counts
  // the hidden hours, or if the words about sessions with no spans of their own say that their
  // messages were not read when they were.
  test("a transcript span is cut where its work turns to a hidden issue", () => {
    const spans = (to: string | null) =>
      new Map([[s(1), [{ from: new Date(h(1)).toISOString(), to, state: "active" as const }]]]);
    // Session 1 wrote on PUB-1 at h1 and h2, and on PRIV-2 at h3.
    const closed = { ...records(), sessionSpans: spans(new Date(h(6)).toISOString()) };
    const kept = visibleInputs(closed, shown).sessionSpans?.get(s(1));
    expect(kept).toEqual([
      { from: new Date(h(1)).toISOString(), to: new Date(h(3)).toISOString(), state: "active" },
    ]);
    expect(rowsOf(visibleInputs(closed, shown)).attribution.active_hours).toBe(2);
    expect(rowsOf(closed).attribution.active_hours).toBe(5);
    // A span still open ends where the hidden work starts, too.
    const open = { ...records(), sessionSpans: spans(null) };
    expect(visibleInputs(open, shown).sessionSpans?.get(s(1))).toEqual(kept);
    // A session whose spans were all on hidden work has its records' spans, and the words allow
    // that its messages were read.
    const hiddenOnly = {
      ...records(),
      sessionSpans: new Map([
        [
          s(1),
          [
            {
              from: new Date(h(2.5)).toISOString(),
              to: new Date(h(3.5)).toISOString(),
              state: "active" as const,
            },
          ],
        ],
      ]),
    };
    expect(visibleInputs(hiddenOnly, shown).sessionSpans?.has(s(1))).toBe(false);
    const words = rowsOf(visibleInputs(hiddenOnly, shown)).missing.find((item) =>
      item.what.includes("were active or idle")
    )?.reason;
    expect(words).toStartWith("No span of their own messages falls on the issues shown:");
    // The words say that the session's messages were not read only as one of two cases.
    expect(words).not.toContain("Their own messages were not read");
  });
});
