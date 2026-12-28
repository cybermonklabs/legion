import { expect, spyOn, test } from "bun:test";
import { QueryObserver, type QueryObserverOptions } from "@tanstack/react-query";

import { appQueryClient, inABrowser } from "../__tests__/app-query-client";
import { onFakeClock, settle, tick } from "../__tests__/fake-clock";
import { restorePageVisibility, setPageHidden } from "../__tests__/page-visibility";
import { check } from "../features/issue-page/verification-filter/verification-fixtures";
import { EVENT_FRESH } from "../features/refs/reference-target";
import { ApiError, api } from "./client";
import { issueResultsQuery, standingResultsQuery } from "./queries";
import type { DispatchQueryClient } from "./query-client";
import type { CheckBlock, IssueCheckResults } from "./types";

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
  pass_stands: { answer: "unknown", reason: "read_failed" },
});

function atHeads(...cis: CI[]): NonNullable<CheckBlock["pass_stands"]["subjects"]> {
  return cis.map((ci, index) => ({
    answer: ci.state === "pass" ? "yes" : ci.state === "unread" ? "unknown" : "no",
    basis: { commit: `${index}`, kind: "pull_request", pull_request: index },
    ci,
  }));
}

interface Rig {
  answer: () => Promise<readonly CheckBlock[]>;
  readonly client: DispatchQueryClient;
  readonly readAt: number[];
  readonly open: (options?: object) => Promise<QueryObserver>;
}

const VIEWS = {
  "the issue page's query": issueResultsQuery(KEY),
  "the Dashboard's query": standingResultsQuery(KEY, false),
  "the Verification tab's query": standingResultsQuery(KEY, true),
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
      };
      const results = spyOn(api, "getIssueResults").mockImplementation(async () => {
        rig.readAt.push(Math.round((Date.now() - start) / 1_000));
        return {
          checks: [...(await rig.answer())],
          issue: KEY,
          verification_artifact_id: "artifact-verification",
        } satisfies IssueCheckResults;
      });
      try {
        await body(rig);
      } finally {
        for (const view of views) view.destroy();
        client.clear();
        results.mockRestore();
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
  onAPage(async ({ client, open, readAt }) => {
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

async function readsOver6Minutes(partial: Partial<CheckBlock>): Promise<readonly number[]> {
  let readAt: readonly number[] = [];
  await onAPage(async (rig) => {
    rig.answer = async () => [PASSED, check({ block_id: "c-row", ...partial })];
    await rig.open();
    await tick(6 * MINUTE_MS);
    readAt = rig.readAt;
  });
  return readAt;
}

const FAILED_CI = ciOf("fail", "failure");

test.each<[string, Partial<CheckBlock>]>([
  ["Dispatch could not read its CI record", { ci: UNREAD_CI }],
  ["GitHub did not answer the read of its CI", { ci: ciOf("unread", "github_unreadable") }],
  [
    "CI failed at its first head and could not be read at its second",
    { ci: FAILED_CI, pass_stands: { answer: "no", subjects: atHeads(FAILED_CI, UNREAD_CI) } },
  ],
  [
    "CI could not be read at a head that the Dashboard's answer leaves out",
    { ci: PASSED_CI, pass_stands: { answer: "unknown" } },
  ],
])("the page reads again for a check where %s", async (_name, partial) => {
  expect(await readsOver6Minutes(partial)).toEqual([0, 30, 90, 210]);
});

test.each<[string, Partial<CheckBlock>]>([
  ["CI passed", { ci: PASSED_CI, pass_stands: { answer: "yes", subjects: atHeads(PASSED_CI) } }],
  ["CI failed", { ci: FAILED_CI, pass_stands: { answer: "no", subjects: atHeads(FAILED_CI) } }],
  ["CI has no run", { ci: ciOf("no_result", "absent"), pass_stands: { answer: "no" } }],
  ["CI has not ended", { ci: ciOf("no_result", "not_completed"), pass_stands: { answer: "no" } }],
  ["nobody recorded a result", { pass_stands: { answer: "no" } }],
  [
    "a pass and a fail count at one commit",
    { ci: PASSED_CI, pass_stands: { answer: "unknown", reason: "pass_and_fail" } },
  ],
  [
    "Dispatch cannot read the repository",
    {
      ci: ciOf("no_result", "no_head"),
      compared_nothing: "repository_unreadable",
      pass_stands: { answer: "unknown" },
    },
  ],
  [
    "a read of the branches failed",
    { compared_nothing: "read_failed", pass_stands: { answer: "unknown", reason: "read_failed" } },
  ],
  ["the place of a recorded pass is not known", { pass_stands: { answer: "unknown" } }],
])("the page sends no extra read for a check where %s", async (_name, partial) => {
  expect(await readsOver6Minutes(partial)).toEqual([0]);
});
