import { expect, spyOn, test } from "bun:test";
import type { CheckBlock, IssueCheckResults } from "@legion/contracts";
import { QueryObserver, type QueryObserverOptions } from "@tanstack/react-query";

import { appQueryClient, inABrowser } from "../__tests__/app-query-client";
import { onFakeClock, settle, tick } from "../__tests__/fake-clock";
import { restorePageVisibility, setPageHidden } from "../__tests__/page-visibility";
import { check } from "../features/issue-page/verification-filter/verification-fixtures";
import { EVENT_FRESH } from "../features/refs/reference-target";
import { ApiError, api } from "./client";
import { checkHistoryQuery, issueResultsQuery, standingResultsQuery } from "./queries";
import type { DispatchQueryClient } from "./query-client";

const KEY = "CORE-1";
const MINUTE_MS = 60_000;

type CI = NonNullable<CheckBlock["ci"]>;

function ciOf(state: CI["state"], kind: string): CI {
  return { case: kind, detail: "", line: "", run: "browser-tests", state };
}

const PASSED_CI = ciOf("pass", "success");
const UNREAD_CI = ciOf("unread", "read_failed");
const PASSED = check({ block_id: "c-ci", ci: PASSED_CI });
const UNREAD = check({
  block_id: "c-ci",
  ci: UNREAD_CI,
  ci_unread: true,
  pass_stands: { answer: "unknown", reason: "read_failed" },
});

interface Rig {
  answer: () => Promise<readonly CheckBlock[]>;
  readonly client: DispatchQueryClient;
  readonly readAt: number[];
  readonly readKeys: string[];
  readonly open: (options?: object) => Promise<QueryObserver>;
}

const VIEWS = {
  "the issue page's query": issueResultsQuery(KEY),
  "the Dashboard's query": standingResultsQuery(KEY, false),
  "the Verification view's query": standingResultsQuery(KEY, true),
  "the opened list of earlier results": checkHistoryQuery(KEY, "c-ci"),
};

function onAPage(
  body: (rig: Rig) => Promise<void>,
  query: (typeof VIEWS)[keyof typeof VIEWS] = VIEWS["the issue page's query"]
): Promise<void> {
  return inABrowser(() =>
    onFakeClock(async () => {
      const start = Date.now();
      const client = appQueryClient();
      const views: QueryObserver[] = [];
      const rig: Rig = {
        answer: async () => [UNREAD],
        client,
        open: async (options = {}) => {
          const view = new QueryObserver(client, {
            ...query,
            ...EVENT_FRESH,
            ...options,
          } as QueryObserverOptions);
          view.subscribe(() => {});
          views.push(view);
          await settle();
          return view;
        },
        readAt: [],
        readKeys: [],
      };
      const answer = async (issue: string) => {
        rig.readAt.push(Math.round((Date.now() - start) / 1_000));
        rig.readKeys.push(issue);
        return {
          checks: [...(await rig.answer())],
          issue,
          verification_artifact_id: "artifact-verification",
        } satisfies IssueCheckResults;
      };
      const reads = [
        spyOn(api, "getIssueChecks").mockImplementation(answer),
        spyOn(api, "getIssueResults").mockImplementation(answer),
      ];
      try {
        await body(rig);
      } finally {
        for (const view of views) view.destroy();
        client.clear();
        for (const read of reads) read.mockRestore();
        restorePageVisibility();
      }
    })
  );
}

function waits(readAt: readonly number[]): number[] {
  return readAt.slice(1).map((at, index) => at - (readAt[index] ?? 0));
}

for (const [name, query] of Object.entries(VIEWS)) {
  test(`${name} reads again after 30 s, then after longer waits, never more than 5 minutes`, () =>
    onAPage(async ({ open, readAt }) => {
      await open();
      await tick(24 * MINUTE_MS);
      expect(waits(readAt)).toEqual([30, 60, 120, 240, 300, 300, 300]);
    }, query));
}

test("the first answer with no unread check ends the reads, and a later outage starts at 30 s", () =>
  onAPage(async (rig) => {
    await rig.open();
    await tick(4 * MINUTE_MS);
    expect(rig.readAt).toEqual([0, 30, 90, 210]);

    rig.answer = async () => [PASSED];
    await tick(30 * MINUTE_MS);
    expect(rig.readAt.slice(4)).toEqual([450]);

    rig.answer = async () => [UNREAD];
    await rig.client.invalidateQueries({ queryKey: ["issue", KEY, "results"] });
    await tick(2 * MINUTE_MS);
    expect(waits(rig.readAt.slice(5))).toEqual([30, 60]);
  }));

