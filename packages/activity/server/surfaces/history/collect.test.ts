import { afterAll, describe, expect, spyOn, test } from "bun:test";
import {
  chmodSync,
  closeSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  rmSync,
  symlinkSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { readdir, readFile, rm, stat, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { setImmediate as nextTurn } from "node:timers/promises";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { processRunning } from "@legion/test-fixtures/process-end";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { span, until } from "@legion/test-fixtures/wait";
import {
  type DispatchGet,
  dispatchCli,
  type GitHubGraphql,
  type GitHubRest,
  githubCli,
  githubRestCli,
  PlainReadError,
  readTree,
  trimEvent,
} from "./collect";
import { type RawEvent, skippedEventTypes } from "./dispatch";
import { type PullRecord, pullWaits } from "./github";

const scratch = mkdtempSync(
  join(memoryRoot({ need: 16 * 1024 * 1024 }), "activity-history-collect-")
);
afterAll(() => rmSync(scratch, { recursive: true, force: true }));
let caches = 0;
/** A cache directory of its own for each read sequence. */
const cacheDir = () => join(scratch, `cache-${++caches}`);

const t0 = Date.UTC(2026, 0, 1);
const iso = (minutes: number) => new Date(t0 + minutes * 60_000).toISOString();

type IssueSpec = { children?: string[]; pulls?: string[]; events?: RawEvent[] };

function rawIssue(key: string, { children = [], pulls = [] }: IssueSpec) {
  return {
    key,
    title: `Title of ${key}`,
    status: "in_progress",
    parent: null,
    assignee: "avery.lee@example.test",
    created_at: iso(0),
    closed_at: null,
    primary_artifact_id: null,
    plan_artifact_id: null,
    external_links: pulls.map((id) => ({
      url: `https://github.com/${id.replace("#", "/pull/")}`,
      kind: "github",
    })),
    pull_request: null,
    children: children.map((child) => ({ key: child })),
    artifacts: [],
  };
}

/** Comments by a person, one a minute, with sequence numbers `from` to `to`. */
function comments(from: number, to: number): RawEvent[] {
  return Array.from({ length: to - from + 1 }, (_, index) => ({
    seq: from + index,
    type: "comment.created",
    created_at: iso(from + index),
    actor: { kind: "user", id: "avery.lee@example.test" },
    payload: { id: `comment-${from + index}` },
  }));
}

/** Dispatch's records by request path: each issue's read and its whole event log. */
function world(tree: Record<string, IssueSpec>) {
  const records = new Map<string, unknown>();
  for (const [key, spec] of Object.entries(tree)) {
    records.set(`/api/v1/issues/${key}`, rawIssue(key, spec));
    // Every issue's log has at least its creation.
    const created: RawEvent = {
      seq: 1,
      type: "issue.created",
      created_at: iso(0),
      actor: { kind: "user", id: "avery.lee@example.test" },
      payload: { status: "in_progress", closed_at: null },
    };
    records.set(`/api/v1/issues/${key}/events`, spec.events ?? [created]);
  }
  return records;
}

/**
 * A Dispatch reader over `records`, a map from path to JSON. An event log answers as Dispatch
 * does: the events after `after`, without `exclude_types`, at most `limit`. A record that is an
 * Error is thrown, as `dispatchCli` throws a refusal.
 */
function fakeDispatch(records: Map<string, unknown>) {
  const asked: string[] = [];
  const get: DispatchGet = async (path) => {
    asked.push(path);
    const url = new URL(path, "https://dispatch.example.test");
    const record = records.get(decodeURIComponent(url.pathname));
    if (record instanceof Error) throw record;
    if (record === undefined) throw new Error(`No record at ${url.pathname}`);
    if (!url.pathname.endsWith("/events")) return structuredClone(record);
    const after = Number(url.searchParams.get("after"));
    const limit = Number(url.searchParams.get("limit"));
    const excluded = new Set((url.searchParams.get("exclude_types") ?? "").split(","));
    return (record as RawEvent[])
      .filter((event) => event.seq > after && !excluded.has(event.type))
      .slice(0, limit);
  };
  const issueReads = () =>
    asked.filter((path) => !path.includes("/events")).map((path) => path.split("/").at(-1));
  const eventReads = (key: string) =>
    asked
      .filter((path) => path.startsWith(`/api/v1/issues/${key}/events?`))
      .map((path) =>
        Object.fromEntries(new URL(path, "https://dispatch.example.test").searchParams)
      );
  return { get, asked, issueReads, eventReads };
}

/** A check suite as GitHub's GraphQL API gives it; `workflowRun` is absent in an older record. */
type SuiteOnGitHub = {
  createdAt: string;
  updatedAt: string;
  status: string;
  conclusion: string | null;
  app: { slug: string };
  workflowRun?: {
    databaseId: number;
    runAttempt: number;
    workflow: { name: string } | null;
  } | null;
};

type Page = {
  totalCount: number;
  pageInfo: { hasPreviousPage: boolean; startCursor: string };
  nodes: {
    commit: {
      oid: string;
      committedDate: string;
      checkSuites: { totalCount?: number; nodes: (SuiteOnGitHub | null)[] | null } | null;
    };
  }[];
};

/** One page of a pull request's events: reviews by a person, each with the author's kind. */
type TimelinePage = {
  pageInfo: { hasNextPage: boolean; endCursor?: string };
  nodes: {
    __typename: string;
    submittedAt: string;
    state: string;
    author: { __typename?: string; login: string };
  }[];
};

/**
 * A pull request on GitHub: its state, its pages of pushes (the last page the latest), its pages
 * of events (the first page the earliest) and, once merged or closed, when (else minute 90).
 */
type PullOnGitHub = {
  state: "OPEN" | "MERGED" | "CLOSED";
  pages: Page[];
  timeline: TimelinePage[];
  ended?: string;
};

/** A pull request with `pageCount` pages of two pushes each and `eventPages` pages of reviews. */
function pullOnGitHub(state: PullOnGitHub["state"], pageCount = 1, eventPages = 1): PullOnGitHub {
  const pages: Page[] = Array.from({ length: pageCount }, (_, page) => ({
    totalCount: pageCount * 2,
    pageInfo: { hasPreviousPage: page > 0, startCursor: `cursor-${page}` },
    nodes: [0, 1].map((push) => ({
      commit: {
        oid: `push-${page}-${push}`,
        committedDate: iso(page * 2 + push),
        checkSuites: { nodes: [] },
      },
    })),
  }));
  const timeline: TimelinePage[] = Array.from({ length: eventPages }, (_, page) => ({
    pageInfo: {
      hasNextPage: page < eventPages - 1,
      ...(page < eventPages - 1 ? { endCursor: `events-${page}` } : {}),
    },
    nodes: [
      {
        __typename: "PullRequestReview",
        submittedAt: iso(10 + page),
        state: "COMMENTED",
        author: { __typename: "User", login: `reviewer-${page}` },
      },
    ],
  }));
  return { state, pages, timeline };
}

const nameOf = (owner: string, name: string, number: string) =>
  `${JSON.parse(owner) as string}/${JSON.parse(name) as string}#${number}`;

/**
 * A GitHub reader over `pulls`. It answers the batched pull request query (with the first page of
 * events), the earlier-pushes query, the later-events query and the query for some pushes' check
 * suites; a pull request in `refused` comes back as GitHub returns a missing one: null, with an
 * error whose path names its alias. An owner in `down` makes the whole call throw. For a pull
 * request in `pushesDown`, the earlier-pushes query throws or answers errors and no data. A push
 * in `suitesGone` comes back as GitHub returns one past its resource limits: its check suites
 * null, their list null, or the first of them null, with an error whose path names them; asked
 * again on its own, it comes back whole, unless `stillGone` holds GitHub's words for it (its
 * suites null) or `againItem` names it (the first of them null again). A pull request in
 * `partsGone` comes back with its pushes or events left out: the list null, or its first push
 * null.
 */
function fakeGitHub(
  pulls: Record<string, PullOnGitHub>,
  {
    refused = {},
    down = {},
    pushesDown = {},
    suitesGone = {},
    stillGone = {},
    partsGone = {},
    againItem = [],
  }: {
    refused?: Record<string, string>;
    down?: Record<string, string>;
    pushesDown?: Record<string, "throws" | "errors">;
    suitesGone?: Record<string, "suites" | "list" | "item">;
    stillGone?: Record<string, string>;
    partsGone?: Record<string, "pushes" | "push" | "events">;
    againItem?: string[];
  } = {}
) {
  const batches: { owner: string; ids: string[] }[] = [];
  const earlier: { owner: string; id: string; before: string }[] = [];
  const later: { id: string; after: string }[] = [];
  const again: { repo: string; oids: string[] }[] = [];
  const limits = "Resource limits for this query exceeded.";
  /** How many check suites per push `query` asks for. */
  const firstOf = (query: string) =>
    Number(/checkSuites\(first: (\d+)\)/.exec(query)?.[1] ?? Number.POSITIVE_INFINITY);
  /**
   * A copy of `page` with the first `first` check suites of each push (GitHub's count as the page
   * gives it), the suites of each push in `suitesGone` left out, and the errors.
   */
  const gone = (page: Page | undefined, at: unknown[], first: number) => {
    const copy = structuredClone(page);
    const errors: { message: string; path: unknown[] }[] = [];
    for (const [index, { commit }] of (copy?.nodes ?? []).entries()) {
      if (commit.checkSuites?.nodes)
        commit.checkSuites.nodes = commit.checkSuites.nodes.slice(0, first);
      const shape = suitesGone[commit.oid];
      if (!shape) continue;
      const path = [...at, "nodes", index, "commit", "checkSuites"];
      if (shape === "suites") commit.checkSuites = null;
      else if (shape === "item" && commit.checkSuites?.nodes) commit.checkSuites.nodes[0] = null;
      else commit.checkSuites = { totalCount: commit.checkSuites?.nodes?.length, nodes: null };
      errors.push({
        message: limits,
        path:
          shape === "suites" ? path : shape === "item" ? [...path, "nodes", 0] : [...path, "nodes"],
      });
    }
    return { copy, errors };
  };
  const graphql: GitHubGraphql = async (query, owner) => {
    const suitesOf =
      /^query \{ repository\(owner: ("[^"]*"), name: ("[^"]*")\) \{ c0: object\(oid:/.exec(query);
    if (suitesOf) {
      const repo = `${JSON.parse(suitesOf[1] as string)}/${JSON.parse(suitesOf[2] as string)}`;
      const asked = [...query.matchAll(/(c\d+): object\(oid: ("[^"]*")\)/g)].map(
        ([, alias, oid]) => [alias as string, JSON.parse(oid as string) as string] as const
      );
      again.push({ repo, oids: asked.map(([, oid]) => oid) });
      const commits = Object.entries(pulls)
        .filter(([id]) => id.startsWith(`${repo}#`))
        .flatMap(([, pull]) => pull.pages.flatMap((page) => page.nodes));
      const data: Record<string, unknown> = {};
      const errors: { message: string; path: unknown[] }[] = [];
      for (const [alias, oid] of asked) {
        const found = commits.find(({ commit }) => commit.oid === oid)?.commit;
        const words = stillGone[oid];
        if (words) errors.push({ message: words, path: ["repository", alias, "checkSuites"] });
        const nodes = structuredClone(found?.checkSuites?.nodes?.slice(0, firstOf(query))) ?? null;
        if (nodes && againItem.includes(oid)) {
          nodes[0] = null;
          errors.push({ message: limits, path: ["repository", alias, "checkSuites", "nodes", 0] });
        }
        data[alias] = found
          ? { checkSuites: words ? null : { ...structuredClone(found.checkSuites), nodes } }
          : null;
      }
      return errors.length > 0
        ? { data: { repository: data }, errors }
        : { data: { repository: data } };
    }
    const older =
      /repository\(owner: ("[^"]*"), name: ("[^"]*")\) \{ pullRequest\(number: (\d+)\) \{ commits\(last: 100, before: ("[^"]*")\)/.exec(
        query
      );
    if (older) {
      const id = nameOf(older[1] as string, older[2] as string, older[3] as string);
      const before = JSON.parse(older[4] as string) as string;
      earlier.push({ owner, id, before });
      if (pushesDown[id] === "throws") throw new Error("GitHub gave no answer: connection reset");
      if (pushesDown[id] === "errors")
        return { data: null, errors: [{ message: "Something went wrong" }] };
      const pages = pulls[id]?.pages ?? [];
      const index = pages.findIndex((page) => page.pageInfo.startCursor === before);
      if (index < 1) throw new Error(`No pushes before ${before} on ${id}`);
      const { copy, errors } = gone(
        pages[index - 1],
        ["repository", "pullRequest", "commits"],
        firstOf(query)
      );
      const data = { repository: { pullRequest: { commits: copy } } };
      return errors.length > 0 ? { data, errors } : { data };
    }
    const next =
      /repository\(owner: ("[^"]*"), name: ("[^"]*")\) \{ pullRequest\(number: (\d+)\) \{ timelineItems\(first: 100, after: ("[^"]*")/.exec(
        query
      );
    if (next) {
      const id = nameOf(next[1] as string, next[2] as string, next[3] as string);
      const after = JSON.parse(next[4] as string) as string;
      later.push({ id, after });
      const pages = pulls[id]?.timeline ?? [];
      const index = pages.findIndex((page) => page.pageInfo.endCursor === after);
      if (index < 0 || index === pages.length - 1)
        throw new Error(`No events after ${after} on ${id}`);
      return {
        data: {
          repository: { pullRequest: { timelineItems: structuredClone(pages[index + 1]) } },
        },
      };
    }
    const parts = [
      ...query.matchAll(
        /(p\d+): repository\(owner: ("[^"]*"), name: ("[^"]*")\) \{ pullRequest\(number: (\d+)\)/g
      ),
    ];
    if (parts.length === 0) throw new Error(`Not a pull request query: ${query.slice(0, 80)}`);
    const ids = parts.map(([, , repoOwner, name, number]) =>
      nameOf(repoOwner as string, name as string, number as string)
    );
    batches.push({ owner, ids });
    const outage = down[owner];
    if (outage) throw new Error(outage);
    const data: Record<string, unknown> = {};
    const errors: { message: string; path: unknown[] }[] = [];
    for (const [index, [, alias]] of parts.entries()) {
      const id = ids[index] as string;
      const refusal = refused[id];
      const pull = pulls[id];
      if (refusal || !pull) {
        data[alias as string] = { pullRequest: null };
        errors.push({ message: refusal ?? `No pull request ${id}`, path: [alias, "pullRequest"] });
        continue;
      }
      const number = Number(id.split("#")[1]);
      const page = gone(pull.pages.at(-1), [alias, "pullRequest", "commits"], firstOf(query));
      errors.push(...page.errors);
      const commits = page.copy as { nodes: unknown[] | null } | undefined;
      const timeline = structuredClone(pull.timeline[0]) as { nodes: unknown[] | null } | undefined;
      const part = partsGone[id];
      if (part && commits && timeline) {
        if (part === "pushes") commits.nodes = null;
        if (part === "push") commits.nodes = [null, ...(commits.nodes ?? []).slice(1)];
        if (part === "events") timeline.nodes = null;
        const where = part === "events" ? "timelineItems" : "commits";
        errors.push({
          message: limits,
          path: [alias, "pullRequest", where, "nodes", ...(part === "push" ? [0] : [])],
        });
      }
      data[alias as string] = {
        pullRequest: {
          number,
          title: `Change ${id}`,
          url: `https://github.com/${id.replace("#", "/pull/")}`,
          state: pull.state,
          isDraft: false,
          createdAt: iso(0),
          mergedAt: pull.state === "MERGED" ? (pull.ended ?? iso(90)) : null,
          closedAt: pull.state === "OPEN" ? null : (pull.ended ?? iso(90)),
          author: { login: "example-author" },
          headRefName: `branch-${number}`,
          headRepository: { nameWithOwner: id.split("#")[0] },
          commits,
          timelineItems: timeline,
        },
      };
    }
    return errors.length > 0 ? { data, errors } : { data };
  };
  return { graphql, batches, earlier, later, again };
}

const noGitHub: GitHubGraphql = async () => {
  throw new Error("This read has no pull requests to ask GitHub for.");
};

const noRest: GitHubRest = async () => {
  throw new Error("This read has no long CI suites to ask GitHub for.");
};

const tree = {
  "EX-1": { children: ["EX-2", "EX-3"] },
  "EX-2": { children: ["EX-4", "EX-5"] },
  "EX-3": { children: ["EX-6"] },
  "EX-4": {},
  "EX-5": {},
  "EX-6": {},
};
const depth: Record<string, number> = {
  "EX-1": 0,
  "EX-2": 1,
  "EX-3": 1,
  "EX-4": 2,
  "EX-5": 2,
  "EX-6": 2,
};

describe("readTree: the issue tree", () => {
  test("reads the root and every issue under it once, a level at a time", async () => {
    const dispatch = fakeDispatch(world(tree));
    const read = await readTree("EX-1", {
      dispatch: dispatch.get,
      github: noGitHub,
      rest: noRest,
      cacheDir: cacheDir(),
    });
    expect([...read.issues.keys()].sort()).toEqual(Object.keys(tree));
    expect(read.unknowns).toEqual([]);
    expect(dispatch.issueReads().map((key) => depth[key as string])).toEqual([0, 1, 1, 2, 2, 2]);
    expect(read.issues.get("EX-2")?.children).toEqual(["EX-4", "EX-5"]);
  });

  test("stops at maxIssues and names each issue it did not read, with the reason", async () => {
    const dispatch = fakeDispatch(world(tree));
    const read = await readTree("EX-1", {
      dispatch: dispatch.get,
      github: noGitHub,
      rest: noRest,
      cacheDir: cacheDir(),
      maxIssues: 4,
    });
    expect(dispatch.issueReads()).toHaveLength(4);
    expect(read.issues.size).toBe(4);
    for (const key of ["EX-1", "EX-2", "EX-3"]) expect(read.issues.has(key)).toBe(true);
    const skipped = Object.keys(tree).filter((key) => !read.issues.has(key));
    expect(read.unknowns).toEqual(
      skipped.map((key) => ({
        what: `Issue ${key}`,
        reason: "Not read: the page reads at most 4 issues of one tree.",
      }))
    );
    expect(skipped).toHaveLength(2);
  });

  test("an unreadable child issue is unknown with Dispatch's reason; the rest of the tree is read", async () => {
    const records = world({
      "EX-1": { children: ["EX-2", "EX-3"] },
      "EX-3": { children: ["EX-4"] },
      "EX-4": {},
    });
    records.set(
      "/api/v1/issues/EX-2",
      new Error("Dispatch refused /api/v1/issues/EX-2: issue not found")
    );
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: noGitHub,
      rest: noRest,
      cacheDir: cacheDir(),
    });
    expect([...read.issues.keys()].sort()).toEqual(["EX-1", "EX-3", "EX-4"]);
    expect(read.unknowns).toEqual([
      {
        what: "Issue EX-2",
        reason: expect.stringContaining("Dispatch refused /api/v1/issues/EX-2: issue not found"),
      },
    ]);
  });

  test("an unreadable root fails the read", async () => {
    const records = world({ "EX-2": {} });
    records.set(
      "/api/v1/issues/EX-1",
      new Error("Dispatch refused /api/v1/issues/EX-1: issue not found")
    );
    await expect(
      readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github: noGitHub,
        rest: noRest,
        cacheDir: cacheDir(),
      })
    ).rejects.toThrow("issue not found");
  });

  test("a child whose event log Dispatch does not return is marked unread; the rest is read", async () => {
    const records = world({ "EX-1": { children: ["EX-2", "EX-3"] }, "EX-2": {}, "EX-3": {} });
    records.set("/api/v1/issues/EX-2/events", new Error("Dispatch refused: timeout"));
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: noGitHub,
      rest: noRest,
      cacheDir: cacheDir(),
    });
    expect([...read.issues.keys()].sort()).toEqual(["EX-1", "EX-2", "EX-3"]);
    expect(read.issues.get("EX-2")?.unread).toBe(
      "Dispatch did not return its event log: Dispatch refused: timeout"
    );
    expect(read.issues.get("EX-3")?.unread).toBeUndefined();
  });

  test("a root whose event log Dispatch does not return fails the read", async () => {
    const records = world({ "EX-1": {} });
    records.set("/api/v1/issues/EX-1/events", new Error("Dispatch refused: timeout"));
    await expect(
      readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github: noGitHub,
        rest: noRest,
        cacheDir: cacheDir(),
      })
    ).rejects.toThrow("timeout");
  });
});

describe("trimEvent", () => {
  const base = { seq: 1, type: "ask.answered", created_at: iso(0) };
  test("an actor that acted through an agent keeps that agent: its session, else its key's name", () => {
    const person = { kind: "user", id: "avery@example.test" };
    expect(trimEvent({ ...base, actor: person, payload: {} }).actor).toEqual(person);
    expect(
      trimEvent({
        ...base,
        actor: { ...person, act: { session: "s-1", token_name: "k" } },
        payload: {},
      }).actor
    ).toEqual({ ...person, proxy: "s-1" });
    expect(
      trimEvent({ ...base, actor: { ...person, act: { token_name: "approver" } }, payload: {} })
        .actor
    ).toEqual({ ...person, proxy: "approver" });
  });

  test("keeps the asked person and the assignee; fields the history does not use go", () => {
    const event = trimEvent({
      ...base,
      actor: { kind: "session", id: "s-1" },
      payload: {
        asked_of: "kim@example.test",
        assignee: "avery@example.test",
        body: "x".repeat(900),
      },
    });
    expect(event.payload).toEqual({ asked_of: "kim@example.test", assignee: "avery@example.test" });
  });

  test("keeps the pull request links of the issue's creation and of an update of its links; other updates keep none", () => {
    const links = [
      { url: "https://github.com/acme/app/pull/3", kind: "github" },
      { url: "https://github.com/acme/app/actions/runs/99", kind: "url" },
      "https://github.com/acme/lib/pull/4#discussion",
      { kind: "url" },
    ];
    const kept = (type: string, changed: string[]) =>
      trimEvent({
        ...base,
        type,
        actor: { kind: "user", id: "a" },
        payload: { changed, external_links: links },
      }).payload.external_links;
    const pulls = [
      "https://github.com/acme/app/pull/3",
      "https://github.com/acme/lib/pull/4#discussion",
    ];
    expect(kept("issue.created", ["status"])).toEqual(pulls);
    expect(kept("issue.updated", ["external_links", "title"])).toEqual(pulls);
    expect(kept("issue.updated", ["title"])).toBeUndefined();
    expect(kept("comment.created", ["external_links"])).toBeUndefined();
  });

  // Fails if a session's host or title is kept whole: the cache keeps 300 characters of each.
  test("a session's host and title are kept to 300 characters each", () => {
    const event = trimEvent({
      ...base,
      actor: {
        kind: "session",
        id: "s-1",
        origin: { host: "h".repeat(301), session_title: "t".repeat(400) },
      },
      payload: {},
    });
    expect(event.actor.origin).toEqual({ host: "h".repeat(300), session_title: "t".repeat(300) });
  });
});

describe("readTree: event logs", () => {
  // 453 events, three of them of a skipped type: a read keeps all but those three.
  const log = comments(1, 453).map((event) =>
    [100, 250, 451].includes(event.seq) ? { ...event, type: "check.state_changed" } : event
  );

  test("pages the log 200 at a time after the last sequence number, leaving out the skipped types", async () => {
    const records = world({ "EX-1": { events: log } });
    const dispatch = fakeDispatch(records);
    const cache = cacheDir();
    const first = await readTree("EX-1", {
      dispatch: dispatch.get,
      github: noGitHub,
      rest: noRest,
      cacheDir: cache,
    });
    const pages = dispatch.eventReads("EX-1");
    expect(pages.map((page) => page.after)).toEqual(["0", "201", "402"]);
    for (const page of pages) {
      expect(page.limit).toBe("200");
      expect(page.exclude_types).toBe(skippedEventTypes.join(","));
    }
    expect(first.issues.get("EX-1")?.comments).toHaveLength(450);
    const cached = JSON.parse(
      await readFile(join(cache, "events-v6-EX-1.json"), "utf8")
    ) as RawEvent[];
    expect(cached).toHaveLength(450);
    expect(cached.some((event) => event.type === "check.state_changed")).toBe(false);
  });

  test("a second read asks only for the events after the cached last one", async () => {
    const records = world({ "EX-1": { events: log } });
    const cache = cacheDir();
    await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: noGitHub,
      rest: noRest,
      cacheDir: cache,
    });
    records.set("/api/v1/issues/EX-1/events", [...log, ...comments(454, 456)]);
    const dispatch = fakeDispatch(records);
    const second = await readTree("EX-1", {
      dispatch: dispatch.get,
      github: noGitHub,
      rest: noRest,
      cacheDir: cache,
    });
    expect(dispatch.eventReads("EX-1").map((page) => page.after)).toEqual(["453"]);
    expect(second.issues.get("EX-1")?.comments).toHaveLength(453);
    const cached = JSON.parse(
      await readFile(join(cache, "events-v6-EX-1.json"), "utf8")
    ) as RawEvent[];
    expect(cached.map((event) => event.seq).slice(-4)).toEqual([453, 454, 455, 456]);
  });

  test("an agent session's host and title reach its issue's record, and stay in the cache", async () => {
    const session = "22222222-3333-4444-8555-666666666666";
    const actor = {
      kind: "session",
      id: session,
      origin: { host: "box-a", session_title: "Legion implementer · EX-1", extra: "x" },
    };
    const records = world({
      "EX-1": {
        events: [
          { ...comments(1, 1)[0], actor: { kind: "session", id: session } },
          ...comments(2, 3).map((event) => ({ ...event, actor })),
        ] as RawEvent[],
      },
    });
    const cache = cacheDir();
    const read = () =>
      readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github: noGitHub,
        rest: noRest,
        cacheDir: cache,
      });
    const first = await read();
    const expected = { id: session, host: "box-a", title: "Legion implementer · EX-1" };
    expect(first.issues.get("EX-1")?.sessions).toEqual([expect.objectContaining(expected)]);
    const cached = JSON.parse(
      await readFile(join(cache, "events-v6-EX-1.json"), "utf8")
    ) as RawEvent[];
    expect(cached.map((event) => event.actor.origin)).toEqual([
      undefined,
      { host: "box-a", session_title: "Legion implementer · EX-1" },
      { host: "box-a", session_title: "Legion implementer · EX-1" },
    ]);
    // A second read takes the events from the cache and finds the same host and title.
    expect((await read()).issues.get("EX-1")?.sessions).toEqual([
      expect.objectContaining(expected),
    ]);
  });

  // Fails if a cache of the earlier form, which kept no host or title, is read as the log: its
  // sessions would have neither until their next event.
  test("a cache of the earlier form, which kept no host or title, is not read", async () => {
    const session = "22222222-3333-4444-8555-666666666666";
    const origin = { host: "box-a", session_title: "Legion implementer · EX-1" };
    const events = comments(1, 3).map((event) => ({
      ...event,
      actor: { kind: "session", id: session },
    }));
    const records = world({
      "EX-1": {
        events: events.map((event) => ({
          ...event,
          actor: { ...event.actor, origin },
        })) as RawEvent[],
      },
    });
    const cache = cacheDir();
    mkdirSync(cache, { recursive: true, mode: 0o700 });
    await writeFile(join(cache, "events-v5-EX-1.json"), JSON.stringify(events));
    const dispatch = fakeDispatch(records);
    const read = await readTree("EX-1", {
      dispatch: dispatch.get,
      github: noGitHub,
      rest: noRest,
      cacheDir: cache,
    });
    expect(dispatch.eventReads("EX-1").map((page) => page.after)).toEqual(["0"]);
    expect(read.issues.get("EX-1")?.sessions).toEqual([
      expect.objectContaining({ id: session, host: "box-a", title: "Legion implementer · EX-1" }),
    ]);
  });

  // Fails if two reads that keep one file at once share a temporary name: one rename then finds no
  // file, and its whole read fails. Here two reads of one tree and one of a tree under it run in
  // one process. It also fails if a kept record is readable by another account.
  test("reads that keep one issue's log at once all end, and keep it for this account alone", async () => {
    const records = world({ "EX-1": { children: ["EX-2"] }, "EX-2": {} });
    for (let round = 0; round < 20; round++) {
      const cache = cacheDir();
      const options = {
        dispatch: fakeDispatch(records).get,
        github: noGitHub,
        rest: noRest,
        cacheDir: cache,
      };
      const reads = await Promise.allSettled(
        ["EX-1", "EX-1", "EX-2"].map((root) => readTree(root, options))
      );
      expect(reads.map((read) => read.status)).toEqual(["fulfilled", "fulfilled", "fulfilled"]);
      expect((await readdir(cache)).sort()).toEqual(["events-v6-EX-1.json", "events-v6-EX-2.json"]);
      expect((await stat(join(cache, "events-v6-EX-1.json"))).mode & 0o777).toBe(0o600);
    }
  });

  // Fails if a failed write leaves its temporary file in the cache, or if the read goes on as if
  // its records were kept. Here the log's name is taken by a directory, so the rename fails.
  test("a failed write removes its temporary file and fails the read", async () => {
    const cache = cacheDir();
    mkdirSync(join(cache, "events-v6-EX-1.json"), { recursive: true });
    chmodSync(cache, 0o700);
    const failed = await readTree("EX-1", {
      dispatch: fakeDispatch(world({ "EX-1": {} })).get,
      github: noGitHub,
      rest: noRest,
      cacheDir: cache,
    }).then(
      () => null,
      (cause: unknown) => cause
    );
    expect(failed).toBeInstanceOf(Error);
    expect(await readdir(cache)).toEqual(["events-v6-EX-1.json"]);
  });

  // Fails if a cache directory that another account owns or can use is used: records put there
  // would be served, and records there could be read. A link is refused however it is named,
  // with a trailing `/` or `/.` too. The control: the same directory, private and this account's
  // own, is used, and its record is read.
  test("a cache directory that another account owns or can use is refused, in words that name no path", async () => {
    const session = "22222222-3333-4444-8555-666666666666";
    const planted = comments(1, 1).map((event) => ({
      ...event,
      actor: { kind: "session", id: session, origin: { host: "box-p", session_title: "Planted" } },
    }));
    const cache = cacheDir();
    mkdirSync(cache, { mode: 0o700 });
    await writeFile(join(cache, "events-v6-EX-1.json"), JSON.stringify(planted));
    const link = cacheDir();
    symlinkSync(cache, link);
    const read = (directory: string) =>
      readTree("EX-1", {
        dispatch: fakeDispatch(world({ "EX-1": {} })).get,
        github: noGitHub,
        rest: noRest,
        cacheDir: directory,
      });
    const refused = async (directory: string) => {
      const error = await read(directory).then(
        () => null,
        (cause: unknown) => cause
      );
      expect(error).toBeInstanceOf(PlainReadError);
      expect((error as Error).message).toContain("ACTIVITY_ISSUE_ROWS_CACHE");
      expect((error as Error).message).not.toContain(directory);
    };
    for (const mode of [0o777, 0o770, 0o750, 0o705]) {
      chmodSync(cache, mode);
      await refused(cache);
    }
    chmodSync(cache, 0o700);
    await refused(link);
    await refused(`${link}/`);
    await refused(`${link}/.`);
    const uid = process.getuid?.() ?? 0;
    const getuid = spyOn(process, "getuid").mockReturnValue(uid + 1);
    try {
      await refused(cache);
    } finally {
      getuid.mockRestore();
    }
    expect((await read(cache)).issues.get("EX-1")?.sessions).toEqual([
      expect.objectContaining({ id: session, title: "Planted" }),
    ]);
  });
});

