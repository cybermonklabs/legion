import { expect, spyOn, test } from "bun:test";
import type { CheckBlock, IssueCheckResults } from "@legion/contracts";
import { QueryObserver, type QueryObserverOptions } from "@tanstack/react-query";
import { appQueryClient, inABrowser } from "../__tests__/app-query-client";
import { onFakeClock, settle, tick } from "../__tests__/fake-clock";
import { restorePageVisibility, setPageHidden } from "../__tests__/page-visibility";
import { check } from "../features/issue-page/verification-filter/verification-fixtures";
import { EVENT_FRESH } from "../features/refs/reference-queries";
import { api } from "./client";
import { checkHistoryQuery, issueResultsQuery, standingResultsQuery } from "./queries";
import type { DispatchQueryClient } from "./query-client";
import { limitBackgroundReads } from "./read-purpose";

const KEY = "CORE-3";
const MINUTE_MS = 60_000;

type CI = NonNullable<CheckBlock["ci"]>;

function ciOf(state: CI["state"], kind: string): CI {
  return { case: kind, detail: "", line: "", run: "browser-tests", state };
}

const UNREAD_CI = ciOf("unread", "read_failed");
const PASSED_CI = ciOf("pass", "success");
const UNREAD = check({
  block_id: "c-ci",
  ci: UNREAD_CI,
  ci_unread: true,
  pass_stands: { answer: "unknown", reason: "read_failed" },
});
const PASSED = check({ block_id: "c-ci", ci: PASSED_CI });

/** The query each view sends on a read that a person asks for. */
const VIEWS = {
  "the issue page's query": { query: issueResultsQuery(KEY), read: undefined },
  "the Dashboard's query": {
    query: standingResultsQuery(KEY, false),
    read: { comparisons: "none", results: "standing" },
  },
  "the Verification view's query": {
    query: standingResultsQuery(KEY, true),
    read: { results: "standing" },
  },
  "the opened list of earlier results": {
    query: checkHistoryQuery(KEY, "c-ci"),
    read: { check: "c-ci" },
  },
};

type View = (typeof VIEWS)[keyof typeof VIEWS];

interface MarkRig {
  answer: () => Promise<readonly CheckBlock[]>;
  readonly client: DispatchQueryClient;
  /** When each read went out, in whole seconds from the start. */
  readonly readAt: number[];
  /** The query that each read carried, as the view passed it to the client. */
  readonly reads: (object | undefined)[];
  /** Opens the view on the rig's client, or on another client. */
  readonly open: (options?: object, client?: DispatchQueryClient) => Promise<QueryObserver>;
  /** A client of its own, as a new tab or a reloaded page has. */
  readonly newClient: () => DispatchQueryClient;
}

function withMarks(view: View, body: (rig: MarkRig) => Promise<void>): Promise<void> {
  return inABrowser(() =>
    onFakeClock(async () => {
      const start = Date.now();
      const client = appQueryClient();
      const clients = [client];
      const observers: QueryObserver[] = [];
      const rig: MarkRig = {
        answer: async () => [UNREAD],
        client,
        newClient: () => {
          const another = appQueryClient();
          clients.push(another);
          return another;
        },
        open: async (options = {}, on = client) => {
          const observer = new QueryObserver(on, {
            ...view.query,
            ...EVENT_FRESH,
            ...options,
          } as QueryObserverOptions);
          observer.subscribe(() => {});
          observers.push(observer);
          await settle();
          return observer;
        },
        readAt: [],
        reads: [],
      };
      const results = spyOn(api, "getIssueResults").mockImplementation(async (issue, read) => {
        rig.readAt.push(Math.round((Date.now() - start) / 1_000));
        rig.reads.push(read === undefined ? undefined : { ...read });
        return {
          checks: [...(await rig.answer())],
          issue,
          verification_artifact_id: "artifact-verification",
        } satisfies IssueCheckResults;
      });
      try {
        await body(rig);
      } finally {
        for (const observer of observers) observer.destroy();
        for (const each of clients) each.clear();
        results.mockRestore();
        restorePageVisibility();
      }
    })
  );
}

