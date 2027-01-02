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
  const hidden = {
    projects: new Set(["PRIV"]),
    wordProjects: new Set<string>(),
    repositories: new Set(["secret/repo"]),
  };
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
    // A key in any case right after a letter is another word: `data-1` names no hidden project A.
    const a = { ...hidden, projects: new Set(["A"]), repositories: new Set<string>() };
    for (const text of ["host data-1", "beta-2 notes", "Plan the reader"])
      expect([text, textShown(shown, text, a)]).toEqual([text, true]);
    for (const text of ["a-1 notes", "v2a-1", "port-a-1-md", "A board"])
      expect([text, textShown(shown, text, a)]).toEqual([text, false]);
  });

  // Fails if the read's hidden names miss a project or repository the records name, or if a
  // repository the records name is not asked about.
  test("the hidden names are those the records name that are not shown", () => {
    expect(hiddenNames(records(), shown)).toEqual({
      projects: new Set(["PRIV"]),
      wordProjects: new Set(),
      repositories: new Set(["secret/repo"]),
    });
    expect(namedRepositories(records())).toEqual(["acme/app", "secret/repo"]);
  });

  // Fails if a comment's link to a hidden project's own file (the cite `AI/artifact/guide-md`, the
  // project's key with no number) names a project with a letter less (`A`, which then hides "A
  // chart" and the slug `a-plan-md`) and leaves the cited project unnamed, or if a cite of a shown
  // project's own file is dropped. The control: a cite of a file of the issue AI-2 names AI too.
  test("a cite of a project's own file names that project", () => {
    const withCite = (cite: string): ReadRecords => {
      const input = records();
      return { ...input, texts: [...(input.texts ?? []), text(s(1), "PUB-1", 3, [], [cite])] };
    };
    const cites = (input: ReadRecords) =>
      visibleInputs(input, shown).texts?.flatMap((item) => item.cites);
    for (const cite of ["AI/artifact/guide-md", "AI-2/artifact/guide-md"]) {
      expect([cite, hiddenNames(withCite(cite), shown).projects]).toEqual([
        cite,
        new Set(["PRIV", "AI"]),
      ]);
      expect(cites(withCite(cite))).not.toContain(cite);
    }
    expect(cites(withCite("PUB/artifact/guide-md"))).toContain("PUB/artifact/guide-md");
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
      projects: new Set(["PRIV"]),
      wordProjects: new Set(["ZED"]),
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

  // Fails if a project that only the records' words name hides more than its key at a word's
  // start: its key alone ("A chart"), its slug word ("a-plan-md"), a key inside another word
  // ("beta-2", "data-1"), or its key glued to a letter in a slug ("beta-2-notes-md"). "Read UTF-8
  // names" stays hidden, as any capital key of a project not shown does, and the project UTF then
  // hides only its key: "UTF fix" shows. Fails too if such a project hides anything from a reader
  // who sees it or who sees everything. The controls: the key at a word's start, in any case, is
  // still hidden, and "a-1 notes.md" shows when no record names A-1.
  test("a project only the records' words name hides only its key at a word's start", () => {
    const input = (rootTitle: string): ReadRecords => ({
      ...records(),
      issues: new Map([
        [
          "PUB-1",
          issue("PUB-1", {
            title: rootTitle,
            children: ["PUB-3"],
            sessions: [
              { id: s(1), times: [h(1)], host: "beta-2", title: "A tester · PUB-1" },
              { id: s(2), times: [h(1)], host: "data-1", title: "Legion tester · UTF fix" },
              { id: s(3), times: [h(1)], host: "box-a", title: "Read UTF-8 names" },
            ],
            artifacts: [
              { slug: "a-plan-md", title: "A plan.md", at: h(1), ref: ref("p"), by: null },
              {
                slug: "beta-2-notes-md",
                title: "Beta notes.md",
                at: h(1),
                ref: ref("b"),
                by: null,
              },
              {
                slug: "notes-on-utf8-md",
                title: "notes on utf8.md",
                at: h(1),
                ref: ref("u"),
                by: null,
              },
              { slug: "a-1-notes-md", title: "a-1 notes.md", at: h(1), ref: ref("a"), by: null },
              {
                slug: "utf-8-notes-md",
                title: "utf-8 notes.md",
                at: h(1),
                ref: ref("v"),
                by: null,
              },
            ],
          }),
        ],
        ["PUB-3", issue("PUB-3", { parent: "PUB-1", title: "A chart" })],
      ]),
      pulls: new Map(),
      texts: [],
      tasks: [],
      milestones: null,
      unknowns: [],
    });
    const look = (rootTitle: string, visibility = shown) => {
      const visible = visibleInputs(input(rootTitle), visibility);
      const root = visible.issues.get("PUB-1") as IssueRecord;
      return {
        chart: visible.issues.get("PUB-3")?.title,
        sessions: root.sessions.map((session) => [session.title ?? null, session.host ?? null]),
        documents: (root.artifacts ?? []).map((artifact) => artifact.title),
      };
    };
    expect(hiddenNames(input("Option A-1"), shown)).toEqual({
      projects: new Set(),
      wordProjects: new Set(["A", "UTF"]),
      repositories: new Set(),
    });
    expect(look("Option A-1")).toEqual({
      chart: "A chart",
      sessions: [
        ["A tester · PUB-1", "beta-2"],
        ["Legion tester · UTF fix", "data-1"],
        [null, "box-a"],
      ],
      documents: ["A plan.md", "Beta notes.md", "notes on utf8.md", "A document", "A document"],
    });
    expect(look("Option one").documents).toEqual([
      "A plan.md",
      "Beta notes.md",
      "notes on utf8.md",
      "a-1 notes.md",
      "A document",
    ]);
    // A reader who sees the projects A and UTF, or who sees everything, keeps every text.
    const everything = [
      ["A tester · PUB-1", "beta-2"],
      ["Legion tester · UTF fix", "data-1"],
      ["Read UTF-8 names", "box-a"],
    ];
    const documents = [
      "A plan.md",
      "Beta notes.md",
      "notes on utf8.md",
      "a-1 notes.md",
      "utf-8 notes.md",
    ];
    for (const visibility of [
      { ...shown, projects: new Set(["PUB", "A", "UTF"]) },
      { projects: null, repositories: null },
    ]) {
      expect(hiddenNames(input("Option A-1"), visibility).wordProjects).toEqual(new Set());
      expect(look("Option A-1", visibility)).toEqual({
        chart: "A chart",
        sessions: everything,
        documents,
      });
    }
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

  // Fails if a slug holds a hidden project's key glued to a letter (`xpriv-2a` from `xPRIV-2a`,
  // `fixpriv-2-md` from `FixPRIV-2.md`) and reaches the key or link: a slug is lower case, so the
  // check for a capital key never sees it. The control: the view that shows everything keeps them.
  test("a slug that holds a hidden project's key glued to a letter is hidden", () => {
    const input = records();
    const root = input.issues.get("PUB-1") as IssueRecord;
    const issues = new Map(input.issues);
    issues.set("PUB-1", {
      ...root,
      artifacts: ["xPRIV-2a", "FixPRIV-2.md"].map((name) => ({
        slug: slugOf(name),
        title: "Notes.md",
        at: h(2),
        ref: ref(`PUB-1/artifacts/${slugOf(name)}`),
        by: null,
      })),
    });
    const keys = (records: ReadRecords) =>
      rowsOf(records)
        .rows.filter((row) => row.kind === "document" && row.key.startsWith("PUB-1/"))
        .map((row) => row.key);
    expect(keys(visibleInputs({ ...input, issues }, shown))).toEqual([
      "PUB-1/document#1",
      "PUB-1/document#2",
    ]);
    expect(keys({ ...input, issues })).toEqual(["PUB-1/xpriv-2a", "PUB-1/fixpriv-2-md"]);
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
  // to a hidden repository's run reaches the rows, or a link's repository is asked about in any
  // case but lower case, the case of the visibility's names.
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
    // A link to another repository is asked about, so that it stays for a reader who sees it, and
    // gives way for one who does not. That repository is no hidden name: it hides no other text.
    const ops = {
      ...records(),
      deploys: [deploy("app", "https://github.com/acme/ops/actions/runs/3")],
    };
    expect(namedRepositories(ops)).toEqual(["acme/app", "acme/ops", "secret/repo"]);
    expect(hiddenNames(ops, shown).repositories).toEqual(new Set(["secret/repo"]));
    const opsShown = { ...shown, repositories: new Set(["acme/app", "acme/ops"]) };
    expect(visibleInputs(ops, opsShown).deploys?.map((item) => item.href)).toEqual([
      "https://github.com/acme/ops/actions/runs/3",
    ]);
    expect(visibleInputs(ops, shown).deploys?.map((item) => item.href)).toEqual([
      `https://github.com/acme/app/commit/${"a".repeat(40)}`,
    ]);
    const capitals = {
      ...records(),
      deploys: [deploy("app", "https://github.com/Acme/Ops/actions/runs/3")],
    };
    expect(namedRepositories(capitals)).toEqual(["acme/app", "acme/ops", "secret/repo"]);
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
  // one, in a link or in a comment on it: that tells the reader something of the issues left out.
  test("the words about repositories left out come from the records the reader sees", () => {
    const only = (rootPulls: string[], comments: CommentText[] = []): ReadRecords => ({
      ...records(),
      issues: new Map([
        ["PUB-1", issue("PUB-1", { children: ["PRIV-2"], pulls: rootPulls.map(link) })],
        ["PRIV-2", issue("PRIV-2", { parent: "PUB-1", pulls: [link("secret/repo#7")] })],
      ]),
      pulls: new Map([["secret/repo#7", pull("secret/repo#7")]]),
      texts: comments,
      tasks: [],
      milestones: null,
      unknowns: [],
    });
    const line = "Records of repositories Activity does not show";
    const words = (input: ReadRecords) =>
      (visibleInputs(input, shown).unknowns ?? []).map((item) => item.what);
    expect(words(only([]))).not.toContain(line);
    expect(words(only([], [text(s(2), "PRIV-2", 5, ["secret/repo#8"])]))).not.toContain(line);
    // The controls: the shown root names it too, in a link or in a comment on it.
    expect(words(only(["secret/repo#7"]))).toContain(line);
    expect(words(only([], [text(s(1), "PUB-1", 5, ["secret/repo#8"])]))).toContain(line);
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
              from: new Date(h(3)).toISOString(),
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
    // Session 1 wrote on PUB-1 at h1 and h2 and on PRIV-2 at h3: the second span starts at the
    // PRIV-2 record, and the third holds none, after it.
    expect(rowsOf(visibleInputs(input, shown)).attribution.active_hours).toBe(1);
    expect(rowsOf(input).attribution.active_hours).toBe(1.8);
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
              from: new Date(h(3)).toISOString(),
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

  // Fails if a session's id is read as words: a UUID holds runs such as `a-0` or `fab-3` that read
  // as a key in any case, so a key in a shown title, in a hidden issue's title or of a hidden issue
  // would drop a shown session with its row and hours. The control for service ids is the test of
  // service ids above.
  test("a session's id is never read as words", () => {
    const tree = (rootTitle: string, child: string, childTitle: string, session: string) => ({
      ...records(),
      issues: new Map([
        [
          "PUB-1",
          issue("PUB-1", {
            title: rootTitle,
            children: [child],
            sessions: [{ id: session, times: [h(1), h(2)] }],
          }),
        ],
        [
          child,
          issue(child, {
            parent: "PUB-1",
            title: childTitle,
            sessions: [{ id: s(2), times: [h(3)] }],
          }),
        ],
      ]),
      pulls: new Map(),
      texts: [],
      tasks: [],
      milestones: null,
      unknowns: [],
      sessionSpans: new Map([
        [
          session,
          [
            {
              from: new Date(h(1)).toISOString(),
              to: new Date(h(3)).toISOString(),
              state: "active" as const,
            },
          ],
        ],
      ]),
    });
    for (const [rootTitle, child, childTitle, session] of [
      ["Option A-1", "PRIV-2", "Title of PRIV-2", "0000000a-0000-4000-8000-000000000001"],
      ["Option one", "PRIV-2", "Plan B-2", "0000000b-0000-4000-8000-000000000001"],
      ["Option one", "FAB-2", "Title of FAB-2", "00000fab-3000-4000-8000-000000000001"],
    ] as const) {
      const rows = rowsOf(visibleInputs(tree(rootTitle, child, childTitle, session), shown));
      const agents = rows.rows.filter((row) => row.kind === "agent").map((row) => row.key);
      expect([rootTitle, childTitle, agents, rows.attribution.active_hours]).toEqual([
        rootTitle,
        childTitle,
        [session],
        2,
      ]);
    }
  });

  // Fails if the stretch of a span before its first record goes with that record when a record
  // before the span started it, if records at one instant count by the order of the issues, if
  // a shown record at one instant with a hidden one takes the stretch before them when no record
  // comes before the span, if a span whose only record comes after it is not counted with that
  // record, or if a shown record that has the same time as a hidden one before the span takes the
  // span.
  test("the stretch before a span's first record goes with the last record before the span", () => {
    const spanCase = (
      pubAt: number[],
      privAt: number[],
      spans: [number, number][],
      privFirst = false
    ) => {
      const pub: [string, IssueRecord] = [
        "PUB-1",
        issue("PUB-1", { children: ["PRIV-2"], sessions: [{ id: s(1), times: pubAt.map(h) }] }),
      ];
      const priv: [string, IssueRecord] = [
        "PRIV-2",
        issue("PRIV-2", { parent: "PUB-1", sessions: [{ id: s(1), times: privAt.map(h) }] }),
      ];
      return {
        ...records(),
        issues: new Map(privFirst ? [priv, pub] : [pub, priv]),
        pulls: new Map(),
        texts: [],
        tasks: [],
        milestones: null,
        unknowns: [],
        sessionSpans: new Map([
          [
            s(1),
            spans.map(([from, to]) => ({
              from: new Date(h(from)).toISOString(),
              to: new Date(h(to)).toISOString(),
              state: "active" as const,
            })),
          ],
        ]),
      };
    };
    // A session whose spans are all cut has no hours field.
    const hours = (input: ReturnType<typeof spanCase>) =>
      rowsOf(visibleInputs(input, shown)).attribution.active_hours ?? 0;
    // A hidden record at h0 starts the span [1, 6]'s first stretch, up to the shown record at h5.
    expect(hours(spanCase([5], [0], [[1, 6]]))).toBe(1);
    // A shown record at h0 starts it, up to the hidden record at h5.
    expect(hours(spanCase([0], [5], [[1, 6]]))).toBe(4);
    // The span [5, 7] starts after the shown record at h2, up to the hidden record at h6.
    expect(
      hours(
        spanCase(
          [2],
          [6],
          [
            [1, 3],
            [5, 7],
          ]
        )
      )
    ).toBe(3);
    // At h3 a shown and a hidden record: the hidden one starts the stretch after it, in either
    // order of the issues.
    expect(hours(spanCase([1, 3], [3], [[1, 6]]))).toBe(2);
    expect(hours(spanCase([1, 3], [3], [[1, 6]], true))).toBe(2);
    // At h3 a shown and a hidden record, and no record before the span [1, 6]: the hidden one
    // takes the stretch before them too. After the span [1, 3], with no record before or in it,
    // such a tie takes the whole span. In either order of the issues.
    for (const privFirst of [false, true]) {
      expect(hours(spanCase([3], [3], [[1, 6]], privFirst))).toBe(0);
      expect(hours(spanCase([5], [5], [[1, 3]], privFirst))).toBe(0);
    }
    // The control: the same tie after a shown record at h0 counts the stretch h1 to h3.
    expect(hours(spanCase([0, 3], [3], [[1, 6]]))).toBe(2);
    // A span whose only record comes after it goes with that record: a shown one counts it whole.
    expect(hours(spanCase([5], [], [[1, 3]]))).toBe(2);
    // A shown and a hidden record at one instant before the span: the hidden one takes it.
    for (const privFirst of [false, true])
      expect(hours(spanCase([0], [0], [[1, 6]], privFirst))).toBe(0);
    // The controls: with every project shown, each span counts whole.
    expect(rowsOf(spanCase([5], [0], [[1, 6]])).attribution.active_hours).toBe(5);
  });
});