describe("readTree: pull requests", () => {
  test("asks GitHub per owner, at most `batch` pull requests a query, each pull request once", async () => {
    const ids = [
      "example-org/example-repo#1",
      "example-org/example-repo#2",
      "example-org/example-repo#3",
      "example-org/example-repo#4",
      "example-org/example-site#5",
      "example-team/example-tool#6",
      "example-team/example-tool#7",
    ];
    const records = world({
      "EX-1": { children: ["EX-2"], pulls: ids.slice(0, 3) },
      // EX-2 links #1 again: one pull request, read once.
      "EX-2": { pulls: [ids[0] as string, ...ids.slice(3)] },
    });
    const github = fakeGitHub(Object.fromEntries(ids.map((id) => [id, pullOnGitHub("OPEN")])));
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: github.graphql,
      rest: noRest,
      cacheDir: cacheDir(),
      batch: 2,
    });
    for (const { owner, ids: asked } of github.batches) {
      expect(asked.length).toBeLessThanOrEqual(2);
      for (const id of asked) expect(id.split("/")[0]).toBe(owner);
    }
    expect(github.batches.flatMap((call) => call.ids).sort()).toEqual([...ids].sort());
    expect(github.batches.filter((call) => call.owner === "example-org")).toHaveLength(3);
    expect(github.batches.filter((call) => call.owner === "example-team")).toHaveLength(1);
    expect([...read.pulls.keys()].sort()).toEqual([...ids].sort());
    for (const pull of read.pulls.values()) expect(pull.node?.state).toBe("OPEN");
  });

  test("asks one pull request a query unless told otherwise, up to four queries at once", async () => {
    const ids = Array.from({ length: 6 }, (_, index) => `example-org/example-repo#${index + 1}`);
    const records = world({ "EX-1": { pulls: ids } });
    const github = fakeGitHub(Object.fromEntries(ids.map((id) => [id, pullOnGitHub("OPEN")])));
    let running = 0;
    let most = 0;
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: async (query, owner) => {
        running += 1;
        most = Math.max(most, running);
        try {
          // One turn of the microtask queue: the queries asked together are all running here.
          await Promise.resolve();
          return await github.graphql(query, owner);
        } finally {
          running -= 1;
        }
      },
      rest: noRest,
      cacheDir: cacheDir(),
    });
    expect(github.batches.map((call) => call.ids.length)).toEqual([1, 1, 1, 1, 1, 1]);
    expect(github.batches.flatMap((call) => call.ids).sort()).toEqual([...ids].sort());
    expect(most).toBe(4);
    for (const id of ids) expect(read.pulls.get(id)?.node?.state).toBe("OPEN");
  });

  test("a link that names no pull request GitHub can be asked for is not known with the reason, and the rest is read", async () => {
    const fine = "example-org/example-repo#12";
    const actor = { kind: "user", id: "avery.lee@example.test" };
    const records = world({
      "EX-1": {
        pulls: [fine],
        events: [
          { seq: 1, type: "issue.created", created_at: iso(0), actor, payload: {} },
          {
            seq: 2,
            type: "issue.pull_request_attribution_changed",
            created_at: iso(5),
            actor,
            payload: { repo: "example-org/example repo", number: 7, to: "EX-1", from: null },
          },
        ],
      },
    });
    const github = fakeGitHub({ [fine]: pullOnGitHub("OPEN") });
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: github.graphql,
      rest: noRest,
      cacheDir: cacheDir(),
    });
    expect(read.issues.get("EX-1")?.pulls.map((link) => link.id)).toContain(
      "example-org/example repo#7"
    );
    expect(github.batches.flatMap((call) => call.ids)).toEqual([fine]);
    expect(read.pulls.get(fine)?.node?.state).toBe("OPEN");
    expect(read.unknowns).toEqual([
      {
        what: "Pull request example-org/example repo#7",
        reason: "Not read: the link does not name a pull request GitHub can be asked for.",
      },
    ]);
  });

  test("a pull request whose earlier commits GitHub left out has its push times read from the Actions runs of its branch, kept once read after it closed", async () => {
    const id = "example-org/example-repo#12";
    const cut = pullOnGitHub("CLOSED");
    // GitHub lists at most 250 commits of a pull request: it says how many there are.
    cut.pages = cut.pages.map((page) => ({ ...page, totalCount: 300 }));
    const records = world({ "EX-1": { pulls: [id] } });
    // 150 runs, newest first: two for each of 75 pushes.
    const runs = Array.from({ length: 150 }, (_, i) => ({
      head_sha: `sha-${Math.floor(i / 2)}`,
      created_at: iso(200 - i),
    }));
    const paths: string[] = [];
    const rest: GitHubRest = async (path, owner) => {
      paths.push(`${owner} ${path}`);
      const match =
        /^repos\/example-org\/example-repo\/actions\/runs\?branch=branch-12&per_page=100(?:&page=(\d+))?$/.exec(
          path
        );
      if (!match) throw new Error(`Not an Actions runs path: ${path}`);
      const page = Number(match[1] ?? 1);
      return { total_count: runs.length, workflow_runs: runs.slice((page - 1) * 100, page * 100) };
    };
    const cache = cacheDir();
    const options = {
      dispatch: fakeDispatch(records).get,
      github: fakeGitHub({ [id]: cut }).graphql,
      rest,
      cacheDir: cache,
    };
    const read = await readTree("EX-1", options);
    const entry = read.pulls.get(id)?.pushTimes;
    expect(
      entry &&
        "times" in entry && [entry.times.length, entry.complete, entry.times[0], entry.times.at(-1)]
    ).toEqual([75, true, iso(51), iso(199)]);
    expect(paths).toEqual([
      "example-org repos/example-org/example-repo/actions/runs?branch=branch-12&per_page=100",
      "example-org repos/example-org/example-repo/actions/runs?branch=branch-12&per_page=100&page=2",
    ]);
    // Read after it closed: the next read keeps them and does not ask again.
    const again = await readTree("EX-1", options);
    expect(paths).toHaveLength(2);
    expect(again.pulls.get(id)?.pushTimes).toEqual(entry);
    // With fewer pages allowed than GitHub lists, pushes before the earliest run read are not known.
    const short = await readTree("EX-1", { ...options, cacheDir: cacheDir(), maxRunPages: 1 });
    const part = short.pulls.get(id)?.pushTimes;
    expect(part && "times" in part && [part.times.length, part.complete]).toEqual([50, false]);
  });

  test("a pull request GitHub did not return is null with GitHub's words, never left out", async () => {
    const fine = "example-org/example-repo#12";
    const missing = "example-org/example-repo#13";
    const unreachable = "example-team/example-tool#3";
    const records = world({ "EX-1": { pulls: [fine, missing, unreachable] } });
    const github = fakeGitHub(
      {
        [fine]: pullOnGitHub("OPEN"),
        [missing]: pullOnGitHub("OPEN"),
        [unreachable]: pullOnGitHub("OPEN"),
      },
      {
        refused: { [missing]: "Could not resolve to a PullRequest with the number of 13." },
        down: { "example-team": "GitHub gave no answer: connection reset" },
      }
    );
    const cache = cacheDir();
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: github.graphql,
      rest: noRest,
      cacheDir: cache,
    });
    expect(read.pulls.size).toBe(3);
    expect(read.pulls.get(fine)).toMatchObject({ node: { state: "OPEN" }, error: null });
    expect(read.pulls.get(missing)).toMatchObject({
      node: null,
      error: "Could not resolve to a PullRequest with the number of 13.",
    });
    expect(read.pulls.get(unreachable)).toMatchObject({
      node: null,
      error: "GitHub gave no answer: connection reset",
    });
    // A pull request GitHub did not return is asked for again on the next read.
    const again = fakeGitHub({
      [fine]: pullOnGitHub("MERGED"),
      [missing]: pullOnGitHub("CLOSED"),
      [unreachable]: pullOnGitHub("OPEN"),
    });
    const second = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: again.graphql,
      rest: noRest,
      cacheDir: cache,
    });
    expect(again.batches.flatMap((call) => call.ids).sort()).toEqual(
      [fine, missing, unreachable].sort()
    );
    expect(second.pulls.get(missing)?.node?.state).toBe("CLOSED");
  });

  test("a merged pull request comes from the cache; an open or closed one is read again, since a closed one can reopen", async () => {
    const merged = "example-org/example-repo#21";
    const closed = "example-org/example-repo#22";
    const open = "example-org/example-repo#23";
    const records = world({ "EX-1": { pulls: [merged, closed, open] } });
    const onGitHub = {
      [merged]: pullOnGitHub("MERGED"),
      [closed]: pullOnGitHub("CLOSED"),
      [open]: pullOnGitHub("OPEN"),
    };
    const cache = cacheDir();
    const first = fakeGitHub(onGitHub);
    await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: first.graphql,
      rest: noRest,
      cacheDir: cache,
    });
    expect(first.batches.flatMap((call) => call.ids).sort()).toEqual([merged, closed, open]);
    const second = fakeGitHub(onGitHub);
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: second.graphql,
      rest: noRest,
      cacheDir: cache,
    });
    expect(second.batches.flatMap((call) => call.ids).sort()).toEqual([closed, open]);
    expect(read.pulls.get(merged)?.node?.state).toBe("MERGED");
    expect(read.pulls.get(closed)?.node?.state).toBe("CLOSED");
    expect(read.pulls.get(open)?.node?.state).toBe("OPEN");
  });

  test("reads earlier pushes a page at a time, at most maxCommitPages pages", async () => {
    const long = "example-org/example-repo#31";
    const short = "example-org/example-repo#32";
    const records = world({ "EX-1": { pulls: [long, short] } });
    const github = fakeGitHub({
      [long]: pullOnGitHub("MERGED", 5),
      [short]: pullOnGitHub("MERGED", 2),
    });
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: github.graphql,
      rest: noRest,
      cacheDir: cacheDir(),
      maxCommitPages: 2,
    });
    expect(github.earlier.filter((call) => call.id === long).map((call) => call.before)).toEqual([
      "cursor-4",
      "cursor-3",
    ]);
    expect(github.earlier.filter((call) => call.id === short).map((call) => call.before)).toEqual([
      "cursor-1",
    ]);
    for (const call of github.earlier) expect(call.owner).toBe("example-org");
    const oids = (id: string) =>
      read.pulls.get(id)?.node?.commits.nodes.map((node) => node.commit.oid);
    expect(oids(long)).toEqual([
      "push-2-0",
      "push-2-1",
      "push-3-0",
      "push-3-1",
      "push-4-0",
      "push-4-1",
    ]);
    expect(oids(short)).toEqual(["push-0-0", "push-0-1", "push-1-0", "push-1-1"]);
  });

  test("a merged pull request whose earlier pushes GitHub did not return is read again", async () => {
    const thrown = "example-org/example-repo#41";
    const empty = "example-org/example-repo#42";
    const records = world({ "EX-1": { pulls: [thrown, empty] } });
    const onGitHub = { [thrown]: pullOnGitHub("MERGED", 2), [empty]: pullOnGitHub("MERGED", 2) };
    const cache = cacheDir();
    const read = (github: GitHubGraphql) =>
      readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github,
        rest: noRest,
        cacheDir: cache,
      });

    const first = fakeGitHub(onGitHub, { pushesDown: { [thrown]: "throws", [empty]: "errors" } });
    const short = await read(first.graphql);
    expect(first.earlier.map((call) => call.id).sort()).toEqual([thrown, empty]);
    // This read shows what GitHub gave: the latest pushes, with earlier ones still to read.
    for (const id of [thrown, empty]) {
      expect(short.pulls.get(id)?.node?.commits.nodes).toHaveLength(2);
      expect(short.pulls.get(id)?.node?.commits.pageInfo?.hasPreviousPage).toBe(true);
    }

    const second = fakeGitHub(onGitHub);
    const whole = await read(second.graphql);
    expect(second.batches.flatMap((call) => call.ids).sort()).toEqual([thrown, empty]);
    for (const id of [thrown, empty])
      expect(whole.pulls.get(id)?.node?.commits.nodes).toHaveLength(4);

    const third = fakeGitHub(onGitHub);
    const cached = await read(third.graphql);
    expect(third.batches).toEqual([]);
    for (const id of [thrown, empty])
      expect(cached.pulls.get(id)?.node?.commits.nodes).toHaveLength(4);
  });

  test("a closed pull request cached before its author was read is read again once", async () => {
    const merged = "example-org/example-repo#51";
    const records = world({ "EX-1": { pulls: [merged] } });
    const onGitHub = { [merged]: pullOnGitHub("MERGED") };
    const cache = cacheDir();
    const read = (github: GitHubGraphql) =>
      readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github,
        rest: noRest,
        cacheDir: cache,
      });
    await read(fakeGitHub(onGitHub).graphql);
    // Make the cached record one written before the author was asked for.
    const files = (await readdir(cache)).filter((name) => name.startsWith("pull-"));
    expect(files).toHaveLength(1);
    const path = join(cache, files[0] as string);
    const saved = JSON.parse(await readFile(path, "utf8"));
    expect(saved.node.author).toEqual({ login: "example-author" });
    delete saved.node.author;
    await writeFile(path, JSON.stringify(saved));

    const second = fakeGitHub(onGitHub);
    const again = await read(second.graphql);
    expect(second.batches.flatMap((call) => call.ids)).toEqual([merged]);
    expect(again.pulls.get(merged)?.node?.author).toEqual({ login: "example-author" });
    const third = fakeGitHub(onGitHub);
    await read(third.graphql);
    expect(third.batches).toEqual([]);
  });

  test("reads later events a page at a time, at most maxTimelinePages pages; a cut keeps its cursor", async () => {
    const long = "example-org/example-repo#61";
    const short = "example-org/example-repo#62";
    const records = world({ "EX-1": { pulls: [long, short] } });
    const github = fakeGitHub({
      [long]: pullOnGitHub("MERGED", 1, 4),
      [short]: pullOnGitHub("MERGED", 1, 3),
    });
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: github.graphql,
      rest: noRest,
      cacheDir: cacheDir(),
      maxTimelinePages: 2,
    });
    // The two pull requests are read at once: each one's pages are asked in order.
    for (const id of [long, short])
      expect(github.later.filter((call) => call.id === id).map((call) => call.after)).toEqual([
        "events-0",
        "events-1",
      ]);
    expect(github.later).toHaveLength(4);
    const reviewers = (id: string) =>
      read.pulls.get(id)?.node?.timelineItems.nodes.map((item) => item.author?.login);
    expect(reviewers(long)).toEqual(["reviewer-0", "reviewer-1", "reviewer-2"]);
    expect(read.pulls.get(long)?.node?.timelineItems.pageInfo).toEqual({
      hasNextPage: true,
      endCursor: "events-2",
    });
    expect(reviewers(short)).toEqual(["reviewer-0", "reviewer-1", "reviewer-2"]);
    expect(read.pulls.get(short)?.node?.timelineItems.pageInfo.hasNextPage).toBe(false);
  });

  test("a merged pull request cached before reviewer kinds or its events cursor were read is read again once", async () => {
    const noKind = "example-org/example-repo#71";
    const noCursor = "example-org/example-repo#72";
    const records = world({ "EX-1": { pulls: [noKind, noCursor] } });
    const onGitHub = {
      [noKind]: pullOnGitHub("MERGED"),
      [noCursor]: pullOnGitHub("MERGED", 1, 2),
    };
    const cache = cacheDir();
    const read = (github: GitHubGraphql) =>
      readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github,
        rest: noRest,
        cacheDir: cache,
        maxTimelinePages: 0,
      });
    await read(fakeGitHub(onGitHub).graphql);
    const settled = fakeGitHub(onGitHub);
    await read(settled.graphql);
    expect(settled.batches).toEqual([]);
    // Make each cached record one written before that field was asked for.
    const files = (await readdir(cache)).filter((name) => name.startsWith("pull-"));
    expect(files).toHaveLength(2);
    for (const name of files) {
      const path = join(cache, name);
      const saved = JSON.parse(await readFile(path, "utf8"));
      const timeline = saved.node.timelineItems;
      if (saved.id === noKind) {
        expect(timeline.nodes[0].author.__typename).toBe("User");
        delete timeline.nodes[0].author.__typename;
      } else {
        expect(timeline.pageInfo).toEqual({ hasNextPage: true, endCursor: "events-0" });
        delete timeline.pageInfo.endCursor;
      }
      await writeFile(path, JSON.stringify(saved));
    }

    const second = fakeGitHub(onGitHub);
    await read(second.graphql);
    expect(second.batches.flatMap((call) => call.ids).sort()).toEqual([noKind, noCursor]);
    const third = fakeGitHub(onGitHub);
    await read(third.graphql);
    expect(third.batches).toEqual([]);
  });

  test("a pull request linked after the issue was created counts from the update that linked it, read through Dispatch's whole snapshots", async () => {
    const early = "example-org/example-repo#81";
    const late = "example-org/example-repo#82";
    const url = (id: string) => `https://github.com/${id.replace("#", "/pull/")}`;
    // Dispatch's issue.created and issue.updated payloads hold the whole issue, links included.
    const snapshot = (
      seq: number,
      type: string,
      minutes: number,
      changed: string[],
      ids: string[]
    ) => ({
      seq,
      type,
      created_at: iso(minutes),
      actor: { kind: "user", id: "avery.lee@example.test" },
      payload: {
        changed,
        status: "in_progress",
        closed_at: null,
        external_links: [
          ...ids.map((id) => ({ url: url(id), kind: "github" })),
          { url: "https://github.com/example-org/example-repo/actions/runs/9", kind: "url" },
        ],
      },
    });
    const records = world({
      "EX-1": {
        pulls: [early, late],
        events: [
          snapshot(1, "issue.created", 0, ["status"], [early]),
          snapshot(2, "issue.updated", 10, ["title"], [early]),
          snapshot(3, "issue.updated", 30, ["external_links"], [early, late]),
          snapshot(4, "issue.updated", 50, ["status"], [early, late]),
        ],
      },
    });
    const cache = cacheDir();
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: fakeGitHub({ [early]: pullOnGitHub("OPEN"), [late]: pullOnGitHub("OPEN") }).graphql,
      rest: noRest,
      cacheDir: cache,
    });
    expect(read.issues.get("EX-1")?.pulls).toEqual([
      { id: early, linkedAt: t0, links: [{ from: t0, to: null }] },
      { id: late, linkedAt: t0 + 30 * 60_000, links: [{ from: t0 + 30 * 60_000, to: null }] },
    ]);
    // The cache keeps the pull request links of the creation and the update of the links only.
    const cached = JSON.parse(
      await readFile(join(cache, "events-v6-EX-1.json"), "utf8")
    ) as RawEvent[];
    expect(cached.map((event) => event.payload.external_links)).toEqual([
      [url(early)],
      undefined,
      [url(early), url(late)],
      undefined,
    ]);
  });
});

