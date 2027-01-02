import { describe, expect, spyOn, test } from "bun:test";
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { setImmediate as nextTurn } from "node:timers/promises";
import { holdDeadlines } from "@legion/test-fixtures/held-deadlines";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { processEnded, processRunning } from "@legion/test-fixtures/process-end";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { issueRowsSchema } from "../../../shared/issue-rows";
import { callerHeader, createHandler } from "../../http";
import type { StoreReader } from "../../sources/store";
import { createReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { loadSurfaceModules } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";
import { issueRecord } from "./dispatch";
import {
  activityVisibility,
  hostReader,
  type IssueRowsOptions,
  issueRowsCache,
  issueRowsRoutes,
  routes,
} from "./index";
import type { SavedRecords } from "./read";

const minute = 60_000;
const t0 = Date.UTC(2026, 0, 1);
/** What a failure says when its own words might name what the reader may not see. */
const readFailed =
  "Dispatch or GitHub refused a read, or its records could not be kept; the service log says why.";

function records(key: string): SavedRecords {
  const issue = issueRecord(
    {
      key,
      title: `Title of ${key}`,
      status: "in_progress",
      parent: null,
      assignee: "avery.lee@example.test",
      created_at: new Date(t0).toISOString(),
      closed_at: null,
      primary_artifact_id: null,
      plan_artifact_id: null,
      external_links: [],
      pull_request: null,
      children: [],
      artifacts: [],
    },
    []
  );
  return {
    root: key,
    now: t0,
    issues: [[key, issue]],
    pulls: [],
    texts: null,
    tasks: [],
    milestones: null,
    deploys: null,
    unknowns: [],
  };
}

type Read = {
  root: string;
  signal: AbortSignal;
  resolve: (records: SavedRecords) => void;
  reject: (cause: Error) => void;
};

/** The route over a read the test settles by hand, and a clock the test moves. */
function service(maxAgeMs = 10 * minute, options: Partial<IssueRowsOptions> = {}) {
  let clock = t0 + 60 * minute;
  const reads: Read[] = [];
  const handle = createHandler(
    issueRowsRoutes({
      // A read's records are as of the clock's time when the test settles it.
      read: (root, signal) => {
        const { promise, resolve, reject } = Promise.withResolvers<SavedRecords>();
        reads.push({
          root,
          signal,
          resolve: (read) => resolve({ ...read, now: clock }),
          reject,
        });
        return promise;
      },
      visibility: async () => ({ projects: null, repositories: null }),
      now: () => clock,
      maxAgeMs,
      ...options,
    })
  );
  const get = (issue?: string) =>
    handle(
      new Request(
        `http://activity.test/api/issue-rows${issue === undefined ? "" : `?${new URLSearchParams({ issue })}`}`,
        {
          headers: { [callerHeader]: "avery.lee@example.test" },
        }
      )
    );
  /** The first answer that is not `warming`, once the read has settled. */
  const settledAnswer = (issue: string) =>
    until(`an answer for ${issue} that is not warming`, async () => {
      const response = await get(issue);
      return response.status !== 503 && response;
    });
  return {
    get,
    settledAnswer,
    reads,
    advance: (ms: number) => {
      clock += ms;
    },
    now: () => clock,
  };
}

/** A route whose history went stale and whose refresh then failed, at the clock's time. */
async function staleAfterFailedRefresh() {
  const app = service(10 * minute);
  await app.get("EX-1");
  app.reads[0]?.resolve(records("EX-1"));
  const first = await app.settledAnswer("EX-1");
  const asOf = issueRowsSchema.parse(await first.json()).as_of;
  app.advance(10 * minute + 1);
  expect((await app.get("EX-1")).status).toBe(200);
  expect(app.reads).toHaveLength(2);
  app.reads[1]?.reject(new Error("GitHub gave no answer: connection reset"));
  // The failed read settles in microtasks, and the event loop's next turn comes after them.
  await nextTurn();
  return { app, asOf };
}

describe("GET /api/issue-rows", () => {
  // Fails if the warming answer counts anything the read found: such a count holds issues and
  // pull requests the reader may not see.
  test("the first request answers warming in words that count nothing; the settled read answers the history", async () => {
    const app = service();
    const first = await app.get("EX-1");
    expect(first.status).toBe(503);
    expect(first.headers.get("Retry-After")).toBe("3");
    expect(await first.json()).toMatchObject({
      error: { code: "warming", message: "Reading the records of EX-1…" },
    });
    expect(app.reads.map((read) => read.root)).toEqual(["EX-1"]);

    const second = await app.get("EX-1");
    expect(second.status).toBe(503);
    expect(second.headers.get("Retry-After")).toBe("3");
    expect(await second.json()).toMatchObject({
      error: { code: "warming", message: "Reading the records of EX-1…" },
    });
    expect(app.reads).toHaveLength(1);

    app.reads[0]?.resolve(records("EX-1"));
    const ready = await app.settledAnswer("EX-1");
    expect(ready.status).toBe(200);
    const history = issueRowsSchema.parse(await ready.json());
    expect(history.issue).toBe("EX-1");
    expect(history.as_of).toBe(new Date(app.now()).toISOString());
    expect(app.reads).toHaveLength(1);
  });

  test("an invalid issue key answers 400 and starts no read", async () => {
    const app = service();
    for (const issue of [
      "../x",
      "",
      "   ",
      "EX-1/../EX-2",
      "EX-",
      "-1",
      "1-EX",
      "EX-1 OR 1",
      "EX-1%00",
    ]) {
      const response = await app.get(issue);
      expect({ issue, status: response.status }).toEqual({ issue, status: 400 });
      expect(await response.json()).toMatchObject({
        error: { code: "invalid_issue", field: "issue" },
      });
    }
    expect((await app.get()).status).toBe(400);
    expect(app.reads).toHaveLength(0);
    // A valid key, in any case and with spaces, starts the read the refused ones did not.
    expect((await app.get(" ex-7 ")).status).toBe(503);
    expect(app.reads.map((read) => read.root)).toEqual(["EX-7"]);
  });

  // Fails if a failure's own words reach the answer: they can name an issue, a repository or a
  // path the reader may not see. The control: the service log holds them.
  test("a failed read answers 502 read_failed once, in fixed words; the next request reads again", async () => {
    const app = service();
    const logged = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      expect((await app.get("EX-1")).status).toBe(503);
      app.reads[0]?.reject(
        new Error(
          "EISDIR: rename '/tmp/cache/events-v6-PRIV-2.json.tmp' -> 'events-v6-PRIV-2.json'"
        )
      );
      const failed = await app.settledAnswer("EX-1");
      expect(failed.status).toBe(502);
      expect(await failed.json()).toEqual({
        error: {
          code: "read_failed",
          message: `The records of EX-1 could not be read: ${readFailed}`,
        },
      });
      expect(String(logged.mock.calls.flat().join(" "))).toContain("events-v6-PRIV-2.json");
    } finally {
      logged.mockRestore();
    }
    expect(app.reads).toHaveLength(1);

    const retry = await app.get("EX-1");
    expect(retry.status).toBe(503);
    expect(app.reads).toHaveLength(2);
    app.reads[1]?.resolve(records("EX-1"));
    const ready = await app.settledAnswer("EX-1");
    expect(ready.status).toBe(200);
    expect(issueRowsSchema.parse(await ready.json()).issue).toBe("EX-1");
  });

  test("a history older than maxAgeMs is served while one new read runs", async () => {
    const app = service(10 * minute);
    await app.get("EX-1");
    app.reads[0]?.resolve(records("EX-1"));
    const first = await app.settledAnswer("EX-1");
    expect(first.status).toBe(200);
    const firstReadAt = issueRowsSchema.parse(await first.json()).as_of;

    app.advance(10 * minute - 1);
    const fresh = await app.get("EX-1");
    expect(fresh.status).toBe(200);
    expect(issueRowsSchema.parse(await fresh.json()).refresh).toBeUndefined();
    expect(app.reads).toHaveLength(1);

    app.advance(2);
    const startedAt = new Date(app.now()).toISOString();
    // Two requests while the history is stale: both get it and say that a newer read runs, and
    // only the first starts a read.
    const staleAnswers = [await app.get("EX-1"), await app.get("EX-1")];
    for (const stale of staleAnswers) {
      expect(stale.status).toBe(200);
      const history = issueRowsSchema.parse(await stale.json());
      expect(history.as_of).toBe(firstReadAt);
      expect(history.refresh).toEqual({ startedAt, failedAt: null, error: null });
    }
    expect(app.reads).toHaveLength(2);

    app.advance(minute);
    app.reads[1]?.resolve(records("EX-1"));
    const refreshedAt = new Date(app.now()).toISOString();
    await until("the refreshed history", async () => {
      const response = await app.get("EX-1");
      if (response.status !== 200) return false;
      const history = issueRowsSchema.parse(await response.json());
      return history.as_of === refreshedAt && history.refresh === undefined;
    });
    expect(app.reads).toHaveLength(2);
  });

  test("a failed refresh serves the stale history; the next read starts 60 s after the failure", async () => {
    const { app, asOf } = await staleAfterFailedRefresh();
    const failedAt = new Date(app.now()).toISOString();
    const stale = await app.get("EX-1");
    expect(stale.status).toBe(200);
    const staleHistory = issueRowsSchema.parse(await stale.json());
    expect(staleHistory.as_of).toBe(asOf);
    expect(staleHistory.refresh).toEqual({ startedAt: null, failedAt, error: readFailed });
    expect(app.reads).toHaveLength(2);

    app.advance(60_000);
    const retried = await app.get("EX-1");
    expect(retried.status).toBe(200);
    const retriedHistory = issueRowsSchema.parse(await retried.json());
    expect(retriedHistory.as_of).toBe(asOf);
    expect(retriedHistory.refresh).toEqual({
      startedAt: new Date(app.now()).toISOString(),
      failedAt,
      error: readFailed,
    });
    expect(app.reads).toHaveLength(3);

    app.reads[2]?.resolve(records("EX-1"));
    const refreshedAt = new Date(app.now()).toISOString();
    await until("the refreshed history", async () => {
      const response = await app.get("EX-1");
      return (
        response.status === 200 &&
        issueRowsSchema.parse(await response.json()).as_of === refreshedAt
      );
    });
    expect(app.reads).toHaveLength(3);
  });

  test("two requests within 60 s of a failed refresh get the stale history and start no read", async () => {
    const { app, asOf } = await staleAfterFailedRefresh();
    const answers = [await app.get("EX-1")];
    app.advance(60_000 - 1);
    answers.push(await app.get("EX-1"));
    for (const answer of answers) {
      expect(answer.status).toBe(200);
      expect(issueRowsSchema.parse(await answer.json()).as_of).toBe(asOf);
    }
    expect(app.reads).toHaveLength(2);
  });

  // Fails if the route asks the store only about the pull requests' repositories: the root's
  // repository, with deploys and no linked pull request, then counts as not shown, and its deploys
  // drop out with no word.
  test("each answer asks about every repository its records name, the root's included", async () => {
    const asked: string[][] = [];
    const app = service(10 * minute, {
      visibility: async (repositories) => {
        asked.push([...repositories]);
        return {
          // LINUX too: the deploy's program, legion-linux, runs that project's work.
          projects: new Set(["EX", "LINUX"]),
          repositories: new Set(repositories.filter((name) => name === "acme/app")),
        };
      },
    });
    await app.get("EX-1");
    const base = records("EX-1");
    const [key, root] = base.issues[0] as SavedRecords["issues"][number];
    app.reads[0]?.resolve({
      ...base,
      issues: [[key, { ...root, repository: "acme/app" }]],
      deploys: [
        {
          program: "legion-linux",
          commit: "a".repeat(40),
          at: t0 + minute,
          href: "https://deploys/1",
        },
      ],
    });
    const rows = issueRowsSchema.parse(await (await app.settledAnswer("EX-1")).json());
    expect(asked.at(-1)).toEqual(["acme/app"]);
    expect(rows.rows.filter((row) => row.kind === "deploy")).toHaveLength(1);
  });

  test("a read that succeeds after a failure lets the next refresh start at once", async () => {
    // A history that goes stale in 30 s, inside the 60 s a failure holds back a refresh.
    const app = service(30_000);
    await app.get("EX-1");
    app.reads[0]?.reject(new Error("Dispatch refused /api/v1/issues/EX-1: busy"));
    expect((await app.settledAnswer("EX-1")).status).toBe(502);
    await app.get("EX-1");
    app.reads[1]?.resolve(records("EX-1"));
    expect((await app.settledAnswer("EX-1")).status).toBe(200);

    app.advance(30_000);
    expect((await app.get("EX-1")).status).toBe(200);
    expect(app.reads).toHaveLength(3);
  });
});

