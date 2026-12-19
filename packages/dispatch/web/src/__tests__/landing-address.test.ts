/**
 * How the address shapes the landing read, and what the landing seeds of the Inbox's views: the
 * Inbox's narrowing and its `column`, the first page of its dismissed view, the origins the
 * viewer names, and a landing cancelled before it answers. The head of `landing.test.ts` says how
 * these rows read a key and what that proves.
 */

import { expect, spyOn, test } from "bun:test";
import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import { CancelledError, InfiniteQueryObserver } from "@tanstack/react-query";

import { api } from "../api/client";
import { dispatchOrigins } from "../api/origins";
import {
  dismissedThreadsQuery,
  landingReadOf,
  myAnswersQuery,
  readLanding,
  whoAmIQuery,
} from "../api/queries";
import type { LandingResponse, MyAnswersResponse, MyRepliesResponse } from "../api/types";
import { referenceRouteFromHref } from "../features/refs/routes";
import { READING_PANE_QUERY } from "../features/shell/useDialog";
import { replyRow } from "../features/threads/replies-fixture";
import { settle } from "./fake-clock";
import {
  dashboardClient,
  issueLanding,
  landing,
  readsBehindTheLanding,
  threads,
} from "./landing-fixtures";

test("an inbox landing under show=done seeds dismissedThreadsQuery as its first page", async () => {
  const nextCursor = "2026-12-03T10:00:00Z,dismissed-1";
  const dismissed: MyRepliesResponse = {
    as_of: "2026-12-03T10:05:00Z",
    limit: 200,
    next_cursor: nextCursor,
    offset: 0,
    rows: [replyRow("dismissed-1")],
    total: 1,
  };
  const secondPage: MyRepliesResponse = {
    as_of: "2026-12-03T10:05:00Z",
    limit: 200,
    offset: 0,
    rows: [replyRow("dismissed-2")],
    total: 1,
  };
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      inbox: { inbox: [], answers: null, dismissed, opened: null, opened_reads: null, threads },
    })
  );
  const reads = readsBehindTheLanding();
  reads.listMyReplies.mockResolvedValue(secondPage);
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/", "?show=done"),
    });

    expect(getLanding).toHaveBeenCalledWith({ page: "inbox", show: "done" }, { signal: undefined });
    const first = await client.fetchInfiniteQuery(dismissedThreadsQuery());
    expect(first).toEqual({ pageParams: [undefined], pages: [dismissed] });
    expect(reads.whatWentOut()).toEqual([]);

    // Requesting the next page ("Show more") reads from the seeded first page's next_cursor.
    const options = dismissedThreadsQuery();
    const observer = new InfiniteQueryObserver(client, options);
    expect(observer.getCurrentResult().hasNextPage).toBe(true);
    const next = await observer.fetchNextPage();
    expect(next.data).toEqual({
      pageParams: [undefined, nextCursor],
      pages: [dismissed, secondPage],
    });
    expect(reads.listMyReplies).toHaveBeenCalledWith({
      cursor: nextCursor,
      kind: INBOX_THREAD_KINDS,
      state: "dismissed",
    });
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }
});

// Done reads two sets (`useInboxThreadRows`): the dismissed threads above and the reader's answers.
// A Done landing carries the answers' first page as `myAnswersQuery` reads it, so Done's list
// draws from the landing with neither read sent; an Inbox landing carries none, and its key stays
// unseeded for Done to read when the reader opens it.
test("an inbox landing under show=done seeds myAnswersQuery as its first page", async () => {
  const answers: MyAnswersResponse = { limit: 50, offset: 0, rows: [], total: 0 };
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      inbox: { inbox: [], answers, dismissed: null, opened: null, opened_reads: null, threads },
    })
  );
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/", "?show=done"),
    });

    expect(await client.fetchInfiniteQuery(myAnswersQuery())).toEqual({
      pageParams: [0],
      pages: [answers],
    });
    expect(reads.whatWentOut()).toEqual([]);
  } finally {
    getLanding.mockRestore();
    reads.restore();
    client.clear();
  }

  const inboxLanding = spyOn(api, "getLanding").mockResolvedValue(
    landing({
      inbox: {
        inbox: [],
        answers: null,
        dismissed: null,
        opened: null,
        opened_reads: null,
        threads,
      },
    })
  );
  const inboxReads = readsBehindTheLanding();
  const inboxClient = dashboardClient();
  try {
    await inboxClient.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/"),
    });
    expect(inboxClient.getQueryData(myAnswersQuery().queryKey)).toBeUndefined();
    expect(inboxReads.whatWentOut()).toEqual([]);
  } finally {
    inboxLanding.mockRestore();
    inboxReads.restore();
    inboxClient.clear();
  }
});

