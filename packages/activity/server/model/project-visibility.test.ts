import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import type { ReadCut, Sources, VisibleProject } from "../sources/types";
import { openModel } from "./index";

type Event = {
  id: number;
  project: string;
  issue: string;
  type: "issue.created" | "comment.created" | "issue.claimed";
  issuedAt: number;
  writtenAt: number;
  title?: string;
  body?: string;
  session?: string;
};

const hour = 3_600_000;
const day = 24 * hour;
const t0 = Date.UTC(2026, 11, 20);
const events: readonly Event[] = [
  {
    id: 1,
    project: "PRIV",
    issue: "PRIV-1",
    type: "issue.created",
    issuedAt: t0 + hour,
    writtenAt: t0 + hour,
    title: "Private plan",
  },
  {
    id: 2,
    project: "PRIV",
    issue: "PRIV-1",
    type: "comment.created",
    issuedAt: t0 + 2 * hour,
    writtenAt: t0 + 2 * hour,
    body: "secret comment body",
  },
  {
    id: 3,
    project: "PRIV",
    issue: "PRIV-1",
    type: "issue.claimed",
    issuedAt: t0 + 3 * hour,
    writtenAt: t0 + 3 * hour,
    session: "s-priv",
  },
  {
    id: 4,
    project: "LATE",
    issue: "LATE-1",
    type: "issue.created",
    issuedAt: t0 + hour,
    writtenAt: t0 + hour,
    title: "Made public later",
  },
  {
    id: 5,
    project: "LATE",
    issue: "LATE-1",
    type: "comment.created",
    issuedAt: t0 + 2 * hour,
    writtenAt: t0 + 2 * hour,
    body: "late comment",
  },
  {
    id: 6,
    project: "LATE",
    issue: "LATE-1",
    type: "issue.claimed",
    issuedAt: t0 + 3 * hour,
    writtenAt: t0 + 3 * hour,
    session: "s-late",
  },
  {
    id: 7,
    project: "OPEN",
    issue: "OPEN-1",
    type: "issue.created",
    issuedAt: t0 + hour,
    writtenAt: t0 + hour,
    title: "Always public",
  },
];
const first = { from: t0, to: t0 + day, observedAt: t0 + day + 60_000 };
const second = {
  from: t0 + 15 * 60_000,
  to: t0 + day + 15 * 60_000,
  observedAt: t0 + day + 16 * 60_000,
};
const signal = () => new AbortController().signal;
const order = (e: Event) =>
  `${String(e.issuedAt).padStart(15, "0")}${String(e.id).padStart(20, "0")}${String(e.writtenAt).padStart(15, "0")}`;

/**
 * A store whose Dispatch views show the events of `shown` projects only, as the store's
 * `_public` views do, and whose reads after a previous refresh take only the events written since
 * its observation or issued since its window's end.
 */