/** Dispatch's and GitHub's answers for a tree whose one pull request has a long Actions suite. */
async function writePullAnswers(answer: (name: string) => string) {
  const at = (minutes: number) => new Date(t0 + minutes * minute).toISOString();
  const id = "example-org/example-repo#7";
  await writeFile(
    answer("issue"),
    JSON.stringify({
      key: "EX-1",
      title: "Title of EX-1",
      status: "in_progress",
      parent: null,
      assignee: "avery.lee@example.test",
      created_at: at(0),
      closed_at: null,
      primary_artifact_id: null,
      plan_artifact_id: null,
      external_links: [
        { url: "https://github.com/example-org/example-repo/pull/7", kind: "github" },
      ],
      pull_request: null,
      children: [],
      artifacts: [],
    })
  );
  await writeFile(
    answer("events"),
    JSON.stringify([
      {
        seq: 1,
        type: "issue.created",
        created_at: at(0),
        actor: { kind: "user", id: "avery.lee@example.test" },
        payload: { status: "in_progress", closed_at: null },
      },
    ])
  );
  const suite = {
    createdAt: at(0),
    updatedAt: at(300),
    status: "COMPLETED",
    conclusion: "SUCCESS",
    app: { slug: "github-actions" },
  };
  await writeFile(
    answer("graphql"),
    JSON.stringify({
      data: {
        p0: {
          pullRequest: {
            number: 7,
            title: `Change ${id}`,
            url: "https://github.com/example-org/example-repo/pull/7",
            state: "MERGED",
            isDraft: false,
            createdAt: at(0),
            mergedAt: at(400),
            closedAt: at(400),
            author: { login: "example-author" },
            commits: {
              totalCount: 1,
              pageInfo: { hasPreviousPage: false, startCursor: "cursor-0" },
              nodes: [
                { commit: { oid: "long1", committedDate: at(0), checkSuites: { nodes: [suite] } } },
              ],
            },
            timelineItems: { pageInfo: { hasNextPage: false }, nodes: [] },
          },
        },
      },
    })
  );
}