let runIds = 0;
/** A GitHub Actions check suite from `from` to `to` (ISO times), of a workflow run of its own. */
const actionsSuite = (
  from: string,
  to: string,
  conclusion = "SUCCESS",
  { name = "CI", runAttempt = 1 } = {}
): SuiteOnGitHub => ({
  createdAt: from,
  updatedAt: to,
  status: "COMPLETED",
  conclusion,
  app: { slug: "github-actions" },
  workflowRun: { databaseId: ++runIds, runAttempt, workflow: { name } },
});

/** A pull request whose pushes, oldest first, carry these check suites; it ends at minute 5000. */
function pullWithSuites(
  pushes: Record<string, SuiteOnGitHub[]>,
  state: PullOnGitHub["state"] = "MERGED"
): PullOnGitHub {
  const entries = Object.entries(pushes);
  return {
    state,
    ended: iso(5000),
    pages: [
      {
        totalCount: entries.length,
        pageInfo: { hasPreviousPage: false, startCursor: "cursor-0" },
        nodes: entries.map(([oid, suites]) => ({
          commit: {
            oid,
            committedDate: suites[0]?.createdAt ?? iso(0),
            checkSuites: { nodes: suites },
          },
        })),
      },
    ],
    timeline: [{ pageInfo: { hasNextPage: false }, nodes: [] }],
  };
}