function store(shown: { projects: ReadonlySet<string> }) {
  const issueCuts: ReadCut[] = [];
  const kepts: VisibleProject[][] = [];
  const visibleEvents = (cut: ReadCut) =>
    events.filter((e) => {
      if (!shown.projects.has(e.project)) return false;
      if (e.writtenAt >= (cut.observedAt ?? cut.to) || e.issuedAt >= cut.to) return false;
      if (cut.previous !== null && cut.previousTo !== undefined)
        return e.writtenAt >= cut.previous || e.issuedAt >= cut.previousTo;
      return true;
    });
  const sources: Sources = {
    async visibleProjects(kept) {
      kepts.push([...kept]);
      const lives = new Map<string, string[]>();
      for (const e of events)
        if (shown.projects.has(e.project))
          lives.set(e.project, [...(lives.get(e.project) ?? []), e.issue]);
      return [...lives]
        .map(([project, issues]) => {
          const named = kept.find((k) => k.project === project);
          if (named) return issues.includes(named.issueKey) ? named : null;
          return { project, issueKey: [...issues].sort()[0] ?? "" };
        })
        .filter((row): row is VisibleProject => row !== null)
        .sort((a, b) => a.project.localeCompare(b.project));
    },
    async *issues(cut) {
      issueCuts.push(cut);
      const byIssue = new Map<string, Event[]>();
      for (const e of visibleEvents(cut))
        byIssue.set(e.issue, [...(byIssue.get(e.issue) ?? []), e]);
      for (const [key, list] of byIssue) {
        const sorted = [...list].sort((a, b) => order(a).localeCompare(order(b)));
        const newest = sorted.at(-1);
        const snapshot = sorted.filter((e) => e.type === "issue.created").at(-1);
        if (!newest) continue;
        yield {
          key,
          project: newest.project,
          title: snapshot?.title ?? null,
          status: snapshot ? "todo" : null,
          ancestors: snapshot ? [] : null,
          order: { newest: order(newest), snapshot: snapshot ? order(snapshot) : null },
        };
      }
    },
    async *claims(cut) {
      for (const e of visibleEvents(cut))
        if (e.type === "issue.claimed" && e.session)
          yield { issueKey: e.issue, sessionId: e.session, at: e.issuedAt };
    },
    async *markers(cut) {
      for (const e of visibleEvents(cut))
        if (e.issuedAt >= cut.from && e.issuedAt < cut.to && e.type !== "issue.claimed")
          yield {
            issueKey: e.issue,
            id: `dispatch-${e.id}`,
            at: e.issuedAt,
            kind: e.type,
            label: e.body ?? e.type,
            href: null,
          };
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *changedSessions() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
  return { sources, issueCuts, kepts };
}

function dispatchRows(db: Database) {
  return {
    issues: db.query("SELECT issue_key, project, title FROM issues ORDER BY issue_key").all(),
    claims: db.query("SELECT issue_key, session_id, at FROM issue_claims ORDER BY issue_key").all(),
    marks: db.query("SELECT issue_key, id, label FROM markers ORDER BY issue_key, id").all(),
  };
}

async function fullReadAt(projects: ReadonlySet<string>) {
  const model = openModel(":memory:");
  try {
    await model.refresh(store({ projects }).sources, second, signal());
    return dispatchRows(model.db);
  } finally {
    model.close();
  }
}

test("a project made private loses its issues, claims and Dispatch marks at the next refresh, and one made public gains its older ones", async () => {
  const shown = { projects: new Set(["PRIV", "OPEN"]) };
  const { sources, issueCuts } = store(shown);
  const model = openModel(":memory:");
  try {
    await model.refresh(sources, first, signal());
    expect(model.db.query("SELECT issue_key FROM issues ORDER BY issue_key").all()).toEqual([
      { issue_key: "OPEN-1" },
      { issue_key: "PRIV-1" },
    ]);
    shown.projects = new Set(["LATE", "OPEN"]);
    await model.refresh(sources, second, signal());
    const published = dispatchRows(model.db);
    expect(published).toEqual(await fullReadAt(shown.projects));
    expect(published).toEqual({
      issues: [
        { issue_key: "LATE-1", project: "LATE", title: "Made public later" },
        { issue_key: "OPEN-1", project: "OPEN", title: "Always public" },
      ],
      claims: [{ issue_key: "LATE-1", session_id: "s-late", at: t0 + 3 * hour }],
      marks: [
        { issue_key: "LATE-1", id: "dispatch-4", label: "issue.created" },
        { issue_key: "LATE-1", id: "dispatch-5", label: "late comment" },
        { issue_key: "OPEN-1", id: "dispatch-7", label: "issue.created" },
      ],
    });
    expect(issueCuts.map((cut) => cut.previous)).toEqual([null, null]);
  } finally {
    model.close();
  }
});

test.each<{
  change: string;
  before: string[];
  after: string[];
  issues: string[];
  claims: string[];
  marks: string[];
}>([
  {
    change: "a project made private, none made public",
    before: ["OPEN", "PRIV"],
    after: ["OPEN"],
    issues: ["OPEN-1"],
    claims: [],
    marks: ["dispatch-7"],
  },
  {
    change: "a project made public, none made private",
    before: ["OPEN"],
    after: ["LATE", "OPEN"],
    issues: ["LATE-1", "OPEN-1"],
    claims: ["s-late"],
    marks: ["dispatch-4", "dispatch-5", "dispatch-7"],
  },
])("$change: the next refresh equals a full read at its cut", async (row) => {
  const shown = { projects: new Set(row.before) };
  const { sources } = store(shown);
  const model = openModel(":memory:");
  try {
    await model.refresh(sources, first, signal());
    shown.projects = new Set(row.after);
    await model.refresh(sources, second, signal());
    const published = dispatchRows(model.db);
    expect(published).toEqual(await fullReadAt(shown.projects));
    expect({
      issues: model.db
        .query<{ key: string }, []>("SELECT issue_key AS key FROM issues ORDER BY key")
        .all()
        .map(({ key }) => key),
      claims: model.db
        .query<{ key: string }, []>("SELECT session_id AS key FROM issue_claims ORDER BY key")
        .all()
        .map(({ key }) => key),
      marks: model.db
        .query<{ key: string }, []>("SELECT id AS key FROM markers ORDER BY key")
        .all()
        .map(({ key }) => key),
    }).toEqual({ issues: row.issues, claims: row.claims, marks: row.marks });
  } finally {
    model.close();
  }
});

test("while the same projects stay visible, the next refresh names each kept project's issue and reads only what changed", async () => {
  const shown = { projects: new Set(["PRIV", "OPEN"]) };
  const { sources, issueCuts, kepts } = store(shown);
  const model = openModel(":memory:");
  try {
    await model.refresh(sources, first, signal());
    await model.refresh(sources, second, signal());
    expect(kepts).toEqual([
      [],
      [
        { project: "OPEN", issueKey: "OPEN-1" },
        { project: "PRIV", issueKey: "PRIV-1" },
      ],
    ]);
    expect(issueCuts.map((cut) => cut.previous)).toEqual([null, first.observedAt]);
    expect(dispatchRows(model.db)).toEqual(await fullReadAt(shown.projects));
  } finally {
    model.close();
  }
});

test("rows a writer kept without reading project visibility are read again once the store shows none of their projects", async () => {
  const shown = { projects: new Set(["OPEN", "PRIV"]) };
  const { sources } = store(shown);
  const { visibleProjects: _visibility, ...earlierWriter } = sources;
  const model = openModel(":memory:");
  try {
    await model.refresh(earlierWriter, first, signal());
    shown.projects = new Set();
    await model.refresh(sources, second, signal());
    expect(dispatchRows(model.db)).toEqual({ issues: [], claims: [], marks: [] });
    expect(dispatchRows(model.db)).toEqual(await fullReadAt(shown.projects));
  } finally {
    model.close();
  }
});