describe("limits on the reads", () => {
  const busy = {
    error: {
      code: "busy",
      message:
        "Activity reads at most 2 issue trees at once, and 2 other trees are being read now, so the read of EX-3 did not start. Ask again in a few minutes.",
    },
  };

  test("while 2 reads run, another tree answers 503 busy and starts no read; a free place starts it", async () => {
    const app = service();
    expect((await app.get("EX-1")).status).toBe(503);
    expect((await app.get("EX-2")).status).toBe(503);
    const refused = await app.get("EX-3");
    expect(refused.status).toBe(503);
    expect(refused.headers.get("Retry-After")).toBe("30");
    expect(await refused.json()).toEqual(busy);
    expect(app.reads.map((read) => read.root)).toEqual(["EX-1", "EX-2"]);
    // A tree whose read runs still answers warming.
    expect(await (await app.get("EX-2")).json()).toMatchObject({ error: { code: "warming" } });

    app.reads[0]?.resolve(records("EX-1"));
    expect((await app.settledAnswer("EX-1")).status).toBe(200);
    expect(await (await app.get("EX-3")).json()).toMatchObject({ error: { code: "warming" } });
    expect(app.reads.map((read) => read.root)).toEqual(["EX-1", "EX-2", "EX-3"]);
  });

  // Fails if older rows served while no read could start carry no `refresh`: the reader would
  // take them for fresh.
  test("while 2 reads run, a tree with an older history gets that history, says no newer read runs, and starts no read", async () => {
    const app = service(10 * minute);
    await app.get("EX-1");
    app.reads[0]?.resolve(records("EX-1"));
    const asOf = issueRowsSchema.parse(await (await app.settledAnswer("EX-1")).json()).as_of;
    app.advance(10 * minute);
    await app.get("EX-2");
    await app.get("EX-3");
    const older = await app.get("EX-1");
    expect(older.status).toBe(200);
    const history = issueRowsSchema.parse(await older.json());
    expect(history.as_of).toBe(asOf);
    expect(history.refresh).toEqual({ startedAt: null, failedAt: null, error: null });
    expect(app.reads.map((read) => read.root)).toEqual(["EX-1", "EX-2", "EX-3"]);
  });

  test("a read past its deadline fails with words that name the deadline and aborts its signal; it keeps its place until it ends, and its late answer is dropped", async () => {
    const app = service();
    const deadline = "the read passed its deadline of 20 minutes without an answer";
    await app.get("EX-1");
    await app.get("EX-2");
    app.advance(20 * minute - 1);
    expect(await (await app.get("EX-1")).json()).toMatchObject({ error: { code: "warming" } });
    expect(await (await app.get("EX-3")).json()).toEqual(busy);
    expect(app.reads.map((read) => read.signal.aborted)).toEqual([false, false]);

    app.advance(1);
    const failed = await app.get("EX-1");
    expect(failed.status).toBe(502);
    expect(await failed.json()).toEqual({
      error: { code: "read_failed", message: `The records of EX-1 could not be read: ${deadline}` },
    });
    // Both reads passed their deadline, so both signals aborted with the deadline's words.
    expect(app.reads.map((read) => (read.signal.reason as Error).message)).toEqual([
      deadline,
      deadline,
    ]);
    // Neither read has ended, so both keep their places: EX-3 starts no read.
    expect(await (await app.get("EX-3")).json()).toEqual(busy);
    expect(app.reads).toHaveLength(2);

    // EX-2's read ends, refused late: EX-2 still answers why its read failed, and EX-3 starts.
    app.reads[1]?.reject(new Error("Dispatch refused /api/v1/issues/EX-2: busy"));
    await nextTurn();
    expect(await (await app.get("EX-2")).json()).toEqual({
      error: { code: "read_failed", message: `The records of EX-2 could not be read: ${deadline}` },
    });
    expect(await (await app.get("EX-3")).json()).toMatchObject({ error: { code: "warming" } });
    expect(await (await app.get("EX-1")).json()).toMatchObject({ error: { code: "busy" } });

    // EX-1's first read ends late with an answer, which changes nothing; its place is free, so
    // the next request for EX-1 reads again.
    app.reads[0]?.resolve(records("EX-1"));
    await nextTurn();
    expect(await (await app.get("EX-1")).json()).toMatchObject({
      error: { code: "warming", message: "Reading the records of EX-1…" },
    });
    expect(app.reads.map((read) => read.root)).toEqual(["EX-1", "EX-2", "EX-3", "EX-1"]);
  });

  test("a refresh past its deadline keeps the older history and says that the read failed, not that a newer read runs", async () => {
    const app = service(10 * minute, { readDeadlineMs: 90_000 });
    await app.get("EX-1");
    app.reads[0]?.resolve(records("EX-1"));
    const asOf = issueRowsSchema.parse(await (await app.settledAnswer("EX-1")).json()).as_of;
    app.advance(10 * minute);
    await app.get("EX-1");
    expect(app.reads).toHaveLength(2);
    // The read failed at its deadline, though no request came until 30 s after it.
    const failedAt = new Date(app.now() + 90_000).toISOString();
    app.advance(90_000 + 30_000);
    const failed = issueRowsSchema.parse(await (await app.get("EX-1")).json());
    expect(failed.as_of).toBe(asOf);
    expect(failed.refresh).toEqual({
      startedAt: null,
      failedAt,
      error: "the read passed its deadline of 90 seconds without an answer",
    });
    expect(app.reads).toHaveLength(2);

    // 60 s after the failure the next read starts. The read that passed its deadline then answers
    // late, and the history stays the older one, with the newer read running.
    app.advance(30_000);
    const startedAt = new Date(app.now()).toISOString();
    await app.get("EX-1");
    expect(app.reads).toHaveLength(3);
    app.reads[1]?.resolve(records("EX-1"));
    await nextTurn();
    const later = issueRowsSchema.parse(await (await app.get("EX-1")).json());
    expect(later.as_of).toBe(asOf);
    expect(later.refresh).toEqual({
      startedAt,
      failedAt,
      error: "the read passed its deadline of 90 seconds without an answer",
    });
  });

  test("the route keeps 50 trees and drops the one asked for least recently that has no read running", async () => {
    const app = service();
    // EX-1's read keeps running while EX-2 to EX-50 are read one after another.
    await app.get("EX-1");
    for (let number = 2; number <= 50; number++) {
      const key = `EX-${number}`;
      await app.get(key);
      app.reads.at(-1)?.resolve(records(key));
      expect((await app.settledAnswer(key)).status).toBe(200);
    }
    // Asked again, EX-2 goes after EX-50; EX-3 is now the least recently asked with no read.
    expect((await app.get("EX-2")).status).toBe(200);
    expect((await app.get("EX-51")).status).toBe(503);
    expect(app.reads).toHaveLength(51);

    // Kept: EX-1 with its read, EX-2, and EX-4, each answered without a new read.
    expect(await (await app.get("EX-1")).json()).toMatchObject({ error: { code: "warming" } });
    expect((await app.get("EX-2")).status).toBe(200);
    expect((await app.get("EX-4")).status).toBe(200);
    expect(app.reads).toHaveLength(51);

    // Dropped: EX-3 is read again once a place is free.
    app.reads[50]?.resolve(records("EX-51"));
    expect((await app.settledAnswer("EX-51")).status).toBe(200);
    expect(await (await app.get("EX-3")).json()).toMatchObject({ error: { code: "warming" } });
    expect(app.reads.map((read) => read.root).slice(50)).toEqual(["EX-51", "EX-3"]);
  });

  describe("with this host's reader over stand-in commands", () => {
    // In memory, where the stand-in commands may run (memoryRoot refuses a noexec mount).
    const directories = temporaryDirectories("activity-issue-rows-commands", {
      root: memoryRoot({ need: 1024 * 1024 }),
    });
    const deadlineMs = 20 * minute;
    const failed = (key: string) => ({
      status: 502,
      body: {
        error: {
          code: "read_failed",
          message: `The records of ${key} could not be read: the read passed its deadline of 20 minutes without an answer`,
        },
      },
    });

    /**
     * The route over this host's reader, with a stand-in for `dispatch` and `gh` that writes its
     * process id and the path it reads to a file, and runs until it is killed, or for 30 s at most.
     * A killed stand-in whose path matches the shell pattern `lingering` exits only once the test
     * releases it. With `pull`,
     * Dispatch answers that EX-1 links one merged pull request and GitHub answers that its push
     * has an Actions suite that spans five hours; only the read of that push's check runs runs
     * until it is killed.
     */
    async function hostRoute({ lingering = "", pull = false } = {}) {
      const directory = directories();
      const pids = join(directory, "pids");
      const release = join(directory, "release");
      const command = join(directory, "command");
      const answer = (name: string) => join(directory, `${name}.json`);
      if (pull) await writePullAnswers(answer);
      await writeFile(
        command,
        [
          "#!/bin/sh",
          // Each answer is one process, the shell alone: its own `read` drains stdin and reads the
          // one-line answer file, and `printf` writes it. A process costs hundreds of milliseconds
          // on a busy machine, and the reads before the check-run command run one after another,
          // inside Bun's 5 s for the row.
          ...(pull
            ? [
                'say() { IFS= read -r line < "$1"; printf "%s" "$line"; exit 0; }',
                'case "$2" in',
                `  graphql) while IFS= read -r _; do :; done; say '${answer("graphql")}' ;;`,
                `  repos/*) echo "$$ $2" >> '${pids}'; exec sleep 30 ;;`,
                "esac",
                'case "$3" in',
                `  /api/v1/issues/EX-1) say '${answer("issue")}' ;;`,
                `  /api/v1/issues/EX-1/events*) say '${answer("events")}' ;;`,
                "esac",
              ]
            : []),
          `echo "$$ $3" >> '${pids}'`,
          'case "$3" in',
          `  ${lingering || "/never"})`,
          `    trap 'j=0; until [ -e "${release}" ] || [ $j -ge 1500 ]; do sleep 0.02; j=$((j+1)); done; exit 143' TERM`,
          "    i=0; while [ $i -lt 1500 ]; do sleep 0.02; i=$((i+1)); done ;;",
          "  *) exec sleep 30 ;;",
          "esac",
        ].join("\n"),
        { mode: 0o755 }
      );
      const handle = createHandler(
        issueRowsRoutes({
          read: hostReader({
            dispatch: command,
            gh: command,
            cacheDir: join(directory, "cache"),
            milestones: null,
            // A lingering stand-in ignores SIGTERM until the test releases it; no SIGKILL comes first.
            killGraceMs: 60_000,
          }),
          visibility: async () => ({ projects: null, repositories: null }),
          readDeadlineMs: deadlineMs,
        })
      );
      const started = async () =>
        (await readFile(pids, "utf8").catch(() => ""))
          .split("\n")
          .filter((line) => line !== "")
          .map((line) => {
            const [pid, path] = line.split(" ");
            return { pid: Number(pid), path: path ?? "" };
          });
      return {
        get: async (issue: string) => {
          const response = await handle(
            new Request(`http://activity.test/api/issue-rows?${new URLSearchParams({ issue })}`, {
              headers: { [callerHeader]: "avery.lee@example.test" },
            })
          );
          return { status: response.status, body: await response.json() };
        },
        /** The commands started so far, once there are `count`. */
        started: (count: number) =>
          until(`${count} stand-in commands to start`, async () => {
            const commands = await started();
            return commands.length >= count && commands;
          }),
        release: () => writeFile(release, ""),
        /** Kills each stand-in still running, so a failed row leaves none behind. */
        cleanUp: async () => {
          for (const { pid } of await started())
            if (processRunning(pid)) process.kill(pid, "SIGKILL");
        },
      };
    }

    test("at its deadline a read's commands are killed, though no request comes, and the tree answers why its read failed", async () => {
      const deadlines = holdDeadlines(deadlineMs);
      const app = await hostRoute();
      try {
        expect((await app.get("EX-1")).body).toMatchObject({ error: { code: "warming" } });
        const pid = (await app.started(1))[0]?.pid ?? 0;
        expect(processRunning(pid)).toBe(true);
        deadlines.end();
        await processEnded(pid);
        expect(await app.get("EX-1")).toEqual(failed("EX-1"));
      } finally {
        deadlines.restore();
        await app.cleanUp();
      }
    });

    test("at its deadline a read's check-run commands are killed too, and the tree answers why its read failed", async () => {
      const deadlines = holdDeadlines(deadlineMs);
      const app = await hostRoute({ pull: true });
      try {
        expect((await app.get("EX-1")).body).toMatchObject({ error: { code: "warming" } });
        const rest = (await app.started(1))[0] ?? { pid: 0, path: "" };
        expect(rest.path).toBe(
          "repos/example-org/example-repo/commits/long1/check-runs?per_page=100&filter=all"
        );
        expect(processRunning(rest.pid)).toBe(true);
        deadlines.end();
        await processEnded(rest.pid);
        expect(await app.get("EX-1")).toEqual(failed("EX-1"));
      } finally {
        deadlines.restore();
        await app.cleanUp();
      }
    });

    test("a read past its deadline keeps its place among the 2 until every command it started has exited", async () => {
      const deadlines = holdDeadlines(deadlineMs);
      // Each read's issue read lingers after it is killed, until the test releases it.
      const app = await hostRoute({ lingering: "/api/v1/issues/*" });
      try {
        await app.get("EX-1");
        await app.get("EX-2");
        const first = await app.started(2);
        expect(first.map(({ path }) => path).sort()).toEqual([
          "/api/v1/issues/EX-1",
          "/api/v1/issues/EX-2",
        ]);
        deadlines.end();
        // Both reads failed at their deadline. Their issue reads got the signal and still run.
        expect(await app.get("EX-1")).toEqual(failed("EX-1"));
        expect(await app.get("EX-2")).toEqual(failed("EX-2"));
        expect(first.filter(({ pid }) => processRunning(pid))).toEqual(first);
        expect(await app.get("EX-3")).toEqual({ status: 503, body: busy });

        // Once those exit, the reads end and EX-3 starts.
        await app.release();
        await Promise.all(first.map(({ pid }) => processEnded(pid)));
        await until(
          "EX-3 to start its read",
          async () => (await app.get("EX-3")).body.error?.code === "warming"
        );
        // EX-3's read ends at its deadline too, and its commands exit when killed.
        const all = await app.started(first.length + 1);
        deadlines.end();
        await Promise.all(all.map(({ pid }) => processEnded(pid)));
      } finally {
        deadlines.restore();
        await app.cleanUp();
      }
    });
  });
});