function marked(read: object | undefined): object {
  return { ...read, reread: "ci_unread" };
}

const RESULTS_KEY = ["issue", KEY, "results"];

/** One request as the transport (fetch) got it. */
interface Sent {
  /** When it went out, in whole seconds from the start, rounded down. */
  readonly at: number;
  readonly path: string;
  /** Its query string's parameters, undefined where it has none. */
  readonly query: object | undefined;
  /** Its Dispatch-Web-Read header. */
  readonly read: string | null;
}

interface TransportRig {
  readonly client: DispatchQueryClient;
  /** The query that each read carried, as the view passed it to the client. */
  readonly built: () => (object | undefined)[];
  readonly sent: Sent[];
}

/**
 * Opens the view with the client's own request path down to fetch, which answers unread CI, and
 * with a background budget that grants no start: a background read waits to start until a person
 * joins it.
 */
function atTheTransport(view: View, body: (rig: TransportRig) => Promise<void>): Promise<void> {
  return inABrowser(() =>
    onFakeClock(async () => {
      const start = Date.now();
      const client = appQueryClient();
      const sent: Sent[] = [];
      const network = spyOn(globalThis, "fetch").mockImplementation((async (
        path: string,
        init?: RequestInit
      ) => {
        const url = new URL(String(path), "http://dispatch.test");
        const query = Object.fromEntries(url.searchParams);
        sent.push({
          at: Math.floor((Date.now() - start) / 1_000),
          path: url.pathname,
          query: Object.keys(query).length === 0 ? undefined : query,
          read: new Headers(init?.headers).get("Dispatch-Web-Read"),
        });
        return Response.json({
          checks: [UNREAD],
          issue: KEY,
          verification_artifact_id: "artifact-verification",
        } satisfies IssueCheckResults);
      }) as typeof fetch);
      const results = spyOn(api, "getIssueResults");
      limitBackgroundReads({
        claim: (_costs, signal) => {
          const { promise, reject } = Promise.withResolvers<number>();
          signal?.addEventListener("abort", () => reject(signal.reason));
          return promise;
        },
      });
      const observer = new QueryObserver(client, {
        ...view.query,
        ...EVENT_FRESH,
      } as QueryObserverOptions);
      try {
        observer.subscribe(() => {});
        await settle();
        await body({
          built: () =>
            results.mock.calls.map(([, read]) => (read === undefined ? undefined : { ...read })),
          client,
          sent,
        });
      } finally {
        observer.destroy();
        client.clear();
        limitBackgroundReads(undefined);
        results.mockRestore();
        network.mockRestore();
        restorePageVisibility();
      }
    })
  );
}

const RESULTS_PATH = `/api/v1/issues/${KEY}/results`;

