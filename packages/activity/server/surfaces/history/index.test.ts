import { describe, expect, test } from "bun:test";
import { setImmediate as nextTurn } from "node:timers/promises";
import { until } from "@legion/test-fixtures/wait";
import { historySchema } from "../../../shared/history";
import { callerHeader, createHandler } from "../../http";
import type { TreeRecords } from "./collect";
import { issueRecord } from "./dispatch";
import { historyRoutes } from "./index";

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
  resolve: (records: TreeRecords) => void;
  reject: (cause: Error) => void;
};

/** The route over a read the test settles by hand, and a clock the test moves. */
function service(maxAgeMs = 10 * minute) {
  let clock = t0 + 60 * minute;
  const reads: Read[] = [];
  const handle = createHandler(
    historyRoutes({
      read: (root, progress) => {
        const { promise, resolve, reject } = Promise.withResolvers<TreeRecords>();
        reads.push({ root, progress, resolve, reject });
        return promise;
      },
      now: () => clock,
      maxAgeMs,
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