/** A check run as GitHub's REST API sends it. */
type RunOnGitHub = {
  name: string;
  status: string;
  conclusion: string | null;
  started_at: string;
  completed_at: string | null;
  app: { slug: string };
};

/** A check run from `from` to `to` (ISO times), or still going. */
function wireRun(
  from: string,
  to: string | null,
  { conclusion = "success", slug = "github-actions" } = {}
): RunOnGitHub {
  return {
    name: "build",
    status: to === null ? "in_progress" : "completed",
    conclusion: to === null ? null : conclusion,
    started_at: from,
    completed_at: to,
    app: { slug },
  };
}

/** An attempt of a workflow run as GitHub's REST API sends it. */
type AttemptOnGitHub = {
  run_attempt: number;
  status: string;
  conclusion: string | null;
  created_at: string;
  run_started_at: string;
  updated_at: string;
};

/** Attempt `number` of a workflow run, from `from` to `to` (ISO times), ended `conclusion`. */
const wireAttempt = (
  number: number,
  from: string,
  to: string,
  conclusion = "failure"
): AttemptOnGitHub => ({
  run_attempt: number,
  status: "completed",
  conclusion,
  created_at: from,
  run_started_at: from,
  updated_at: to,
});

/**
 * A GitHub REST reader over the check runs of each commit, a hundred a page, and over the
 * attempts of each workflow run (by run id); a commit or run whose answer is an Error throws it.
 * Each call yields once before it answers, so calls started together overlap; `most` is the most
 * calls at once.
 */
