import { afterAll, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { type DispatchGet, type GitHubGraphql, readTree, trimEvent } from "./collect";
import { type RawEvent, skippedEventTypes } from "./dispatch";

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

type Page = {
  totalCount: number;
  pageInfo: { hasPreviousPage: boolean; startCursor: string };
  nodes: { commit: { oid: string; committedDate: string; checkSuites: { nodes: never[] } } }[];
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
 * A pull request on GitHub: its state, its pages of pushes (the last page the latest) and its
 * pages of events (the first page the earliest).
 */
type PullOnGitHub = {
  state: "OPEN" | "MERGED" | "CLOSED";
  pages: Page[];
  timeline: TimelinePage[];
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
 * events), the earlier-pushes query and the later-events query; a pull request in `refused` comes
 * back as GitHub returns a missing one: null, with an error whose path names its alias. An owner
 * in `down` makes the whole call throw. For a pull request in `pushesDown`, the earlier-pushes
 * query throws or answers errors and no data.
 */
function fakeGitHub(
  pulls: Record<string, PullOnGitHub>,
  {
    refused = {},
    down = {},
    pushesDown = {},
  }: {
    refused?: Record<string, string>;
    down?: Record<string, string>;
    pushesDown?: Record<string, "throws" | "errors">;
  } = {}
) {
  const batches: { owner: string; ids: string[] }[] = [];
  const earlier: { owner: string; id: string; before: string }[] = [];
  const later: { id: string; after: string }[] = [];
  const graphql: GitHubGraphql = async (query, owner) => {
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
      return {
        data: { repository: { pullRequest: { commits: structuredClone(pages[index - 1]) } } },
      };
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
      data[alias as string] = {
        pullRequest: {
          number,
          title: `Change ${id}`,
          url: `https://github.com/${id.replace("#", "/pull/")}`,
          state: pull.state,
          isDraft: false,
          createdAt: iso(0),
          mergedAt: pull.state === "MERGED" ? iso(90) : null,
          closedAt: pull.state === "OPEN" ? null : iso(90),
          author: { login: "example-author" },
          commits: structuredClone(pull.pages.at(-1)),
          timelineItems: structuredClone(pull.timeline[0]),
        },
      };
    }
    return errors.length > 0 ? { data, errors } : { data };
  };
  return { graphql, batches, earlier, later };
}

const noGitHub: GitHubGraphql = async () => {
  throw new Error("This read has no pull requests to ask GitHub for.");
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
      await readFile(join(cache, "events-v4-EX-1.json"), "utf8")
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
      cacheDir: cache,
    });
    records.set("/api/v1/issues/EX-1/events", [...log, ...comments(454, 456)]);
    const dispatch = fakeDispatch(records);
    const second = await readTree("EX-1", {
      dispatch: dispatch.get,
      github: noGitHub,
      cacheDir: cache,
    });
    expect(dispatch.eventReads("EX-1").map((page) => page.after)).toEqual(["453"]);
    expect(second.issues.get("EX-1")?.comments).toHaveLength(453);
    const cached = JSON.parse(
      await readFile(join(cache, "events-v4-EX-1.json"), "utf8")
    ) as RawEvent[];
    expect(cached.map((event) => event.seq).slice(-4)).toEqual([453, 454, 455, 456]);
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
      cacheDir: cache,
    });
    expect(first.batches.flatMap((call) => call.ids).sort()).toEqual([merged, closed, open]);
    const second = fakeGitHub(onGitHub);
    const read = await readTree("EX-1", {
      dispatch: fakeDispatch(records).get,
      github: second.graphql,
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
      readTree("EX-1", { dispatch: fakeDispatch(records).get, github, cacheDir: cache });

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
      readTree("EX-1", { dispatch: fakeDispatch(records).get, github, cacheDir: cache });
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
      cacheDir: cacheDir(),
      maxTimelinePages: 2,
    });
    expect(github.later).toEqual([
      { id: long, after: "events-0" },
      { id: long, after: "events-1" },
      { id: short, after: "events-0" },
      { id: short, after: "events-1" },
    ]);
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
      cacheDir: cache,
    });
    expect(read.issues.get("EX-1")?.pulls).toEqual([
      { id: early, linkedAt: t0 },
      { id: late, linkedAt: t0 + 30 * 60_000 },
    ]);
    // The cache keeps the pull request links of the creation and the update of the links only.
    const cached = JSON.parse(
      await readFile(join(cache, "events-v4-EX-1.json"), "utf8")
    ) as RawEvent[];
    expect(cached.map((event) => event.payload.external_links)).toEqual([
      [url(early)],
      undefined,
      [url(early), url(late)],
      undefined,
    ]);
  });
});