test("views that open at different times share one read for each wait", () =>
  onAPage(async ({ open, readAt }) => {
    await open();
    await open();
    await open({ enabled: false });
    await tick(10_000);
    await open();
    await tick(35_000);
    const view = await open();
    await tick(15_000);
    view.destroy();
    await tick(23 * MINUTE_MS);
    expect(waits(readAt)).toEqual([30, 60, 120, 240, 300, 300, 300]);
  }));

test("a read that something else asks for does not lengthen the wait", () =>
  onAPage(async ({ client, open, readAt }) => {
    await open();
    for (let event = 0; event < 5; event += 1) {
      await tick(10_000);
      await client.invalidateQueries({ queryKey: ["issue", KEY, "results"] });
    }
    await tick(2 * MINUTE_MS);
    expect(readAt).toEqual([0, 10, 20, 30, 40, 50, 80, 140]);
  }));

test("a hidden page sends no read, and reads again once it is shown", () =>
  onAPage(async ({ open, readAt }) => {
    await open();
    await tick(1_000);
    setPageHidden(true);
    await tick(20 * MINUTE_MS);
    expect(readAt).toEqual([0]);

    setPageHidden(false);
    await tick(30_000);
    expect(readAt).toHaveLength(2);
  }));

test("a page that opens while an older read is out, and gets its unread answer, reads again after 30 s", () =>
  onAPage(async (rig) => {
    const view = await rig.open();
    await tick(8 * MINUTE_MS);
    expect(waits(rig.readAt)).toEqual([30, 60, 120, 240]);
    const older = Promise.withResolvers<readonly CheckBlock[]>();
    rig.answer = () => older.promise;
    void rig.client.invalidateQueries({ queryKey: ["issue", KEY, "results"] });
    view.destroy();
    await rig.open({ refetchOnMount: "always" });
    await tick(5_000);
    rig.answer = async () => [PASSED];
    older.resolve([UNREAD]);
    await settle();
    await tick(29_500);
    expect(rig.readAt.slice(5)).toEqual([480]);

    await tick(MINUTE_MS);
    expect(rig.readAt.slice(5)).toEqual([480, 515]);
  }));

test("a view that moves to another issue whose kept answer is unread reads it after 30 s", () =>
  onAPage(async ({ client, open, readAt, readKeys }) => {
    const other = issueResultsQuery("CORE-2");
    client.setQueryData(other.queryKey, {
      checks: [UNREAD],
      issue: "CORE-2",
      verification_artifact_id: "artifact-verification",
    });
    const view = await open();
    await tick(40_000);
    expect(readAt).toEqual([0, 30]);

    view.setOptions({ ...other, ...EVENT_FRESH } as QueryObserverOptions);
    await tick(2 * MINUTE_MS);
    expect(readAt.slice(2)).toEqual([70, 130]);
    expect(readKeys).toEqual([KEY, KEY, "CORE-2", "CORE-2"]);
  }));

test("a reread that fails is followed by the next one, after a longer wait", () =>
  onAPage(async (rig) => {
    await rig.open({ retry: false });
    await tick(1_000);
    rig.answer = () =>
      Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "the read is refused" }));
    await tick(4 * MINUTE_MS);
    expect(waits(rig.readAt)).toEqual([30, 60, 120]);
  }));

test.each<[string, Partial<CheckBlock>, number[]]>([
  [
    "reads again for a check that failed at one head and has unread CI at a head it does not name",
    { ci: ciOf("fail", "failure"), ci_unread: true, pass_stands: { answer: "no" } },
    [0, 30, 90, 210],
  ],
  [
    "sends no extra read for a check whose pass has no known place",
    { ci: PASSED_CI, pass_stands: { answer: "unknown" } },
    [0],
  ],
  [
    "sends no extra read for the unread CI of a server that gives no ci_unread",
    { ci: UNREAD_CI, pass_stands: { answer: "unknown", reason: "read_failed" } },
    [0],
  ],
])("the Dashboard %s", (_name, partial, readAt) =>
  onAPage(async (rig) => {
    rig.answer = async () => [PASSED, check({ block_id: "c-row", ...partial })];
    await rig.open();
    await tick(6 * MINUTE_MS);
    expect(rig.readAt).toEqual(readAt);
  }, VIEWS["the Dashboard's query"])
);