function fakeRest(
  runs: Record<string, RunOnGitHub[] | Error>,
  attempts: Record<string, AttemptOnGitHub[] | Error> = {}
) {
  const calls: { path: string; owner: string }[] = [];
  let going = 0;
  let most = 0;
  const rest: GitHubRest = async (path, owner) => {
    calls.push({ path, owner });
    going += 1;
    most = Math.max(most, going);
    try {
      await Promise.resolve();
      const rerun = /^repos\/[\w.-]+\/[\w.-]+\/actions\/runs\/(\d+)\/attempts\/(\d+)$/.exec(path);
      if (rerun) {
        const answer = attempts[rerun[1] as string];
        if (answer === undefined) throw new Error(`No run ${rerun[1]}`);
        if (answer instanceof Error) throw answer;
        const found = answer.find((item) => item.run_attempt === Number(rerun[2]));
        if (!found) throw new Error(`HTTP 404: Not Found`);
        return found;
      }
      const match =
        /^repos\/[\w.-]+\/[\w.-]+\/commits\/([\w-]+)\/check-runs\?per_page=100&filter=all(?:&page=(\d+))?$/.exec(
          path
        );
      if (!match) throw new Error(`Not a check runs path: ${path}`);
      const answer = runs[match[1] as string];
      if (answer === undefined) throw new Error(`No commit ${match[1]}`);
      if (answer instanceof Error) throw answer;
      const page = Number(match[2] ?? 1);
      return { total_count: answer.length, check_runs: answer.slice((page - 1) * 100, page * 100) };
    } finally {
      going -= 1;
    }
  };
  return {
    rest,
    calls,
    most: () => most,
    oids: () => calls.map((call) => call.path.split("/")[4]),
  };
}

const minute = (minutes: number) => t0 + minutes * 60_000;

/** The CI waits of a pull request read: from, to and what. */
const ciOf = (record: PullRecord | undefined) =>
  pullWaits(record as PullRecord, Date.UTC(2027, 0, 1))
    .filter((item) => item.state === "ci")
    .map((item) => [item.from, item.to, item.what]);