for (const [name, view] of Object.entries(VIEWS)) {
  test(`${name}: a fetch the ci_unread timer starts sends reread=ci_unread`, () =>
    withMarks(view, async ({ open, readAt, reads }) => {
      await open();
      await tick(4 * MINUTE_MS);
      expect(readAt).toEqual([0, 30, 90, 210]);
      expect(reads).toEqual([view.read, marked(view.read), marked(view.read), marked(view.read)]);
    }));

  test(`${name}: a person's read sends no reread`, () =>
    withMarks(view, async ({ client, open, readAt, reads }) => {
      await open();
      await tick(10_000);
      await client.invalidateQueries({ queryKey: RESULTS_KEY });
      await tick(15_000);
      await client.invalidateQueries({ queryKey: RESULTS_KEY });
      await tick(MINUTE_MS);
      expect(readAt).toEqual([0, 10, 25, 55]);
      expect(reads).toEqual([view.read, view.read, view.read, marked(view.read)]);
    }));

  // The clock passes the timer's due time before the timer runs, as it does when the device sleeps.
  test(`${name}: an overdue timer then a manual invalidation sends no reread`, () =>
    withMarks(view, async ({ client, open, readAt, reads }) => {
      await open();
      await tick(10_000);
      const clock = Date.now.bind(Date);
      const slept = spyOn(Date, "now").mockImplementation(() => clock() + MINUTE_MS);
      try {
        await client.invalidateQueries({ queryKey: RESULTS_KEY });
        await settle();
      } finally {
        slept.mockRestore();
      }
      expect(readAt).toEqual([0, 70]);
      expect(reads).toEqual([view.read, view.read]);
    }));

  test(`${name}: a hidden page past its due time then a manual invalidation sends no reread`, () =>
    withMarks(view, async ({ client, open, readAt, reads }) => {
      await open();
      await tick(1_000);
      setPageHidden(true);
      await tick(MINUTE_MS);
      expect(readAt).toEqual([0]);
      await client.invalidateQueries({ queryKey: RESULTS_KEY });
      await settle();
      expect(readAt).toEqual([0, 61]);
      expect(reads).toEqual([view.read, view.read]);
    }));

  test(`${name}: a removed query's due time does not mark its next query`, () =>
    withMarks(view, async ({ client, open, readAt, reads }) => {
      const first = await open();
      await tick(10_000);
      first.destroy();
      client.removeQueries({ exact: true, queryKey: view.query.queryKey });
      await tick(50_000);
      await open();
      expect(readAt).toEqual([0, 60]);
      expect(reads).toEqual([view.read, view.read]);
    }));

  test(`${name}: a reopened view sends no reread on its first fetch`, () =>
    withMarks(view, async ({ open, readAt, reads }) => {
      const first = await open();
      await tick(10_000);
      first.destroy();
      await tick(50_000);
      await open({ refetchOnMount: "always" });
      expect(readAt).toEqual([0, 60]);
      expect(reads).toEqual([view.read, view.read]);
    }));

  test(`${name}: a hidden tab's timer fetch sends reread=ci_unread when it runs`, () =>
    withMarks(view, async ({ open, readAt, reads }) => {
      await open();
      await tick(1_000);
      setPageHidden(true);
      await tick(20 * MINUTE_MS);
      expect(readAt).toEqual([0]);
      setPageHidden(false);
      await tick(30_000);
      expect(readAt).toHaveLength(2);
      expect(reads).toEqual([view.read, marked(view.read)]);
    }));

  test(`${name}: a new client sends no reread on its first fetch`, () =>
    withMarks(view, async ({ newClient, open, readAt, reads }) => {
      const first = await open();
      await tick(10_000);
      first.destroy();
      await tick(50_000);
      await open({}, newClient());
      expect(readAt).toEqual([0, 60]);
      expect(reads).toEqual([view.read, view.read]);
    }));

  test(`${name}: a read after the CI is read sends no reread`, () =>
    withMarks(view, async (rig) => {
      await rig.open();
      await tick(40_000);
      rig.answer = async () => [PASSED];
      await tick(MINUTE_MS);
      await rig.client.invalidateQueries({ queryKey: RESULTS_KEY });
      await settle();
      expect(rig.readAt).toEqual([0, 30, 90, 100]);
      expect(rig.reads).toEqual([view.read, marked(view.read), marked(view.read), view.read]);
    }));

  // The timer's read is built with the mark and waits to start, since the background budget grants
  // none. A person's invalidation joins it and makes it theirs, so it starts. The request the
  // transport gets then carries no mark, as its interactive header says, and neither does the
  // person's follow-up read.
  test(`${name}: a timer read that a person joins before it starts sends no reread`, () =>
    atTheTransport(view, async ({ built, client, sent }) => {
      await tick(40_000);
      expect(built()).toEqual([view.read, marked(view.read)]);
      expect(sent.map(({ at, path, query }) => ({ at, path, query }))).toEqual([
        { at: 0, path: RESULTS_PATH, query: view.read },
      ]);
      void client.invalidateQueries({ queryKey: RESULTS_KEY });
      await tick(1_000);
      expect(built()).toEqual([view.read, marked(view.read), view.read]);
      expect(sent.slice(1)).toEqual([
        { at: 40, path: RESULTS_PATH, query: view.read, read: "interactive" },
        { at: 40, path: RESULTS_PATH, query: view.read, read: "interactive" },
      ]);
    }));
}