// The Inbox's address narrows what it lists, and the landing names the row its reading column
// opens there: so a landing of the Inbox page carries the address's narrowing, as the page reads
// it, under the landing's own names (`inboxLandingRead`), and another page's search carries none.
test("an inbox landing carries the address's narrowing, and another page's search none", async () => {
  const getLanding = spyOn(api, "getLanding").mockResolvedValue(landing());
  const client = dashboardClient();
  try {
    await readLanding(client, "/", "?sort=urgency&q=Canary+Rollout&item=ask-1");
    expect(getLanding.mock.calls[0]?.[0]).toEqual({
      column: "1",
      item: "ask-1",
      page: "inbox",
      sort: "urgency",
      word: ["canary", "rollout"],
    });
    getLanding.mockClear();
    await readLanding(client, "/agents", "?sort=urgency");
    expect(getLanding.mock.calls[0]?.[0]).toEqual({ page: "shell" });
  } finally {
    getLanding.mockRestore();
    client.clear();
  }
});

test("landingReadOf sends column=1 only on the Inbox when the reading column shows or ?item= is named", () => {
  // Inbox at wide width: column=1 with or without ?item=.
  expect(landingReadOf("/", "", { readingColumn: true })).toEqual({ column: "1", page: "inbox" });
  expect(landingReadOf("/", "?item=ask-1", { readingColumn: true })).toEqual({
    column: "1",
    item: "ask-1",
    page: "inbox",
  });
  // Inbox below reading-column width: column=1 only when ?item= opens a reading view.
  expect(landingReadOf("/", "", { readingColumn: false })).toEqual({ page: "inbox" });
  expect(landingReadOf("/", "?show=done", { readingColumn: false })).toEqual({
    page: "inbox",
    show: "done",
  });
  // The View menu's Dismissed of before is Done: its older address asks for Done too.
  expect(landingReadOf("/", "?show=dismissed", { readingColumn: false })).toEqual({
    page: "inbox",
    show: "done",
  });
  expect(landingReadOf("/", "?item=ask-1", { readingColumn: false })).toEqual({
    column: "1",
    item: "ask-1",
    page: "inbox",
  });
  // Non-Inbox routes request only the shell, even at wide width or with ?item=.
  for (const pathname of [
    "/agents",
    "/settings",
    "/delivery",
    "/machines",
    "/priorities",
    "/people/alice",
  ]) {
    expect(landingReadOf(pathname, "?item=ask-1", { readingColumn: true })).toEqual({
      page: "shell",
    });
  }
  // Non-Inbox landing arms never carry column=1.
  expect(landingReadOf("/issues/CORE-1", "", { readingColumn: true })).toEqual({
    key: "CORE-1",
    page: "issue",
  });
  expect(landingReadOf("/projects/CORE", "", { readingColumn: true })).toEqual({
    page: "board",
    project: "CORE",
  });
  expect(landingReadOf("/projects/CORE/documents/rollout-md", "", { readingColumn: true })).toEqual(
    {
      page: "document",
      project: "CORE",
      slug: "rollout-md",
    }
  );

  // Default readingColumn reads window.matchMedia(READING_PANE_QUERY).matches and guards an absent matchMedia.
  const originalMatchMedia = Object.getOwnPropertyDescriptor(window, "matchMedia");
  const setMatchMedia = (value: unknown) =>
    Object.defineProperty(window, "matchMedia", { configurable: true, value, writable: true });
  try {
    setMatchMedia((query: string) => ({ matches: query === READING_PANE_QUERY }));
    expect(landingReadOf("/")).toEqual({ column: "1", page: "inbox" });
    expect(landingReadOf("/agents")).toEqual({ page: "shell" });

    setMatchMedia(() => ({ matches: false }));
    expect(landingReadOf("/")).toEqual({ page: "inbox" });
    expect(landingReadOf("/", "?item=ask-1")).toEqual({
      column: "1",
      item: "ask-1",
      page: "inbox",
    });

    setMatchMedia(undefined);
    expect(landingReadOf("/")).toEqual({ page: "inbox" });
    expect(landingReadOf("/", "?item=ask-1")).toEqual({
      column: "1",
      item: "ask-1",
      page: "inbox",
    });

    // The window is asked only where its answer decides the landing's `column`: the Inbox's own
    // address with no `?item=`.
    let asked = 0;
    setMatchMedia(() => {
      asked += 1;
      return { matches: true };
    });
    landingReadOf("/agents");
    landingReadOf("/issues/CORE-1");
    landingReadOf("/", "?item=ask-1");
    expect(asked).toBe(0);
    landingReadOf("/");
    expect(asked).toBe(1);
  } finally {
    if (originalMatchMedia !== undefined) {
      Object.defineProperty(window, "matchMedia", originalMatchMedia);
    } else {
      Reflect.deleteProperty(window, "matchMedia");
    }
  }
});