describe("readTree: check runs of long CI suites", () => {
  test("a push whose Actions suites span over an hour has its Actions check runs read, and its CI is their union; a short one is not read", async () => {
    const id = "example-org/example-repo#81";
    const github = fakeGitHub({
      [id]: pullWithSuites({
        long1: [actionsSuite(iso(0), iso(300))],
        short1: [actionsSuite(iso(310), iso(330))],
      }),
    });
    const rest = fakeRest({
      long1: [
        wireRun(iso(0), iso(10)),
        wireRun(iso(5), iso(20)),
        wireRun(iso(200), iso(230), { conclusion: "failure" }),
        wireRun(iso(0), iso(290), { slug: "other-app" }),
      ],
    });
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(world({ "EX-1": { pulls: [id] } })).get,
      github: github.graphql,
      rest: rest.rest,
      cacheDir: cacheDir(),
    });
    expect(rest.calls).toEqual([
      {
        path: "repos/example-org/example-repo/commits/long1/check-runs?per_page=100&filter=all",
        owner: "example-org",
      },
    ]);
    const record = read.pulls.get(id);
    expect(record?.checkRuns).toEqual({
      long1: {
        readAt: expect.any(String),
        runs: [
          { startedAt: iso(0), completedAt: iso(10), status: "completed", conclusion: "success" },
          { startedAt: iso(5), completedAt: iso(20), status: "completed", conclusion: "success" },
          {
            startedAt: iso(200),
            completedAt: iso(230),
            status: "completed",
            conclusion: "failure",
          },
        ],
      },
    });
    expect(ciOf(record)).toEqual([
      [minute(0), minute(20), "Checks ran"],
      [minute(200), minute(230), "Checks ran"],
      [minute(310), minute(330), "Checks ran"],
    ]);
  });

  test("a read GitHub did not answer keeps the suite span and says so, never zero, and is asked again", async () => {
    const down = "example-org/example-repo#82";
    const none = "example-org/example-repo#83";
    const onGitHub = {
      [down]: pullWithSuites({ long2: [actionsSuite(iso(0), iso(300))] }),
      [none]: pullWithSuites({ long3: [actionsSuite(iso(0), iso(300))] }),
    };
    const cache = cacheDir();
    const read = (rest: GitHubRest) =>
      readTree("EX-1", {
        dispatch: fakeDispatch(world({ "EX-1": { pulls: [down, none] } })).get,
        github: fakeGitHub(onGitHub).graphql,
        rest,
        cacheDir: cache,
      });
    const first = await read(
      fakeRest({
        long2: new Error("HTTP 502: Bad Gateway\nmore words"),
        // GitHub lists only another app's runs: no Actions time read, so not zero either.
        long3: [wireRun(iso(0), iso(5), { slug: "other-app" })],
      }).rest
    );
    expect(first.pulls.get(down)?.checkRuns?.long2).toEqual({
      readAt: expect.any(String),
      error: "HTTP 502: Bad Gateway",
    });
    expect(first.pulls.get(none)?.checkRuns?.long3).toEqual({
      readAt: expect.any(String),
      runs: [],
    });
    const spans = [down, none].map((id) =>
      pullWaits(first.pulls.get(id) as PullRecord, Date.UTC(2027, 0, 1))
        .filter((item) => item.state === "ci")
        .map((item) => [item.from, item.to, item.what, item.reason])
    );
    expect(spans).toEqual([
      [
        [
          minute(0),
          minute(300),
          "Checks ran (may include idle time)",
          "Push long2: GitHub did not return its check runs (HTTP 502: Bad Gateway). This time runs from when its checks were queued to when the last one ended, which can hold hours in which no check ran.",
        ],
      ],
      [
        [
          minute(0),
          minute(300),
          "Checks ran (may include idle time)",
          "Push long3: GitHub listed no Actions check runs for it. This time runs from when its checks were queued to when the last one ended, which can hold hours in which no check ran.",
        ],
      ],
    ]);

    // The failed read is asked again; the empty list is GitHub's answer and is kept.
    const up = fakeRest({ long2: [wireRun(iso(0), iso(10))] });
    const second = await read(up.rest);
    expect(up.oids()).toEqual(["long2"]);
    expect(ciOf(second.pulls.get(down))).toEqual([[minute(0), minute(10), "Checks ran"]]);
  });

  test("reads check runs a hundred a page; a push with more runs than it reads keeps its suite span", async () => {
    const id = "example-org/example-repo#84";
    const many = Array.from({ length: 130 }, (_, index) =>
      wireRun(iso(index), iso(index + 1), { slug: index % 2 === 0 ? "github-actions" : "other" })
    );
    const onGitHub = { [id]: pullWithSuites({ big: [actionsSuite(iso(0), iso(300))] }) };
    const read = (maxCheckRunPages: number) => {
      const rest = fakeRest({ big: many });
      return readTree("EX-1", {
        dispatch: fakeDispatch(world({ "EX-1": { pulls: [id] } })).get,
        github: fakeGitHub(onGitHub).graphql,
        rest: rest.rest,
        cacheDir: cacheDir(),
        maxCheckRunPages,
      }).then((records) => ({ records, rest }));
    };
    const whole = await read(2);
    expect(whole.rest.calls.map((call) => call.path.split("filter=all")[1])).toEqual([
      "",
      "&page=2",
    ]);
    const runs = whole.records.pulls.get(id)?.checkRuns?.big;
    expect(runs && "runs" in runs ? runs.runs.length : null).toBe(65);

    const cut = await read(1);
    expect(cut.rest.calls).toHaveLength(1);
    expect(cut.records.pulls.get(id)?.checkRuns?.big).toEqual({
      readAt: expect.any(String),
      error: "GitHub lists 130 check runs on this push; the page reads 100.",
    });
    expect(ciOf(cut.records.pulls.get(id))).toEqual([
      [minute(0), minute(300), "Checks ran (may include idle time)"],
    ]);
  });

  test("the cache keeps check runs: a later read asks only for a push whose suites changed since or whose runs were still going", async () => {
    const merged = "example-org/example-repo#85";
    const open = "example-org/example-repo#86";
    const records = world({ "EX-1": { pulls: [merged, open] } });
    const going = { ...actionsSuite(iso(400), iso(400)), status: "IN_PROGRESS", conclusion: null };
    const onGitHub = {
      [merged]: pullWithSuites({ m1: [actionsSuite(iso(0), iso(300))] }),
      [open]: pullWithSuites({ o1: [actionsSuite(iso(0), iso(300))], o2: [going] }, "OPEN"),
    };
    const runs = {
      m1: [wireRun(iso(0), iso(10))],
      o1: [wireRun(iso(0), iso(20))],
      o2: [wireRun(iso(400), null)],
    };
    const cache = cacheDir();
    const read = async () => {
      const github = fakeGitHub(onGitHub);
      const rest = fakeRest(runs);
      const result = await readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github: github.graphql,
        rest: rest.rest,
        cacheDir: cache,
      });
      return { result, rest, asked: github.batches.flatMap((call) => call.ids) };
    };

    const first = await read();
    expect(first.rest.oids().sort()).toEqual(["m1", "o1", "o2"]);
    // The merged one comes from the cache and the open one is read again; only the run still
    // going is asked for again.
    const second = await read();
    expect(second.asked).toEqual([open]);
    expect(second.rest.oids()).toEqual(["o2"]);
    expect(ciOf(second.result.pulls.get(merged))).toEqual([[minute(0), minute(10), "Checks ran"]]);
    expect(ciOf(second.result.pulls.get(open))[0]).toEqual([minute(0), minute(20), "Checks ran"]);

    // A merged record cached before check runs were read, and an open one whose runs were read
    // before its suite's last update, are asked for again.
    const path = (id: string) => join(cache, `pull-${id.replace(/[^\w.-]/g, "_")}.json`);
    const old = JSON.parse(await readFile(path(merged), "utf8"));
    delete old.checkRuns;
    await writeFile(path(merged), JSON.stringify(old));
    const early = JSON.parse(await readFile(path(open), "utf8"));
    early.checkRuns.o1.readAt = iso(100);
    await writeFile(path(open), JSON.stringify(early));
    const third = await read();
    expect(third.asked).toEqual([open]);
    expect(third.rest.oids().sort()).toEqual(["m1", "o1", "o2"]);
    const saved = JSON.parse(await readFile(path(merged), "utf8")) as PullRecord;
    expect(saved.checkRuns?.m1).toMatchObject({ runs: [{ startedAt: iso(0) }] });
  });

  test("reads at most four pushes' check runs at once, across pull requests", async () => {
    const ids = ["example-org/example-repo#87", "example-org/example-repo#88"];
    const oids = (prefix: string) => Array.from({ length: 5 }, (_, index) => `${prefix}${index}`);
    const pushes = (prefix: string) =>
      Object.fromEntries(
        oids(prefix).map((oid, index) => [
          oid,
          [actionsSuite(iso(index * 300), iso(index * 300 + 200))],
        ])
      );
    const github = fakeGitHub({
      [ids[0] as string]: pullWithSuites(pushes("a")),
      [ids[1] as string]: pullWithSuites(pushes("b")),
    });
    const rest = fakeRest(
      Object.fromEntries(
        [...oids("a"), ...oids("b")].map((oid) => [oid, [wireRun(iso(0), iso(1))]])
      )
    );
    await readTree("EX-1", {
      dispatch: fakeDispatch(world({ "EX-1": { pulls: ids } })).get,
      github: github.graphql,
      rest: rest.rest,
      cacheDir: cacheDir(),
    });
    expect(rest.oids().sort()).toEqual([...oids("a"), ...oids("b")]);
    expect(rest.most()).toBe(4);
  });

  test("a push with more groups of checks than were read has its check runs read however short; a merged record cached with 20 of them is read again once", async () => {
    const id = "example-org/example-repo#90";
    const records = world({ "EX-1": { pulls: [id] } });
    /** A merged pull request whose one push has `count` short Actions suites of `listed`. */
    const onGitHub = (count: number, listed?: number) => {
      const pull = pullWithSuites({
        c1: Array.from({ length: count }, () => actionsSuite(iso(0), iso(5))),
      });
      const push = (pull.pages[0] as Page).nodes[0] as Page["nodes"][number];
      if (listed !== undefined && push.commit.checkSuites)
        push.commit.checkSuites.totalCount = listed;
      return pull;
    };
    const read = async (pull: PullOnGitHub, cache: string) => {
      const github = fakeGitHub({ [id]: pull });
      const rest = fakeRest({ c1: [wireRun(iso(1), iso(3))] });
      const result = await readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github: github.graphql,
        rest: rest.rest,
        cacheDir: cache,
      });
      return { result, rest, asked: github.batches.flatMap((call) => call.ids) };
    };

    // GitHub lists 130 groups and the page reads 100: its check runs are its checks.
    const cut = await read(onGitHub(100, 130), cacheDir());
    expect(cut.rest.oids()).toEqual(["c1"]);
    expect(ciOf(cut.result.pulls.get(id))).toEqual([[minute(1), minute(3), "Checks ran"]]);
    // All 100 listed were read: the short groups are its checks, and no check runs are read.
    const whole = await read(onGitHub(100, 100), cacheDir());
    expect(whole.rest.oids()).toEqual([]);
    expect(ciOf(whole.result.pulls.get(id))).toEqual([[minute(0), minute(5), "Checks ran"]]);

    // A record from when 20 groups were asked for, with no count, holding 20, is cut: its check
    // runs are read. It is read again once; the check runs read stay its checks.
    const cache = cacheDir();
    const older = await read(onGitHub(20), cache);
    expect([older.asked, older.rest.oids()]).toEqual([[id], ["c1"]]);
    const again = await read(onGitHub(20, 20), cache);
    expect(again.asked).toEqual([id]);
    const cached = await read(onGitHub(20, 20), cache);
    expect(cached.asked).toEqual([]);
    expect(cached.rest.oids()).toEqual([]);
    expect(ciOf(cached.result.pulls.get(id))).toEqual([[minute(1), minute(3), "Checks ran"]]);
  });

  test("a push with more groups of checks than the first query reads is asked again for a hundred, and counts every one", async () => {
    const id = "example-org/example-repo#96";
    const suites = Array.from({ length: 30 }, (_, index) =>
      actionsSuite(iso(index), iso(index + 1))
    );
    const pull = pullWithSuites({ p30: suites });
    const push = (pull.pages[0] as Page).nodes[0] as Page["nodes"][number];
    push.commit.checkSuites = { totalCount: 30, nodes: suites };
    const github = fakeGitHub({ [id]: pull });
    const rest = fakeRest({});
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(world({ "EX-1": { pulls: [id] } })).get,
      github: github.graphql,
      rest: rest.rest,
      cacheDir: cacheDir(),
    });
    expect(github.again).toEqual([{ repo: "example-org/example-repo", oids: ["p30"] }]);
    expect(rest.calls).toEqual([]);
    expect(ciOf(read.pulls.get(id))).toEqual([[minute(0), minute(30), "Checks ran"]]);
  });

  test("a push asked again that still holds a left-out check suite counts as its suites not returned; one asked again for its count that GitHub does not answer keeps the suites read", async () => {
    const id = "example-org/example-repo#97";
    const many = Array.from({ length: 25 }, (_, index) => actionsSuite(iso(index), iso(index + 1)));
    const pull = pullWithSuites({
      many,
      half: [actionsSuite(iso(100), iso(105)), actionsSuite(iso(101), iso(106))],
    });
    const first = (pull.pages[0] as Page).nodes[0] as Page["nodes"][number];
    first.commit.checkSuites = { totalCount: 25, nodes: many };
    const github = fakeGitHub(
      { [id]: pull },
      {
        suitesGone: { half: "item" },
        againItem: ["half"],
        stillGone: { many: "Something went wrong while executing your query." },
      }
    );
    const rest = fakeRest({
      many: [wireRun(iso(0), iso(25))],
      half: [wireRun(iso(100), iso(106))],
    });
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(world({ "EX-1": { pulls: [id] } })).get,
      github: github.graphql,
      rest: rest.rest,
      cacheDir: cacheDir(),
    });
    const record = read.pulls.get(id);
    expect(record?.suitesErrors).toEqual({ half: "Resource limits for this query exceeded." });
    expect(rest.oids().sort()).toEqual(["half", "many"]);
    expect(ciOf(record)).toEqual([
      [minute(0), minute(25), "Checks ran"],
      [minute(100), minute(106), "Checks ran"],
    ]);
  });

  test("pushes whose check suites GitHub left out past its resource limits are asked again; one still without them has its check runs read, keeps GitHub's words and is not cached", async () => {
    const id = "example-org/example-repo#91";
    const records = world({ "EX-1": { pulls: [id] } });
    const onGitHub = pullWithSuites({
      back: [actionsSuite(iso(0), iso(5))],
      list: [actionsSuite(iso(10), iso(15))],
      gone: [actionsSuite(iso(20), iso(400))],
      fine: [actionsSuite(iso(500), iso(510))],
      lost: [actionsSuite(iso(600), iso(605))],
    });
    const limits = "Resource limits for this query exceeded.";
    const timeout =
      "Something went wrong while executing your query. This may be the result of a timeout.";
    const read = async (cache: string, stillGone: Record<string, string>) => {
      const github = fakeGitHub(
        { [id]: onGitHub },
        { suitesGone: { back: "suites", list: "list", gone: "list", lost: "suites" }, stillGone }
      );
      const rest = fakeRest({
        gone: [wireRun(iso(21), iso(40))],
        lost: [wireRun(iso(601), iso(603))],
      });
      const result = await readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github: github.graphql,
        rest: rest.rest,
        cacheDir: cache,
      });
      return { result, github, rest };
    };
    const cache = cacheDir();
    const first = await read(cache, { gone: limits, lost: timeout });
    expect(first.github.again).toEqual([
      { repo: "example-org/example-repo", oids: ["back", "list", "gone", "lost"] },
    ]);
    const record = first.result.pulls.get(id);
    expect(record?.suitesErrors).toEqual({ gone: limits, lost: timeout });
    expect(first.rest.oids()).toEqual(["gone", "lost"]);
    expect(ciOf(record)).toEqual([
      [minute(0), minute(5), "Checks ran"],
      [minute(10), minute(15), "Checks ran"],
      [minute(21), minute(40), "Checks ran"],
      [minute(500), minute(510), "Checks ran"],
      [minute(601), minute(603), "Checks ran"],
    ]);
    // Not cached: the next read asks GitHub again. Asked again, all come back; then it is cached.
    const second = await read(cache, {});
    expect(second.github.batches.flatMap((call) => call.ids)).toEqual([id]);
    expect(second.result.pulls.get(id)?.suitesErrors).toBeUndefined();
    const third = await read(cache, {});
    expect([third.github.batches, third.github.again]).toEqual([[], []]);
    expect(ciOf(third.result.pulls.get(id))).toEqual([
      [minute(0), minute(5), "Checks ran"],
      [minute(10), minute(15), "Checks ran"],
      [minute(21), minute(40), "Checks ran"],
      [minute(500), minute(510), "Checks ran"],
      [minute(600), minute(605), "Checks ran"],
    ]);
  });

  test("a pull request whose pushes or events GitHub left out is not read this time, with GitHub's words, and is read again next time; a left-out check suite is asked again", async () => {
    const ids = [92, 93, 94, 95].map((number) => `example-org/example-repo#${number}`);
    const [pushes, push, events, suiteGone] = ids as [string, string, string, string];
    const records = world({ "EX-1": { pulls: ids } });
    const onGitHub = Object.fromEntries(
      ids.map((id, index) => [
        id,
        pullWithSuites({ [`s${index}`]: [actionsSuite(iso(0), iso(5))] }),
      ])
    );
    const read = async (cache: string, gone: boolean) => {
      const github = fakeGitHub(
        onGitHub,
        gone
          ? {
              partsGone: { [pushes]: "pushes", [push]: "push", [events]: "events" },
              suitesGone: { s3: "item" },
            }
          : {}
      );
      const result = await readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github: github.graphql,
        rest: fakeRest({}).rest,
        cacheDir: cache,
      });
      return { result, github };
    };
    const cache = cacheDir();
    const first = await read(cache, true);
    const limits = "Resource limits for this query exceeded";
    expect(ids.map((id) => first.result.pulls.get(id)?.error)).toEqual([
      `GitHub left out some of its pushes (${limits}).`,
      `GitHub left out some of its pushes (${limits}).`,
      `GitHub left out some of its events (${limits}).`,
      null,
    ]);
    const lost = first.result.pulls.get(pushes) as PullRecord;
    expect(
      pullWaits(lost, Date.UTC(2027, 0, 1), t0).map((item) => [item.state, item.from, item.reason])
    ).toEqual([
      [
        "unknown",
        t0,
        `GitHub did not return this pull request: GitHub left out some of its pushes (${limits}).`,
      ],
    ]);
    expect(first.github.again).toEqual([{ repo: "example-org/example-repo", oids: ["s3"] }]);
    expect(ciOf(first.result.pulls.get(suiteGone))).toEqual([[minute(0), minute(5), "Checks ran"]]);
    // None of the three was cached: the next read asks again, and reads them.
    const second = await read(cache, false);
    expect(second.github.batches.flatMap((call) => call.ids).sort()).toEqual(
      [pushes, push, events].sort()
    );
    expect(ids.map((id) => second.result.pulls.get(id)?.error)).toEqual([null, null, null, null]);
  });

  test("a suite spanning two days whose jobs ran 1 and 44 minutes gives 45 minutes of CI", async () => {
    const id = "example-org/example-repo#89";
    const slow = actionsSuite("2026-12-26T03:42:00Z", "2026-12-28T01:14:00Z");
    expect((Date.parse(slow.updatedAt) - Date.parse(slow.createdAt)) / 60_000).toBe(45 * 60 + 32);
    const github = fakeGitHub({
      [id]: {
        ...pullWithSuites({
          slow: [slow],
          next: [actionsSuite("2026-12-28T02:00:00Z", "2026-12-28T02:20:00Z")],
        }),
        ended: "2026-12-28T03:00:00Z",
      },
    });
    const rest = fakeRest({
      slow: [
        wireRun("2026-12-26T03:42:00Z", "2026-12-26T03:43:00Z"),
        wireRun("2026-12-28T00:30:00Z", "2026-12-28T01:14:00Z"),
      ],
    });
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(world({ "EX-1": { pulls: [id] } })).get,
      github: github.graphql,
      rest: rest.rest,
      cacheDir: cacheDir(),
    });
    const ci = pullWaits(read.pulls.get(id) as PullRecord, Date.parse("2026-12-31T00:00:00Z"))
      .filter((item) => item.state === "ci")
      .map((item) => [new Date(item.from).toISOString(), item.to, item.what]);
    expect(ci).toEqual([
      ["2026-12-26T03:42:00.000Z", Date.parse("2026-12-26T03:43:00Z"), "Checks ran"],
      ["2026-12-28T00:30:00.000Z", Date.parse("2026-12-28T01:14:00Z"), "Checks ran"],
      ["2026-12-28T02:00:00.000Z", Date.parse("2026-12-28T02:20:00Z"), "Checks ran"],
    ]);
    const slowMinutes = pullWaits(read.pulls.get(id) as PullRecord, Date.parse("2026-12-31"))
      .filter((item) => item.state === "ci" && (item.to as number) <= Date.parse(slow.updatedAt))
      .reduce((sum, item) => sum + ((item.to as number) - item.from) / 60_000, 0);
    expect(slowMinutes).toBe(45);
  });
});

