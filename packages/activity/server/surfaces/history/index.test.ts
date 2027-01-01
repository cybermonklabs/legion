import { describe, expect, test } from "bun:test";
import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { setImmediate as nextTurn } from "node:timers/promises";
import { holdDeadlines } from "@legion/test-fixtures/held-deadlines";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { processEnded, processRunning } from "@legion/test-fixtures/process-end";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { historySchema } from "../../../shared/history";
import { callerHeader, createHandler } from "../../http";
import { createReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { loadSurfaceModules } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";
import type { TreeRecords } from "./collect";
import { issueRecord } from "./dispatch";
import { type HistoryRouteOptions, historyRoutes, hostReader } from "./index";

const minute = 60_000;
const t0 = Date.UTC(2026, 0, 1);

function records(key: string): TreeRecords {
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
  return { issues: new Map([[key, issue]]), pulls: new Map(), unknowns: [] };
}

type Read = {
  root: string;
  progress: (words: string) => void;
  signal: AbortSignal;
  resolve: (records: TreeRecords) => void;
  reject: (cause: Error) => void;
};

/** The route over a read the test settles by hand, and a clock the test moves. */
function service(maxAgeMs = 10 * minute, options: Partial<HistoryRouteOptions> = {}) {
  let clock = t0 + 60 * minute;
  const reads: Read[] = [];
  const handle = createHandler(
    historyRoutes({
      read: (root, progress, signal) => {
        const { promise, resolve, reject } = Promise.withResolvers<TreeRecords>();
        reads.push({ root, progress, signal, resolve, reject });
        return promise;
      },
      now: () => clock,
      maxAgeMs,
      ...options,
    })
  );
  const get = (issue?: string) =>
    handle(
      new Request(
        `http://activity.test/api/history${issue === undefined ? "" : `?${new URLSearchParams({ issue })}`}`,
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
  const readAt = historySchema.parse(await first.json()).readAt;
  app.advance(10 * minute + 1);
  expect((await app.get("EX-1")).status).toBe(200);
  expect(app.reads).toHaveLength(2);
  app.reads[1]?.reject(new Error("GitHub gave no answer: connection reset"));
  // The failed read settles in microtasks, and the event loop's next turn comes after them.
  await nextTurn();
  return { app, readAt };
}

describe("GET /api/history", () => {
  test("the first request answers warming with the read's progress; the settled read answers the history", async () => {
    const app = service();
    const first = await app.get("EX-1");
    expect(first.status).toBe(503);
    expect(first.headers.get("Retry-After")).toBe("3");
    expect(await first.json()).toMatchObject({
      error: { code: "warming", message: "Reading the records of EX-1…" },
    });
    expect(app.reads.map((read) => read.root)).toEqual(["EX-1"]);

    app.reads[0]?.progress("Read 2 issues of EX-1");
    const second = await app.get("EX-1");
    expect(second.status).toBe(503);
    expect(second.headers.get("Retry-After")).toBe("3");
    expect(await second.json()).toMatchObject({
      error: { code: "warming", message: "Read 2 issues of EX-1…" },
    });
    expect(app.reads).toHaveLength(1);

    app.reads[0]?.resolve(records("EX-1"));
    const ready = await app.settledAnswer("EX-1");
    expect(ready.status).toBe(200);
    const history = historySchema.parse(await ready.json());
    expect(history.issue.key).toBe("EX-1");
    expect(history.readAt).toBe(new Date(app.now()).toISOString());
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

  test("a failed read answers 502 read_failed once; the next request reads again", async () => {
    const app = service();
    expect((await app.get("EX-1")).status).toBe(503);
    app.reads[0]?.reject(new Error("Dispatch refused /api/v1/issues/EX-1: issue not found"));
    const failed = await app.settledAnswer("EX-1");
    expect(failed.status).toBe(502);
    expect(await failed.json()).toMatchObject({
      error: { code: "read_failed", message: expect.stringContaining("issue not found") },
    });
    expect(app.reads).toHaveLength(1);

    const retry = await app.get("EX-1");
    expect(retry.status).toBe(503);
    expect(app.reads).toHaveLength(2);
    app.reads[1]?.resolve(records("EX-1"));
    const ready = await app.settledAnswer("EX-1");
    expect(ready.status).toBe(200);
    expect(historySchema.parse(await ready.json()).issue.key).toBe("EX-1");
  });

  test("a history older than maxAgeMs is served while one new read runs", async () => {
    const app = service(10 * minute);
    await app.get("EX-1");
    app.reads[0]?.resolve(records("EX-1"));
    const first = await app.settledAnswer("EX-1");
    expect(first.status).toBe(200);
    const firstReadAt = historySchema.parse(await first.json()).readAt;

    app.advance(10 * minute - 1);
    const fresh = await app.get("EX-1");
    expect(fresh.status).toBe(200);
    expect(historySchema.parse(await fresh.json()).refresh).toBeNull();
    expect(app.reads).toHaveLength(1);

    app.advance(2);
    const startedAt = new Date(app.now()).toISOString();
    // Two requests while the history is stale: both get it and say that a newer read runs, and
    // only the first starts a read.
    const staleAnswers = [await app.get("EX-1"), await app.get("EX-1")];
    for (const stale of staleAnswers) {
      expect(stale.status).toBe(200);
      const history = historySchema.parse(await stale.json());
      expect(history.readAt).toBe(firstReadAt);
      expect(history.refresh).toEqual({ startedAt, failedAt: null, error: null });
    }
    expect(app.reads).toHaveLength(2);

    app.advance(minute);
    app.reads[1]?.resolve(records("EX-1"));
    const refreshedAt = new Date(app.now()).toISOString();
    await until("the refreshed history", async () => {
      const response = await app.get("EX-1");
      if (response.status !== 200) return false;
      const history = historySchema.parse(await response.json());
      return history.readAt === refreshedAt && history.refresh === null;
    });
    expect(app.reads).toHaveLength(2);
  });

  test("a failed refresh serves the stale history; the next read starts 60 s after the failure", async () => {
    const { app, readAt } = await staleAfterFailedRefresh();
    const failedAt = new Date(app.now()).toISOString();
    const stale = await app.get("EX-1");
    expect(stale.status).toBe(200);
    const staleHistory = historySchema.parse(await stale.json());
    expect(staleHistory.readAt).toBe(readAt);
    expect(staleHistory.refresh).toEqual({
      startedAt: null,
      failedAt,
      error: "GitHub gave no answer: connection reset",
    });
    expect(app.reads).toHaveLength(2);

    app.advance(60_000);
    const retried = await app.get("EX-1");
    expect(retried.status).toBe(200);
    const retriedHistory = historySchema.parse(await retried.json());
    expect(retriedHistory.readAt).toBe(readAt);
    expect(retriedHistory.refresh).toEqual({
      startedAt: new Date(app.now()).toISOString(),
      failedAt,
      error: "GitHub gave no answer: connection reset",
    });
    expect(app.reads).toHaveLength(3);

    app.reads[2]?.resolve(records("EX-1"));
    const refreshedAt = new Date(app.now()).toISOString();
    await until("the refreshed history", async () => {
      const response = await app.get("EX-1");
      return (
        response.status === 200 && historySchema.parse(await response.json()).readAt === refreshedAt
      );
    });
    expect(app.reads).toHaveLength(3);
  });

  test("two requests within 60 s of a failed refresh get the stale history and start no read", async () => {
    const { app, readAt } = await staleAfterFailedRefresh();
    const answers = [await app.get("EX-1")];
    app.advance(60_000 - 1);
    answers.push(await app.get("EX-1"));
    for (const answer of answers) {
      expect(answer.status).toBe(200);
      expect(historySchema.parse(await answer.json()).readAt).toBe(readAt);
    }
    expect(app.reads).toHaveLength(2);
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
    // A tree whose read runs still answers its progress.
    expect(await (await app.get("EX-2")).json()).toMatchObject({ error: { code: "warming" } });

    app.reads[0]?.resolve(records("EX-1"));
    expect((await app.settledAnswer("EX-1")).status).toBe(200);
    expect(await (await app.get("EX-3")).json()).toMatchObject({ error: { code: "warming" } });
    expect(app.reads.map((read) => read.root)).toEqual(["EX-1", "EX-2", "EX-3"]);
  });

  test("while 2 reads run, a tree with an older history gets that history and starts no read", async () => {
    const app = service(10 * minute);
    await app.get("EX-1");
    app.reads[0]?.resolve(records("EX-1"));
    const readAt = historySchema.parse(await (await app.settledAnswer("EX-1")).json()).readAt;
    app.advance(10 * minute);
    await app.get("EX-2");
    await app.get("EX-3");
    const older = await app.get("EX-1");
    expect(older.status).toBe(200);
    const history = historySchema.parse(await older.json());
    expect(history.readAt).toBe(readAt);
    expect(history.refresh).toBeNull();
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

    // EX-1's first read ends late with words and an answer, which change nothing; its place is
    // free, so the next request for EX-1 reads again.
    app.reads[0]?.progress("Read 9 issues of EX-1");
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
    const readAt = historySchema.parse(await (await app.settledAnswer("EX-1")).json()).readAt;
    app.advance(10 * minute);
    await app.get("EX-1");
    expect(app.reads).toHaveLength(2);
    // The read failed at its deadline, though no request came until 30 s after it.
    const failedAt = new Date(app.now() + 90_000).toISOString();
    app.advance(90_000 + 30_000);
    const failed = historySchema.parse(await (await app.get("EX-1")).json());
    expect(failed.readAt).toBe(readAt);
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
    const later = historySchema.parse(await (await app.get("EX-1")).json());
    expect(later.readAt).toBe(readAt);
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
    const directories = temporaryDirectories("activity-history-commands", {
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
     * releases it. With `notes`, the reader also reads a milestone history file. With `pull`,
     * Dispatch answers that EX-1 links one merged pull request and GitHub answers that its push
     * has an Actions suite that spans five hours; only the read of that push's check runs runs
     * until it is killed.
     */
    async function hostRoute({ lingering = "", notes = false, pull = false } = {}) {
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
        historyRoutes({
          read: hostReader(undefined, {
            dispatch: command,
            gh: command,
            cacheDir: join(directory, "cache"),
            sources: {
              causes: notes ? { issue: "DEMO-90", slug: "causes-{key}" } : null,
              milestones: null,
            },
            // A lingering stand-in ignores SIGTERM until the test releases it; no SIGKILL comes first.
            killGraceMs: 60_000,
          }),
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
            new Request(`http://activity.test/api/history?${new URLSearchParams({ issue })}`, {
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
      // Each read's issue read exits when killed; its milestone history read lingers.
      const app = await hostRoute({ lingering: "*/artifacts/*", notes: true });
      try {
        await app.get("EX-1");
        await app.get("EX-2");
        const first = await app.started(4);
        const tree = first.filter(({ path }) => !path.includes("/artifacts/"));
        const notes = first.filter(({ path }) => path.includes("/artifacts/"));
        expect([tree.length, notes.length]).toEqual([2, 2]);
        deadlines.end();
        // Both reads failed at their deadline. Their issue reads are gone; their milestone
        // history reads got the signal and still run.
        expect(await app.get("EX-1")).toEqual(failed("EX-1"));
        expect(await app.get("EX-2")).toEqual(failed("EX-2"));
        await Promise.all(tree.map(({ pid }) => processEnded(pid)));
        expect(notes.filter(({ pid }) => processRunning(pid))).toEqual(notes);
        expect(await app.get("EX-3")).toEqual({ status: 503, body: busy });

        // Once those exit, the reads end and EX-3 starts.
        await app.release();
        await Promise.all(notes.map(({ pid }) => processEnded(pid)));
        await until(
          "EX-3 to start its read",
          async () => (await app.get("EX-3")).body.error?.code === "warming"
        );
        // EX-3's read ends at its deadline too, and its commands exit when killed.
        const all = await app.started(first.length + 2);
        deadlines.end();
        await Promise.all(all.map(({ pid }) => processEnded(pid)));
      } finally {
        deadlines.restore();
        await app.cleanUp();
      }
    });
  });
});

describe("where the route is served", () => {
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

  test("the Activity service's surfaces build no /api/history: only the history server serves it", async () => {
    const surfaces = await loadSurfaceModules();
    const history = surfaces.filter((surface) => "historyRoutes" in surface);
    // The history surface is among the modules, so its route is missing for no other reason.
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
    expect(main).not.toContain("/api/history");
    const model = registry.openWriter(":memory:");
    try {
      const reads = registry.routes({ model, sources }).map((route) => route.path);
      expect(reads.length).toBeGreaterThan(0);
      expect(reads).not.toContain("/api/history");
    } finally {
      model.close();
    }
  });
});