const sources: Sources = {
  async *issues() {},
  async *memberships() {},
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

describe("what the rows show", () => {
  /** EX-1's records, with PRIV-2 under it linking a pull request of a repository not shown. */
  function tree(): SavedRecords {
    const base = records("EX-1");
    const [[, root]] = base.issues as [[string, SavedRecords["issues"][number][1]]];
    const hidden = records("PRIV-2").issues[0]?.[1];
    if (!hidden) throw new Error("no record");
    return {
      ...base,
      issues: [
        ["EX-1", { ...root, children: ["PRIV-2"] }],
        [
          "PRIV-2",
          {
            ...hidden,
            parent: "EX-1",
            pulls: [{ id: "secret/repo#4", linkedAt: t0, links: [{ from: t0, to: null }] }],
            sessions: [{ id: "00000000-0000-4000-8000-000000000001", times: [t0 + minute] }],
          },
        ],
      ],
    };
  }
  const hidePriv: IssueRowsOptions["visibility"] = async (repositories) => ({
    projects: new Set(["EX"]),
    repositories: new Set(repositories.filter((name) => name !== "secret/repo")),
  });

  // Fails if a root Activity does not show starts a read, or answers other than an unknown issue.
  test("a root Activity does not show answers 404 and starts no read", async () => {
    const app = service(10 * minute, { visibility: hidePriv });
    const refused = await app.get("PRIV-2");
    expect(refused.status).toBe(404);
    expect(await refused.json()).toEqual({
      error: { code: "not_found", message: "Activity has no records of PRIV-2.", field: "issue" },
    });
    expect(app.reads).toHaveLength(0);
  });

  // Fails if the answer holds an issue or pull request Activity does not show, or if the
  // visibility is read once per read and not at each answer. The control answer shows both.
  test("each answer leaves out what Activity shows no more, with no new read", async () => {
    let hide = false;
    const app = service(10 * minute, {
      visibility: async (repositories, signal) =>
        hide ? hidePriv(repositories, signal) : { projects: null, repositories: null },
    });
    await app.get("EX-1");
    app.reads[0]?.resolve(tree());
    const all = JSON.stringify(await (await app.settledAnswer("EX-1")).json());
    expect(all).toContain("PRIV-2");
    expect(all).toContain("secret/repo");
    hide = true;
    const shown = await app.get("EX-1");
    expect(shown.status).toBe(200);
    const text = JSON.stringify(issueRowsSchema.parse(await shown.json()));
    expect(text).not.toContain("PRIV-2");
    expect(text).not.toContain("secret/repo");
    expect(app.reads).toHaveLength(1);
  });

  // Fails if a store that hides projects shows every project, if the projects are not the last
  // generation's, or if a repository the store does not name is shown.
  test("Activity shows the projects its last generation found visible and the repositories the store names", async () => {
    const surfaces = await loadSurfaceModules();
    const registry = registerSurfaces(
      surfaces,
      createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: "http://127.0.0.1:9/" })
    );
    const model = registry.openWriter(":memory:");
    const asked: unknown[] = [];
    const store = ((_sql: string, params: unknown, decode: (raw: unknown) => unknown) => {
      asked.push(params);
      return (async function* () {
        yield decode({ repository: "acme/app" });
      })();
    }) as unknown as StoreReader;
    try {
      model.db.run("INSERT INTO visible_projects VALUES ('EX', 'EX-1')");
      const everything = await activityVisibility({ model, sources, store })(
        ["acme/app"],
        AbortSignal.timeout(5_000)
      );
      expect(everything).toEqual({ projects: null, repositories: null });
      expect(asked).toEqual([]);
      const filtered = await activityVisibility({
        model,
        sources: { ...sources, visibleProjects: async () => [] },
        store,
      })(["acme/app", "secret/repo"], AbortSignal.timeout(5_000));
      expect(filtered).toEqual({
        projects: new Set(["EX"]),
        repositories: new Set(["acme/app"]),
      });
      expect(asked).toEqual([{ repositories: ["acme/app", "secret/repo"] }]);
    } finally {
      model.close();
    }
  });

  // Fails if a service with no commands set starts reads that hang, or fails without naming the
  // settings.
  test("with no commands set, each read fails and names the settings", async () => {
    const surfaces = await loadSurfaceModules();
    const registry = registerSurfaces(
      surfaces,
      createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: "http://127.0.0.1:9/" })
    );
    const model = registry.openWriter(":memory:");
    try {
      const store = (() => {
        throw new Error("This service shows every project, so it reads no store.");
      }) as unknown as StoreReader;
      const [route] = routes({ model, sources, store }, {});
      if (!route) throw new Error("no route");
      const handle = createHandler([route]);
      const get = () =>
        handle(
          new Request("http://activity.test/api/issue-rows?issue=EX-1", {
            headers: { [callerHeader]: "avery.lee@example.test" },
          })
        );
      expect((await get()).status).toBe(503);
      const failed = await until("the read to fail", async () => {
        const response = await get();
        return response.status === 502 && response;
      });
      expect(await failed.json()).toMatchObject({
        error: {
          code: "read_failed",
          message: expect.stringContaining(
            "ACTIVITY_ISSUE_ROWS_DISPATCH and ACTIVITY_ISSUE_ROWS_GH"
          ),
        },
      });
    } finally {
      model.close();
    }
  });

  // Small directories that the test only lists: memory holds them.
  const cacheDirectories = temporaryDirectories("activity-issue-rows-cache", {
    root: memoryRoot({ need: 1024 * 1024 }),
  });
  /** A model for routes that build with no generation: such a service shows every project. */
  async function emptyModel() {
    const registry = registerSurfaces(
      await loadSurfaceModules(),
      createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: "http://127.0.0.1:9/" })
    );
    return registry.openWriter(":memory:");
  }
  const noStore = (() => {
    throw new Error("This service shows every project, so it reads no store.");
  }) as unknown as StoreReader;
  // Fails if each read worker's start makes a directory of its own (none removes them), or if the
  // records go where another user could write them.
  test("every read worker keeps the records in the one cache of the service's data directory, and a worker's start makes no directory", async () => {
    const directory = cacheDirectories();
    const tmp = join(directory, "tmp");
    const data = join(directory, "data");
    await mkdir(tmp);
    await mkdir(data);
    const env = {
      TMPDIR: tmp,
      ACTIVITY_DB_PATH: join(data, "model.sqlite"),
      ACTIVITY_ISSUE_ROWS_DISPATCH: "dispatch",
      ACTIVITY_ISSUE_ROWS_GH: "gh",
    };
    expect(issueRowsCache(env)).toBe(join(data, "issue-rows-cache"));
    expect(issueRowsCache({ ...env, ACTIVITY_ISSUE_ROWS_CACHE: "/srv/rows" })).toBe("/srv/rows");
    expect(issueRowsCache({ TMPDIR: tmp })).toBeNull();
    const model = await emptyModel();
    try {
      // Three read workers start: none makes a directory before a read.
      for (let worker = 0; worker < 3; worker++) routes({ model, sources, store: noStore }, env);
      expect([await readdir(tmp), await readdir(data)]).toEqual([[], []]);
    } finally {
      model.close();
    }
  });

  test("with commands set but no directory for the records, each read fails and names the settings", async () => {
    const model = await emptyModel();
    try {
      const env = { ACTIVITY_ISSUE_ROWS_DISPATCH: "dispatch", ACTIVITY_ISSUE_ROWS_GH: "gh" };
      const [route] = routes({ model, sources, store: noStore }, env);
      if (!route) throw new Error("no route");
      const handle = createHandler([route]);
      const get = () =>
        handle(
          new Request("http://activity.test/api/issue-rows?issue=EX-1", {
            headers: { [callerHeader]: "avery.lee@example.test" },
          })
        );
      expect((await get()).status).toBe(503);
      const failed = await until("the read to fail", async () => {
        const response = await get();
        return response.status === 502 && response;
      });
      expect(await failed.json()).toMatchObject({
        error: {
          message: expect.stringContaining("ACTIVITY_ISSUE_ROWS_CACHE or ACTIVITY_DB_PATH"),
        },
      });
    } finally {
      model.close();
    }
  });
});

describe("where the route is served", () => {
  test("the Activity service's read workers serve /api/issue-rows, and its main process does not", async () => {
    const surfaces = await loadSurfaceModules();
    const history = surfaces.filter((surface) => "issueRowsRoutes" in surface);
    expect(history).toHaveLength(1);
    expect(history[0]?.mainRoutes).toBeUndefined();
    const registry = registerSurfaces(
      surfaces,
      createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: "http://127.0.0.1:9/" })
    );
    const main = registry
      .mainRoutes({
        issueTimelineVisibility() {
          throw new Error("Building the routes reads no visibility.");
        },
        spawnSurface() {
          throw new Error("Building the routes starts no surface process.");
        },
      })
      .map((route) => route.path);
    // Other surfaces' main routes are built, so the list is not empty for a reason of its own.
    expect(main.length).toBeGreaterThan(0);
    expect(main).not.toContain("/api/issue-rows");
    const model = registry.openWriter(":memory:");
    try {
      const reads = registry.routes({ model, sources }).map((route) => route.path);
      expect(reads).toContain("/api/issue-rows");
    } finally {
      model.close();
    }
  });
});