describe("readTree: check suite names and re-run attempts", () => {
  const pullPath = (cache: string, id: string) =>
    join(cache, `pull-${id.replace(/[^\w.-]/g, "_")}.json`);

  test("a merged pull request cached before the names of its check suites were asked for is read again once, so no suite goes without its name", async () => {
    const id = "example-org/example-repo#101";
    const records = world({ "EX-1": { pulls: [id] } });
    const other = {
      ...actionsSuite(iso(0), iso(5)),
      app: { slug: "legion-envoy" },
      workflowRun: null,
    };
    const onGitHub = {
      [id]: pullWithSuites({
        n1: [actionsSuite(iso(0), iso(5), "SUCCESS", { name: "Full CI" }), other],
      }),
    };
    const cache = cacheDir();
    const read = async () => {
      const github = fakeGitHub(onGitHub);
      const result = await readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github: github.graphql,
        rest: noRest,
        cacheDir: cache,
      });
      return { result, asked: github.batches.flatMap((call) => call.ids) };
    };
    expect((await read()).asked).toEqual([id]);
    // Named suites, another app's with no workflow run among them, come from the cache.
    expect((await read()).asked).toEqual([]);

    // Make the cached record one written before names were asked for.
    const saved = JSON.parse(await readFile(pullPath(cache, id), "utf8"));
    const suites = saved.node.commits.nodes[0].commit.checkSuites.nodes;
    expect(suites.map((item: SuiteOnGitHub) => item.workflowRun?.workflow ?? null)).toEqual([
      { name: "Full CI" },
      null,
    ]);
    for (const item of suites) delete item.workflowRun;
    await writeFile(pullPath(cache, id), JSON.stringify(saved));
    const again = await read();
    expect(again.asked).toEqual([id]);
    const named = again.result.pulls.get(id)?.node?.commits.nodes[0]?.commit.checkSuites?.nodes;
    expect(named?.map((item) => item?.workflowRun?.workflow ?? null)).toEqual([
      { name: "Full CI" },
      null,
    ]);
    expect((await read()).asked).toEqual([]);
  });

  test("a workflow run again on its commit has every attempt read, one by one, and kept; a read GitHub did not answer keeps its words and is asked again", async () => {
    const merged = "example-org/example-repo#102";
    const open = "example-org/example-repo#103";
    const records = world({ "EX-1": { pulls: [merged, open] } });
    const rerunOf = actionsSuite(iso(0), iso(30), "SUCCESS", { runAttempt: 2 });
    const rerunOpen = actionsSuite(iso(0), iso(30), "FAILURE", { runAttempt: 2 });
    const [first, second] = [rerunOf, rerunOpen].map((item) =>
      String(item.workflowRun?.databaseId)
    ) as [string, string];
    const onGitHub = {
      [merged]: pullWithSuites({ r1: [rerunOf, actionsSuite(iso(0), iso(5))] }),
      [open]: pullWithSuites({ r2: [rerunOpen] }, "OPEN"),
    };
    const cache = cacheDir();
    const read = async (
      attempts: Record<string, AttemptOnGitHub[] | Error>,
      maxAttempts?: number
    ) => {
      const rest = fakeRest({}, attempts);
      const result = await readTree("EX-1", {
        dispatch: fakeDispatch(records).get,
        github: fakeGitHub(onGitHub).graphql,
        rest: rest.rest,
        cacheDir: cache,
        ...(maxAttempts === undefined ? {} : { maxAttempts }),
      });
      return { result, calls: rest.calls.map((call) => call.path).sort() };
    };
    const path = (run: string, attempt: number) =>
      `repos/example-org/example-repo/actions/runs/${run}/attempts/${attempt}`;
    const secondAnswers = [wireAttempt(1, iso(0), iso(12)), wireAttempt(2, iso(22), iso(30))];
    const answers = {
      [first]: [wireAttempt(1, iso(0), iso(10)), wireAttempt(2, iso(20), iso(30), "success")],
      [second]: secondAnswers,
    };

    // A run with more attempts than the read takes is not read, and says so.
    const capped = await read(answers, 1);
    expect(capped.calls).toEqual([]);
    expect(capped.result.pulls.get(merged)?.attempts).toEqual({
      [first]: {
        readAt: expect.any(String),
        error: "GitHub lists 2 attempts of this run; the page reads at most 1.",
      },
    });

    const down = await read({
      [first]: new Error("HTTP 502: Bad Gateway\nmore words"),
      [second]: secondAnswers,
    });
    expect(down.calls).toEqual([path(first, 1), path(second, 1), path(second, 2)].sort());
    expect(down.result.pulls.get(merged)?.attempts?.[first]).toEqual({
      readAt: expect.any(String),
      error: "HTTP 502: Bad Gateway",
    });
    expect(down.result.pulls.get(open)?.attempts?.[second]).toEqual({
      readAt: expect.any(String),
      attempts: [
        {
          attempt: 1,
          startedAt: iso(0),
          updatedAt: iso(12),
          status: "completed",
          conclusion: "failure",
        },
        {
          attempt: 2,
          startedAt: iso(22),
          updatedAt: iso(30),
          status: "completed",
          conclusion: "failure",
        },
      ],
    });

    // The failed read is asked again; the open pull request, read again, keeps its attempts.
    const up = await read(answers);
    expect(up.calls).toEqual([path(first, 1), path(first, 2)]);
    expect(up.result.pulls.get(merged)?.attempts?.[first]).toEqual({
      readAt: expect.any(String),
      attempts: [
        {
          attempt: 1,
          startedAt: iso(0),
          updatedAt: iso(10),
          status: "completed",
          conclusion: "failure",
        },
        {
          attempt: 2,
          startedAt: iso(20),
          updatedAt: iso(30),
          status: "completed",
          conclusion: "success",
        },
      ],
    });
    expect(up.result.pulls.get(open)?.attempts?.[second]).toMatchObject({
      attempts: [{ attempt: 1 }, { attempt: 2 }],
    });

    const settled = await read({});
    expect(settled.calls).toEqual([]);
    const saved = JSON.parse(await readFile(pullPath(cache, merged), "utf8")) as PullRecord;
    expect(saved.attempts?.[first]).toMatchObject({ attempts: [{ attempt: 1 }, { attempt: 2 }] });
  });
});