// A deployment that serves addresses beside its canonical one names them all in the landing's
// viewer, as `GET /auth/whoami` names them, and a cold page reads no whoami: so the landing's list
// is the one the page reads every dashboard URL against (`api/origins.ts`), and a link at the
// canonical or a former address is a reference on a page served at another. A landing that names
// none leaves the page's own origin alone, as a whoami answer that names none does.
test("the origins the landing's viewer names are the ones the page reads a dashboard link against", async () => {
  const canonical = "https://a.example.test";
  const served = "https://b.example.test";
  const former = "https://old.example.test";
  const named = [canonical, served, former];
  const answer = landing();
  const getLanding = spyOn(api, "getLanding").mockResolvedValue({
    ...answer,
    viewer: { ...answer.viewer, origins: named },
  });
  const whoAmI = spyOn(api, "whoAmI");
  const reads = readsBehindTheLanding();
  const client = dashboardClient();
  try {
    const viewer = await client.fetchQuery({
      ...whoAmIQuery(),
      queryFn: ({ client: on }) => readLanding(on, "/"),
    });

    expect(viewer).toEqual({ event_head: "41", kind: "user", login: "alice", origins: named });
    expect(dispatchOrigins()).toEqual([window.location.origin, ...named]);
    for (const origin of [canonical, former]) {
      expect(referenceRouteFromHref(`${origin}/issues/CORE-1`)).toEqual({
        key: "CORE-1",
        kind: "issue",
      });
    }
    expect(whoAmI).not.toHaveBeenCalled();

    getLanding.mockResolvedValue(answer);
    await readLanding(client, "/");

    expect(dispatchOrigins()).toEqual([window.location.origin]);
    expect(referenceRouteFromHref(`${canonical}/issues/CORE-1`)).toBeUndefined();
  } finally {
    getLanding.mockRestore();
    whoAmI.mockRestore();
    reads.restore();
    client.clear();
  }
});

// A tab asks who is signed in again when another tab signs in or out (`askSignInAgain`,
// `api/query-client.ts`), cancelling the check still out first, which on a cold page is the
// landing. That landing's answer may be the signed-out person's, or older than the head the check
// after it gives the feed, so it seeds nothing however it ends, and no whoami stands in for it.
test("a landing cancelled before it answers seeds nothing and reads no whoami in its place", async () => {
  const former = "https://old.example.test";
  const answer = issueLanding();
  // The two ways the request ends once the cancel aborts its signal: with the abort, as a
  // browser's fetch ends, or with the answer all the same, which the server had already sent.
  for (const ending of ["aborted", "answered"] as const) {
    const landed = Promise.withResolvers<LandingResponse>();
    const getLanding = spyOn(api, "getLanding").mockImplementation((_read, init) => {
      const signal = init?.signal;
      if (ending === "aborted") {
        signal?.addEventListener("abort", () => landed.reject(signal.reason), { once: true });
      }
      return landed.promise;
    });
    const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "42",
      kind: "user",
      login: "bob",
    });
    const client = dashboardClient();
    window.history.pushState({}, "", "/issues/CORE-1");
    try {
      // The origins the page held before the landing went out, which a late answer must leave
      // as they were.
      const before = [...dispatchOrigins()];
      const cold = client.fetchQuery(whoAmIQuery()).catch((error: unknown) => error);
      expect(getLanding).toHaveBeenCalledTimes(1);
      await client.cancelQueries({ queryKey: whoAmIQuery().queryKey });
      expect(await cold).toBeInstanceOf(CancelledError);

      landed.resolve({ ...answer, viewer: { ...answer.viewer, origins: [former] } });
      await settle();

      // `["whoami"]` is the cache's only key, nothing was written beside it, and the origins are
      // the ones held before.
      const queries = client.getQueryCache().getAll();
      expect(
        {
          keys: queries.map((query) => query.queryKey),
          origins: [...dispatchOrigins()],
          whoAmI: whoAmI.mock.calls.length,
        },
        `the landing ${ending}`
      ).toEqual({ keys: [["whoami"]], origins: before, whoAmI: 0 });
    } finally {
      window.history.pushState({}, "", "/");
      getLanding.mockRestore();
      whoAmI.mockRestore();
      client.clear();
    }
  }
});