describe("githubRestCli", () => {
  const bin = join(scratch, "bin");
  mkdirSync(bin, { recursive: true });
  const gh = join(bin, "gh");
  writeFileSync(
    gh,
    `#!/bin/sh\nif [ "$2" = "fail" ]; then echo "HTTP 502: Bad Gateway" >&2; exit 1; fi\nprintf 'note\\n{"args":"%s","repo":"%s"}\\n' "$*" "$GH_REPO"\n`,
    { mode: 0o755 }
  );

  test("runs `gh api <path>` with GH_REPO in the owner's account, and throws GitHub's words on a refusal", async () => {
    const rest = githubRestCli(gh);
    expect(
      await rest("repos/example-org/app/commits/a1/check-runs?per_page=100", "example-org")
    ).toEqual({
      args: "api repos/example-org/app/commits/a1/check-runs?per_page=100",
      repo: "example-org/.github",
    });
    await expect(rest("fail", "example-org")).rejects.toThrow(
      "GitHub refused fail: HTTP 502: Bad Gateway"
    );
  });

  // The readers' clock is the test's: it sleeps by moving its time on, so the row waits no real
  // second. Each command answers after its reader slept to the second the file names.
  test("the REST and GraphQL readers wait while the owner's wait-until file names a later time", async () => {
    const saved = process.env.TMPDIR;
    const tmp = join(scratch, "budget");
    const hold = join(tmp, `gh-${process.getuid?.() ?? 0}`, "wait-until.d", "example-org");
    mkdirSync(hold, { recursive: true });
    process.env.TMPDIR = tmp;
    let time = Date.UTC(2026, 0, 1);
    const events: string[] = [];
    const clock = {
      now: () => time,
      sleep: async (ms: number) => {
        events.push(`sleep ${ms}`);
        time += ms;
      },
    };
    const log = (what: string) => (answer: unknown) => {
      events.push(`${what} at ${time}`);
      return answer;
    };
    try {
      const rest = githubRestCli(gh, undefined, { clock });
      await rest("repos/example-org/app/commits/a1/check-runs", "example-org").then(log("rest"));
      expect(events).toEqual([`rest at ${time}`]);
      const until = Math.floor(time / 1000) + 2;
      writeFileSync(join(hold, "budget"), `${until}\n`);
      const before = time;
      await rest("repos/example-org/app/commits/a1/check-runs", "example-org").then(log("rest"));
      // It sleeps to the named second, in one sleep, and only then runs the command.
      expect(events.slice(1)).toEqual([
        `sleep ${until * 1000 - before}`,
        `rest at ${until * 1000}`,
      ]);
      const later = until + 90;
      writeFileSync(join(hold, "budget"), `${later}\n`);
      await githubCli(gh, undefined, { clock })("query { viewer { login } }", "example-org").then(
        log("graphql")
      );
      // A wait longer than a minute sleeps a minute at a time, reading the file again after each.
      expect(events.slice(3)).toEqual(["sleep 60000", "sleep 30000", `graphql at ${later * 1000}`]);
    } finally {
      process.env.TMPDIR = saved;
    }
  });

  test("at most 4 GitHub commands run at once, across GraphQL and REST readers and reads", async () => {
    const log = join(scratch, "gh-turns.log");
    const gate = join(scratch, "gh-turns.gate");
    rmSync(gate, { force: true });
    expect(Bun.spawnSync(["mkfifo", gate]).exitCode).toBe(0);
    // Each command waits for a line from the gate through a shell builtin, so it starts no
    // process but its shell, and none ends before the test opens the gate.
    const slow = join(bin, "gh-slow");
    writeFileSync(
      slow,
      `#!/bin/sh\necho start >> "${log}"\nread line <> "${gate}"\necho end >> "${log}"\nprintf '{"ok":true}\\n'\n`,
      { mode: 0o755 }
    );
    const lines = async () => (await readFile(log, "utf8").catch(() => "")).trim().split("\n");
    const started = async () => (await lines()).filter((line) => line === "start").length;
    // The test holds the gate open too, so lines written before a command reads them stay there.
    const hold = openSync(gate, "r+");
    try {
      const rest = githubRestCli(slow);
      const graphql = githubCli(slow);
      const asked = Date.now();
      const calls = Promise.all([
        ...Array.from({ length: 3 }, (_, index) =>
          rest(`repos/example-org/app/pulls/${index}`, "example-org")
        ),
        ...Array.from({ length: 3 }, () => graphql("query { viewer { login } }", "example-team")),
      ]);
      await until("four commands to start", async () => (await started()) >= 4);
      // A command past the limit would have started with the first four: wait as long again.
      const took = Date.now() - asked;
      await span(Math.max(100, took), "a fifth command past the limit would start by now");
      expect(await started()).toBe(4);
      writeSync(hold, "go\n".repeat(6));
      await calls;
    } finally {
      closeSync(hold);
    }
    let running = 0;
    let most = 0;
    const seen = await lines();
    for (const line of seen) {
      running += line === "start" ? 1 : -1;
      most = Math.max(most, running);
    }
    expect(seen).toHaveLength(12);
    expect(most).toBe(4);
  });
});

describe("a read whose signal aborts", () => {
  test("readTree throws the signal's reason, not an unknown, starts no new read, and ends only once every read it started has ended", async () => {
    const dispatch = fakeDispatch(
      world({ "EX-1": { children: ["EX-2", "EX-3"] }, "EX-2": {}, "EX-3": {} })
    );
    const stop = new AbortController();
    const asked: string[] = [];
    // The children's reads run until they are killed, as a command does.
    const killed = new Map<string, () => void>();
    const get: DispatchGet = async (path) => {
      asked.push(path);
      if (path === "/api/v1/issues/EX-1") return dispatch.get(path);
      const kill = Promise.withResolvers<void>();
      killed.set(path, kill.resolve);
      await kill.promise;
      throw new Error(`Dispatch refused ${path}: killed`);
    };
    let ended = false;
    const read = readTree("EX-1", {
      dispatch: get,
      github: noGitHub,
      rest: noRest,
      cacheDir: cacheDir(),
      signal: stop.signal,
    }).finally(() => {
      ended = true;
    });
    await until("both child reads to start", () => killed.size === 2);
    stop.abort(new Error("the read passed its deadline"));
    killed.get("/api/v1/issues/EX-2")?.();
    await nextTurn();
    // EX-3's read has not ended, so the tree's read has not either.
    expect(ended).toBe(false);
    killed.get("/api/v1/issues/EX-3")?.();
    await expect(read).rejects.toThrow("the read passed its deadline");
    expect(asked).toEqual(["/api/v1/issues/EX-1", "/api/v1/issues/EX-2", "/api/v1/issues/EX-3"]);
  });

  test("a GitHub read killed by the abort fails readTree with the signal's reason: its pull requests do not count as not returned, and no later group is asked", async () => {
    const ids = ["example-org/example-repo#1", "example-org/example-repo#2"];
    const stop = new AbortController();
    const asked: string[] = [];
    const github: GitHubGraphql = async (query) => {
      asked.push(query);
      stop.abort(new Error("the read passed its deadline"));
      throw new Error("GitHub gave no answer: killed");
    };
    await expect(
      readTree("EX-1", {
        dispatch: fakeDispatch(world({ "EX-1": { pulls: ids } })).get,
        github,
        rest: noRest,
        cacheDir: cacheDir(),
        batch: 1,
        signal: stop.signal,
      })
    ).rejects.toThrow("the read passed its deadline");
    expect(asked).toHaveLength(1);
  });

  test("a read of earlier pushes or later events killed by the abort fails readTree with the signal's reason, not as a page GitHub did not return", async () => {
    const id = "example-org/example-repo#86";
    for (const [what, shape, onGitHub] of [
      ["earlier pushes", "commits(last: 100, before:", pullOnGitHub("MERGED", 2)],
      ["later events", "timelineItems(first: 100, after:", pullOnGitHub("MERGED", 1, 2)],
    ] as const) {
      const stop = new AbortController();
      const fake = fakeGitHub({ [id]: onGitHub });
      const github: GitHubGraphql = async (query, owner) => {
        if (!query.includes(shape)) return fake.graphql(query, owner);
        stop.abort(new Error(`the read passed its deadline while reading ${what}`));
        throw new Error("GitHub gave no answer: killed");
      };
      await expect(
        readTree("EX-1", {
          dispatch: fakeDispatch(world({ "EX-1": { pulls: [id] } })).get,
          github,
          rest: noRest,
          cacheDir: cacheDir(),
          signal: stop.signal,
        })
      ).rejects.toThrow(`the read passed its deadline while reading ${what}`);
    }
  });

  test("a check-run read killed by the abort fails readTree with the signal's reason: its push does not keep it as GitHub's words, and no later push is asked", async () => {
    const id = "example-org/example-repo#84";
    const stop = new AbortController();
    const asked: string[] = [];
    const rest: GitHubRest = async (path) => {
      asked.push(path);
      stop.abort(new Error("the read passed its deadline"));
      throw new Error("GitHub refused repos: killed");
    };
    await expect(
      readTree("EX-1", {
        dispatch: fakeDispatch(world({ "EX-1": { pulls: [id] } })).get,
        github: fakeGitHub({
          [id]: pullWithSuites({
            long8: [actionsSuite(iso(0), iso(300))],
            long9: [actionsSuite(iso(400), iso(700))],
          }),
        }).graphql,
        rest,
        cacheDir: cacheDir(),
        signal: stop.signal,
      })
    ).rejects.toThrow("the read passed its deadline");
    expect(asked).toHaveLength(1);
  });

  test("once the signal aborts, readTree starts no new read, though the read that runs then answers", async () => {
    const dispatch = fakeDispatch(world({ "EX-1": { children: ["EX-2"] }, "EX-2": {} }));
    const stop = new AbortController();
    const get: DispatchGet = async (path) => {
      stop.abort(new Error("the read passed its deadline"));
      return dispatch.get(path);
    };
    await expect(
      readTree("EX-1", {
        dispatch: get,
        github: noGitHub,
        rest: noRest,
        cacheDir: cacheDir(),
        signal: stop.signal,
      })
    ).rejects.toThrow("the read passed its deadline");
    expect(dispatch.asked).toEqual(["/api/v1/issues/EX-1"]);
  });

  describe("the host's commands", () => {
    // In memory, where the stand-in commands may run (memoryRoot refuses a noexec mount).
    const directories = temporaryDirectories("activity-history-cli", {
      root: memoryRoot({ need: 1024 * 1024 }),
    });

    /** A stand-in command that writes its process id to a file, then sleeps as that process. */
    async function sleeper() {
      const directory = directories();
      const pidFile = join(directory, "pid");
      const command = join(directory, "command");
      await writeFile(command, `#!/bin/sh\necho $$ > '${pidFile}'\nexec sleep 30\n`, {
        mode: 0o755,
      });
      return {
        command,
        pidFile,
        pid: () =>
          until("the command to write its process id", async () =>
            Number((await readFile(pidFile, "utf8").catch(() => "")).trim())
          ),
      };
    }

    test.each([
      ["dispatch", (command: string, signal: AbortSignal) => dispatchCli(command, signal)("/x")],
      [
        "gh graphql",
        (command: string, signal: AbortSignal) =>
          githubCli(command, signal)("{ viewer { login } }", "example-owner"),
      ],
      [
        "gh api",
        (command: string, signal: AbortSignal) =>
          githubRestCli(command, signal)(
            "repos/example-owner/app/commits/a1/check-runs",
            "example-owner"
          ),
      ],
    ])(
      "a %s command that runs when the signal aborts is killed; the read throws the signal's reason once it has exited, and starts no command after",
      async (_name, read) => {
        const stand = await sleeper();
        const stop = new AbortController();
        const reading = read(stand.command, stop.signal);
        const pid = await stand.pid();
        expect(processRunning(pid)).toBe(true);
        try {
          stop.abort(new Error("the read passed its deadline"));
          await expect(reading).rejects.toThrow("the read passed its deadline");
          expect(processRunning(pid)).toBe(false);
        } finally {
          if (processRunning(pid)) process.kill(pid, "SIGKILL");
        }
        await rm(stand.pidFile);
        await expect(read(stand.command, stop.signal)).rejects.toThrow(
          "the read passed its deadline"
        );
        expect(await Bun.file(stand.pidFile).exists()).toBe(false);
      }
    );

    /**
     * A stand-in like this host's `gh` shim: it starts the real command as a child of its own,
     * writes both process ids, and waits. The child ignores SIGTERM, so only SIGKILL ends it; the
     * stand-in itself ends on SIGTERM and does not pass the signal on.
     */
    async function wrapper() {
      const directory = directories();
      const pidFile = join(directory, "pid");
      const childFile = join(directory, "child");
      const command = join(directory, "command");
      await writeFile(
        command,
        [
          "#!/bin/sh",
          `sh -c 'trap "" TERM; echo $$ > "${childFile}"; i=0; while [ $i -lt 1500 ]; do sleep 0.02; i=$((i+1)); done' &`,
          `echo $$ > '${pidFile}'`,
          "wait",
        ].join("\n"),
        { mode: 0o755 }
      );
      const pidIn = (file: string) =>
        until(`the process id in ${file}`, async () =>
          Number((await readFile(file, "utf8").catch(() => "")).trim())
        );
      return { command, pid: () => pidIn(pidFile), child: () => pidIn(childFile) };
    }

    test.each([
      [
        "dispatch",
        (command: string, signal: AbortSignal) =>
          dispatchCli(command, signal, { killGraceMs: 200 })("/x"),
      ],
      [
        "gh graphql",
        (command: string, signal: AbortSignal) =>
          githubCli(command, signal, { killGraceMs: 200 })("{ viewer { login } }", "example-owner"),
      ],
      [
        "gh api",
        (command: string, signal: AbortSignal) =>
          githubRestCli(command, signal, { killGraceMs: 200 })(
            "repos/example-owner/app/commits/a1/check-runs",
            "example-owner"
          ),
      ],
    ])(
      "a %s command whose own child ignores SIGTERM: when the signal aborts, that child is killed too, and the read throws only once it has ended",
      async (_name, read) => {
        const stand = await wrapper();
        const stop = new AbortController();
        const reading = read(stand.command, stop.signal);
        const [pid, child] = [await stand.pid(), await stand.child()];
        expect([processRunning(pid), processRunning(child)]).toEqual([true, true]);
        try {
          stop.abort(new Error("the read passed its deadline"));
          await expect(reading).rejects.toThrow("the read passed its deadline");
          // The read gave up its place only after every process of the command ended.
          expect([processRunning(pid), processRunning(child)]).toEqual([false, false]);
        } finally {
          for (const each of [pid, child]) if (processRunning(each)) process.kill(each, "SIGKILL");
        }
      }
    );
  });
});
