import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { http } from "msw";

import {
  type FakeLiveSockets,
  installFakeLiveSockets,
} from "../../../__tests__/live-socket-harness";
import { answerRequests } from "../../../__tests__/network";
import { ApiError } from "../../../api/client";
import { eventRefreshTargets } from "../../../api/event-refresh";
import { liveFeedUp, liveSocketFor, onLiveFeedBack } from "../../../api/live-socket";
import { issueTreeKey } from "../../../api/queries";
import { queryRetry } from "../../../api/query-client";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../../api/query-refresh";
import type { DispatchEvent } from "../../../api/types";
import { plainWrite, writesOf } from "../../writes/write-store";
import { INDEX_REFRESH_QUIET_MS, INDEX_REFRESH_SPACING_MS } from "./indexed-refresh";
import { treeAnswer, treeNode } from "./tree-fixtures";
import {
  outlineQuery,
  readNextTreePage,
  subscribeTreeFreshness,
  viewKey,
  viewQuery,
} from "./tree-read";

/**
 * How the tree read asks whether the live feed is up (`liveFeedUp`), which it does on a window
 * focus and as the hold of the issue's writes ends (`subscribeTreeFreshness`): up only while the
 * client's socket is open and Dispatch has started the event feed's subscription on it
 * (`events_start`) since the page last sent it, so that while Dispatch cannot start the feed with
 * the socket still open - its database not answering - the page reads the feed down and
 * refreshes the tree as it would with no feed at all. And how it hears the feed come back after a
 * gap (`onLiveFeedBack`), with whether Dispatch replayed the gap whole: a whole replay reads a
 * refused tree again. Neither opens a socket. Each case drives the page's own live socket over
 * the fake one the test installs, as Dispatch would.
 */

let sockets: FakeLiveSockets;
let client: QueryClient;

beforeEach(() => {
  jest.useFakeTimers();
  sockets = installFakeLiveSockets();
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
});

afterEach(() => {
  client.clear();
  sockets.restore();
  jest.useRealTimers();
});

/** The client's live socket with the event feed subscribed on it, as the shell's event feed holds
 *  it; ends both once `run` is done. */
function withFeed(run: (stop: () => void) => void): void {
  const live = liveSocketFor(client);
  const stop = live.subscribeEvents({
    onEvent: () => undefined,
    onStart: () => undefined,
    since: () => null,
  });
  try {
    run(stop);
  } finally {
    stop();
    live.close();
  }
}

test("the live feed reads down while its socket is not open", () => {
  // Each reconnect waits the middle of its spread.
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  try {
    withFeed(() => {
      expect(liveFeedUp(client), "a socket still connecting").toBe(false);
      sockets.latest().open();
      sockets.latest().drop(1006);
      expect(liveFeedUp(client), "a socket lost").toBe(false);
    });
  } finally {
    random.mockRestore();
  }
});

test("the live feed reads down while Dispatch has ended its subscription on a socket still open", () => {
  // The backoff before the page sends the feed again: 1 s, at the middle of its spread.
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  try {
    withFeed(() => {
      const socket = sockets.latest();
      socket.open();
      const { sub } = socket.subscribed("events");
      socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
      // Dispatch ends the feed after its start, the page sends it again at once, and Dispatch
      // ends that send too with no start: the page waits out a backoff, the socket open.
      socket.receive({ type: "ended", sub, reason: "behind" });
      socket.receive({ type: "ended", sub, reason: "behind" });
      expect(socket.readyState, "the socket stays open").toBe(1);
      expect(liveFeedUp(client), "the feed ended and not sent again").toBe(false);
      jest.advanceTimersByTime(1_000);
      expect(socket.subscribes(), "the feed sent again after the backoff").toHaveLength(3);
      expect(liveFeedUp(client), "the feed sent again, not started yet").toBe(false);
      // Dispatch refusing that send is the same: the page waits out a longer backoff, 2 s.
      socket.receive({ type: "error", sub, code: "STREAM_UNAVAILABLE", message: "no feed" });
      expect(liveFeedUp(client), "the feed refused").toBe(false);
      jest.advanceTimersByTime(2_000);
      expect(socket.subscribes(), "the feed sent again after the refusal").toHaveLength(4);
      expect(liveFeedUp(client), "the feed sent again, still not started").toBe(false);
      socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
      expect(liveFeedUp(client), "the feed Dispatch started again").toBe(true);
    });
  } finally {
    random.mockRestore();
  }
});

// Dispatch can refuse the feed after it started it, the socket staying open: it then holds no
// subscription, and the page sends the feed again only after a backoff. From the refusal until
// Dispatch starts the next send, no event can arrive, so the feed is down.
test("the live feed reads down once Dispatch refuses a subscription it had started", () => {
  // The backoff before the page sends the feed again: 1 s, at the middle of its spread.
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  try {
    withFeed(() => {
      const socket = sockets.latest();
      socket.open();
      const { sub } = socket.subscribed("events");
      socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
      expect(liveFeedUp(client), "the feed Dispatch started").toBe(true);
      socket.receive({ type: "error", sub, code: "STREAM_UNAVAILABLE", message: "no feed" });
      expect(socket.readyState, "the socket stays open").toBe(1);
      expect(socket.subscribes(), "the feed not sent again yet").toHaveLength(1);
      expect(liveFeedUp(client), "the started feed refused, its next send waiting").toBe(false);
    });
  } finally {
    random.mockRestore();
  }
});

test("the live feed reads up once Dispatch has started its subscription on the open socket", () => {
  // The reconnect after a lost socket waits the middle of its first attempt's spread: 1 s.
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  try {
    withFeed(() => {
      const socket = sockets.latest();
      socket.open();
      expect(liveFeedUp(client), "the feed sent on the open socket, not started yet").toBe(false);
      const { sub } = socket.subscribed("events");
      socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
      expect(liveFeedUp(client), "the feed started").toBe(true);
      // An end after a start is sent again at once, which is down until Dispatch starts it.
      socket.receive({ type: "ended", sub, reason: "behind" });
      expect(socket.subscribes(), "the feed sent again at once").toHaveLength(2);
      expect(liveFeedUp(client), "the feed sent again, not started yet").toBe(false);
      socket.receive({ type: "events_start", sub, since: "30", replay_complete: true });
      expect(liveFeedUp(client), "the feed started again").toBe(true);
      // A socket lost after a start: the next one sends the feed again, down until its start.
      socket.drop(1006);
      jest.advanceTimersByTime(1_000);
      const next = sockets.latest();
      expect(next, "the socket opened after the loss").not.toBe(socket);
      next.open();
      expect(liveFeedUp(client), "the feed sent on the next socket, not started yet").toBe(false);
      next.receive({ type: "events_start", sub, since: "30", replay_complete: true });
      expect(liveFeedUp(client), "the feed started on the next socket").toBe(true);
    });
  } finally {
    random.mockRestore();
  }
});

test("asking how the live feed stands opens no socket", () => {
  expect(liveFeedUp(client), "a client with no socket").toBe(false);
  expect(sockets.sockets, "the sockets the page opened").toHaveLength(0);
  // A live socket made for the client, even one with nothing to send, watches its cache.
  expect(client.getQueryCache().hasListeners(), "a live socket made for the client").toBe(false);
  withFeed((stop) => {
    sockets.latest().open();
    stop();
    expect(liveFeedUp(client), "a socket that holds no event feed").toBe(false);
  });
});

test("a listener hears the live feed start again after each gap, with whether Dispatch replayed the gap whole", () => {
  // The reconnect after a lost socket waits the middle of its first attempt's spread: 1 s.
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const heard: boolean[] = [];
  const stopListening = onLiveFeedBack(client, (replayComplete) => {
    heard.push(replayComplete);
  });
  try {
    withFeed(() => {
      const socket = sockets.latest();
      socket.open();
      const { sub } = socket.subscribed("events");
      socket.receive({ type: "events_start", sub, since: "30", replay_complete: true });
      expect(heard, "the subscription's first start, which follows no gap").toEqual([]);
      // Dispatch ends the feed after its start, and starts the send that follows with the gap
      // replayed in part.
      socket.receive({ type: "ended", sub, reason: "behind" });
      socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
      expect(heard, "the start after Dispatch ended the feed").toEqual([false]);
      // The socket is lost, and Dispatch starts the feed on the next one with the gap replayed
      // whole.
      socket.drop(1006);
      jest.advanceTimersByTime(1_000);
      const next = sockets.latest();
      expect(next, "the socket opened after the loss").not.toBe(socket);
      next.open();
      next.receive({ type: "events_start", sub, since: "30", replay_complete: true });
      expect(heard, "the start on the next socket").toEqual([false, true]);
    });
  } finally {
    stopListening();
    random.mockRestore();
  }
});

test("a listener removed hears the live feed come back no more", () => {
  // The reconnect after a lost socket waits the middle of its first attempt's spread: 1 s.
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const heard: boolean[] = [];
  const stopListening = onLiveFeedBack(client, (replayComplete) => {
    heard.push(replayComplete);
  });
  try {
    withFeed(() => {
      const socket = sockets.latest();
      socket.open();
      const { sub } = socket.subscribed("events");
      socket.receive({ type: "events_start", sub, since: "30", replay_complete: true });
      socket.receive({ type: "ended", sub, reason: "behind" });
      socket.receive({ type: "events_start", sub, since: "30", replay_complete: true });
      expect(heard, "the start after Dispatch ended the feed").toEqual([true]);

      stopListening();
      socket.drop(1006);
      jest.advanceTimersByTime(1_000);
      const next = sockets.latest();
      next.open();
      next.receive({ type: "events_start", sub, since: "30", replay_complete: true });
      expect(heard, "no start heard once the listener is removed").toEqual([true]);
    });
  } finally {
    stopListening();
    random.mockRestore();
  }
});

test("listening for the live feed coming back opens no socket", () => {
  const stopListening = onLiveFeedBack(client, () => undefined);
  try {
    expect(sockets.sockets, "the sockets the page opened").toHaveLength(0);
    // A live socket made for the client, even one with nothing to send, watches its cache.
    expect(client.getQueryCache().hasListeners(), "a live socket made for the client").toBe(false);
  } finally {
    stopListening();
  }
});

// A view read at a version asks the route for the view at that version (`?view=<view>&v=<n>`) on
// each page it reads: its first, the next one a press reads, and each one the walk of a read made
// again reads to get as far. It is a read of its own in the cache, under the view's key, beside
// the view's read at no version, which sends no `v` and keeps the view's own key. The route is
// answered where the page's request reaches the network, so each case reads what was sent.
test("a view read at a version sends v with the view, and none without one", async () => {
  const key = "CORE-1";
  const first = treeAnswer([treeNode("c1", "comment", key)], [], { cursor: "page-2" });
  const second = treeAnswer([treeNode("c2", "comment", key)], [], { cursor: null });
  const current = treeAnswer([treeNode("c9", "comment", key)], [], { cursor: null });
  const sent: string[] = [];
  answerRequests(
    http.get("/api/v1/issues/:key/tree", ({ request }) => {
      const asked = new URL(request.url).searchParams;
      sent.push(asked.toString());
      if (!asked.has("v")) return Response.json(current);
      return Response.json(asked.has("cursor") ? second : first);
    })
  );
  const atVersion = viewQuery(key, "spec", 3);
  const atNone = viewQuery(key, "spec");
  expect<unknown>(atVersion.queryKey, "the read at a version").toEqual([
    ...viewKey(key, "spec"),
    { v: 3 },
  ]);
  expect<unknown>(atNone.queryKey, "the read at no version").toEqual(viewKey(key, "spec"));

  await client.fetchQuery(atVersion);
  expect(sent.splice(0), "the first page at the version").toEqual(["view=spec&v=3"]);
  await readNextTreePage(client, key, "spec", 3);
  expect(sent.splice(0), "the next page the press reads").toEqual(["view=spec&v=3&cursor=page-2"]);
  await client.refetchQueries({ exact: true, queryKey: atVersion.queryKey });
  expect(sent.splice(0), "the read made again, as far as the press read").toEqual([
    "view=spec&v=3",
    "view=spec&v=3&cursor=page-2",
  ]);
  await client.fetchQuery(atNone);
  expect(sent.splice(0), "the read at no version").toEqual(["view=spec"]);

  const views = client.getQueryCache().findAll({ queryKey: viewKey(key, "spec") });
  expect(
    views.map((view) => view.queryKey),
    "two reads under the view's key"
  ).toEqual([atVersion.queryKey, atNone.queryKey]);
  expect(
    client.getQueryData(atVersion.queryKey)?.nodes?.map((node) => node.id),
    "the read at the version"
  ).toEqual(["c1", "c2"]);
  expect(
    client.getQueryData(atNone.queryKey)?.nodes?.map((node) => node.id),
    "the read at no version"
  ).toEqual(["c9"]);
});

// A write of the issue holds each of its views from going out to settling, a view read at a
// version among them (`viewQuery`: its key the view's with `{ v }` after it), and the write's
// settle reads what it held. An event of the issue while the write is out asks for the view and
// sends nothing; with no live feed the settle reads the view at its version, once. The settle's
// read is held out until the case has seen it run, then answered.
test("a view read at a version that a write of the issue held is read once as the write settles", async () => {
  const key = "CORE-1";
  const sent: string[] = [];
  // The answer of every read once `holding` is set, held back until the case lets it go.
  const answerHeld = Promise.withResolvers<void>();
  let holding = false;
  answerRequests(
    http.get("/api/v1/issues/:key/tree", async ({ request }) => {
      sent.push(new URL(request.url).searchParams.toString());
      if (holding) await answerHeld.promise;
      return Response.json(treeAnswer([treeNode("c1", "comment", key)], [], { cursor: null }));
    })
  );
  const read = viewQuery(key, "spec", 3);
  await client.fetchQuery(read);
  expect(sent.splice(0), "the view's first read").toEqual(["view=spec&v=3"]);
  const unsubscribe = subscribeTreeFreshness(client, key);
  const unobserve = new QueryObserver(client, read).subscribe(() => undefined);
  const view = client.getQueryCache().find({ exact: true, queryKey: read.queryKey });
  try {
    const answer = Promise.withResolvers<unknown>();
    const write = writesOf(client).run({
      detail: null,
      inline: true,
      issue: key,
      kind: plainWrite,
      label: "A write of the page",
      method: "POST",
      presentation: "indicator",
      write: () => answer.promise,
    });
    // An event of the issue names the tree's key, and with it each view's.
    refreshQueries(client, [{ queryKey: issueTreeKey(key) }]);
    jest.advanceTimersByTime(1_000);
    expect(view?.state.fetchStatus, "a read sent while the write was out").toBe("idle");
    holding = true;
    answer.resolve({ id: "write" });
    await write;
    // The hold ends a microtask after the last write of the issue landed (`settle`).
    await Promise.resolve();
    jest.advanceTimersByTime(1_000);
    expect(view?.state.fetchStatus, "the view not read as the write settled").toBe("fetching");
    answerHeld.resolve();
    await view?.fetch();
    jest.advanceTimersByTime(1_000);
    expect(view?.state.fetchStatus, "the view read again after the settle").toBe("idle");
    expect(sent, "the view not read once as the write settled").toEqual(["view=spec&v=3"]);
  } finally {
    unobserve();
    unsubscribe();
  }
});

/** A refused read as a row reads it: its status and code, or the words of another failure. */
function refusalOf(error: unknown): string {
  return error instanceof ApiError ? `${error.status} ${error.code}` : String(error);
}

/** The nodes the answer of Graph's read of issue `key` holds, in its order, each by the name the
 *  case gave it: its block id, else its own id (`treeAnswer`). */
function nodesOf(key: string): string[] | undefined {
  return client
    .getQueryData(outlineQuery(key, "graph").queryKey)
    ?.nodes?.map((node) => node.block_id ?? node.id);
}

/** Graph's read of issue `key`, answered where the page's request reaches the network as the
 *  server pages the read with no view: the first page holds a comment and the plan task of the
 *  documents' version, and names its next page by a cursor that names that version, as the
 *  server's cursor names the documents its first page opened; the next page holds a second
 *  comment. A cursor of another version than the documents' is refused 409 TREE_CURSOR_STALE.
 *  `sent` lists the cursor of each request, `first` for a first page; `change` changes the
 *  documents now, and `changeAfterFirst` right after each of the next `times` first pages is
 *  answered (one by default); `staleWords` is the refusal's words. */
function versionedTree(key: string): {
  readonly change: () => void;
  readonly changeAfterFirst: (times?: number) => void;
  readonly sent: string[];
  readonly staleWords: string;
} {
  let version = 1;
  // How many of the next first pages the documents change right after.
  let changesAfterFirst = 0;
  const sent: string[] = [];
  const staleWords = `cursor names a read of the tree of ${key} whose documents changed since its first page: read the first page again`;
  answerRequests(
    http.get("/api/v1/issues/:key/tree", ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      sent.push(cursor ?? "first");
      if (cursor === null) {
        const first = treeAnswer(
          [treeNode("c1", "comment", key), treeNode(`t${version}`, "plan_task", key)],
          [],
          { cursor: `v${version}.2` }
        );
        if (changesAfterFirst > 0) {
          changesAfterFirst -= 1;
          version += 1;
        }
        return Response.json(first);
      }
      if (cursor !== `v${version}.2`) {
        return Response.json({ code: "TREE_CURSOR_STALE", error: staleWords }, { status: 409 });
      }
      return Response.json(treeAnswer([treeNode("c2", "comment", key)], [], { cursor: null }));
    })
  );
  return {
    change: () => {
      version += 1;
    },
    changeAfterFirst: (times = 1) => {
      changesAfterFirst = times;
    },
    sent,
    staleWords,
  };
}

// A later page of the read with no view whose cursor names documents that changed since its first
// page is refused 409 TREE_CURSOR_STALE, and the read starts again from its first page, on that
// code and no other. A press whose page is refused so merges no page, and the read is made again
// from its first page; the next press reads the page that answer names. No page of the documents
// before the change is kept, so the answer holds each node once.
test("a press whose page is refused 409 TREE_CURSOR_STALE reads the read again from its first page, and the next press reads the page that answer names", async () => {
  const key = "CORE-1";
  const tree = versionedTree(key);
  const read = outlineQuery(key, "graph");
  await client.fetchQuery(read);
  const unobserve = new QueryObserver(client, read).subscribe(() => undefined);
  try {
    expect({ nodes: nodesOf(key), sent: tree.sent.splice(0) }, "the first page").toEqual({
      nodes: ["c1", "t1"],
      sent: ["first"],
    });

    tree.change();
    const pressed = await readNextTreePage(client, key, "graph").then(
      (brought) => ({ brought }),
      (error: unknown) => ({ refused: refusalOf(error) })
    );
    expect(
      { nodes: nodesOf(key), pressed, sent: tree.sent.splice(0) },
      "the press whose page is stale"
    ).toEqual({ nodes: ["c1", "t2"], pressed: { brought: undefined }, sent: ["v1.2", "first"] });

    await readNextTreePage(client, key, "graph");
    expect({ nodes: nodesOf(key), sent: tree.sent.splice(0) }, "the next press").toEqual({
      nodes: ["c1", "t2", "c2"],
      sent: ["v2.2"],
    });
  } finally {
    unobserve();
  }
});

// A read made again whose documents change between its first page and its next: the next page is
// refused 409 TREE_CURSOR_STALE, and the read reads its first page once more, then the pages after
// it as far as the reader had loaded (`treePagesOf`). The read lands, and no page of the walk
// before the change is kept, so the answer holds each node once.
test("a read made again whose next page is refused 409 TREE_CURSOR_STALE reads its first page once more and as far as the reader had loaded", async () => {
  const key = "CORE-1";
  const tree = versionedTree(key);
  const read = outlineQuery(key, "graph");
  await client.fetchQuery(read);
  const unobserve = new QueryObserver(client, read).subscribe(() => undefined);
  try {
    await readNextTreePage(client, key, "graph");
    expect(
      { nodes: nodesOf(key), sent: tree.sent.splice(0) },
      "the two pages the reader loaded"
    ).toEqual({ nodes: ["c1", "t1", "c2"], sent: ["first", "v1.2"] });

    tree.changeAfterFirst();
    await client.refetchQueries({ exact: true, queryKey: read.queryKey });
    expect(
      {
        nodes: nodesOf(key),
        sent: tree.sent.splice(0),
        status: client.getQueryState(read.queryKey)?.status,
      },
      "the read made again whose next page is stale"
    ).toEqual({
      nodes: ["c1", "t2", "c2"],
      sent: ["first", "v1.2", "first", "v2.2"],
      status: "success",
    });
  } finally {
    unobserve();
  }
});

// One read starts again at most 3 times (`TREE_READ_RESTARTS`): where the documents change under
// each of its walks, its 4th later page refused 409 TREE_CURSOR_STALE refuses the read with the
// server's own error, its code and words as the server gave them, after 4 first pages and no more.
// The read is refused and keeps the answer it held, and the page's Retry, an observer's refetch,
// reads it again from the first page.
test("a read whose later page is refused 409 TREE_CURSOR_STALE 4 times in a row is refused with that error after 4 first pages, and its Retry reads again from the first page", async () => {
  const key = "CORE-1";
  const tree = versionedTree(key);
  const read = outlineQuery(key, "graph");
  await client.fetchQuery(read);
  const observer = new QueryObserver(client, read);
  const unobserve = observer.subscribe(() => undefined);
  try {
    await readNextTreePage(client, key, "graph");
    tree.sent.length = 0;

    tree.changeAfterFirst(4);
    await client.refetchQueries({ exact: true, queryKey: read.queryKey });
    const { error, status } = client.getQueryState(read.queryKey) ?? {};
    expect(
      {
        code: error instanceof ApiError ? error.code : error,
        firstPages: tree.sent.filter((cursor) => cursor === "first").length,
        message: error?.message,
        nodes: nodesOf(key),
        sent: tree.sent.splice(0),
        status,
      },
      "the read whose later page is stale 4 times in a row"
    ).toEqual({
      code: "TREE_CURSOR_STALE",
      firstPages: 4,
      message: tree.staleWords,
      nodes: ["c1", "t1", "c2"],
      sent: ["first", "v1.2", "first", "v2.2", "first", "v3.2", "first", "v4.2"],
      status: "error",
    });

    await observer.refetch();
    expect(
      {
        nodes: nodesOf(key),
        sent: tree.sent.splice(0),
        status: client.getQueryState(read.queryKey)?.status,
      },
      "the Retry"
    ).toEqual({ nodes: ["c1", "t5", "c2"], sent: ["first", "v5.2"], status: "success" });
  } finally {
    unobserve();
  }
});

/** A 3-page versioned tree of issue `key` with a refusal cap: page 1 names `v<version>.2`, page 2
 *  names `v<version>.3`, and page 3 ends the walk. Any cursor of another version is refused
 *  `409 TREE_CURSOR_STALE` up to `cap` times, after which the server answers page 3 so a case
 *  without a bound cannot read without end. */
function threePageVersionedTree(
  key: string,
  cap = 12
): {
  readonly change: () => void;
  readonly changeAfterFirst: (times?: number) => void;
  readonly sent: string[];
  readonly staleWords: string;
} {
  let version = 1;
  let changesAfterFirst = 0;
  let refused = 0;
  const sent: string[] = [];
  const staleWords = `cursor names a read of the tree of ${key} whose documents changed since its first page: read the first page again`;
  answerRequests(
    http.get("/api/v1/issues/:key/tree", ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      sent.push(cursor ?? "first");
      if (cursor === null) {
        const first = treeAnswer(
          [treeNode("c1", "comment", key), treeNode(`t${version}`, "plan_task", key)],
          [],
          { cursor: `v${version}.2` }
        );
        if (changesAfterFirst > 0) {
          changesAfterFirst -= 1;
          version += 1;
        }
        return Response.json(first);
      }
      if (cursor === `v${version}.2`) {
        return Response.json(
          treeAnswer([treeNode("c2", "comment", key)], [], { cursor: `v${version}.3` })
        );
      }
      if (cursor === `v${version}.3`) {
        return Response.json(treeAnswer([treeNode("c3", "comment", key)], [], { cursor: null }));
      }
      refused += 1;
      if (refused > cap) {
        return Response.json(treeAnswer([treeNode("c3", "comment", key)], [], { cursor: null }));
      }
      return Response.json({ code: "TREE_CURSOR_STALE", error: staleWords }, { status: 409 });
    })
  );
  return {
    change: () => {
      version += 1;
    },
    changeAfterFirst: (times = 1) => {
      changesAfterFirst = times;
    },
    sent,
    staleWords,
  };
}

// Decision 619 (4): one read shares its bound of 3 stale restarts across `readTree`'s walk and
// `readNextTreePage`'s stale branch. After 1 restart inside a walk and 2 presses whose later page
// is refused 409 TREE_CURSOR_STALE (3 restarts in all), a 3rd stale press is the 4th refusal in
// that read: it starts no 5th first page, refuses the read with the server's own error, and keeps
// the held answer until Retry reads again from the first page.
test("stale refusals across a walk and later presses share one bound of 3 restarts, and the 4th refuses the read with TREE_CURSOR_STALE until Retry", async () => {
  const key = "CORE-1";
  const tree = threePageVersionedTree(key);
  const read = outlineQuery(key, "graph");
  await client.fetchQuery(read);
  const observer = new QueryObserver(client, read);
  const unobserve = observer.subscribe(() => undefined);
  try {
    await readNextTreePage(client, key, "graph");
    tree.sent.length = 0;

    // 1st stale refusal: inside `readTree`'s walk.
    tree.changeAfterFirst(1);
    await client.refetchQueries({ exact: true, queryKey: read.queryKey });
    expect(
      {
        nodes: nodesOf(key),
        sent: tree.sent.splice(0),
        status: client.getQueryState(read.queryKey)?.status,
      },
      "the walk restart"
    ).toEqual({
      nodes: ["c1", "t2", "c2"],
      sent: ["first", "v1.2", "first", "v2.2"],
      status: "success",
    });

    // 2nd and 3rd stale refusals: presses whose later page is refused stale restart from page 1.
    tree.change();
    const press2 = await readNextTreePage(client, key, "graph");
    expect(
      {
        nodes: nodesOf(key),
        press2,
        sent: tree.sent.splice(0),
        status: client.getQueryState(read.queryKey)?.status,
      },
      "the 2nd stale refusal (press 1)"
    ).toEqual({
      nodes: ["c1", "t3", "c2"],
      press2: undefined,
      sent: ["v2.3", "first", "v3.2"],
      status: "success",
    });

    tree.change();
    const press3 = await readNextTreePage(client, key, "graph");
    expect(
      {
        nodes: nodesOf(key),
        press3,
        sent: tree.sent.splice(0),
        status: client.getQueryState(read.queryKey)?.status,
      },
      "the 3rd stale refusal (press 2)"
    ).toEqual({
      nodes: ["c1", "t4", "c2"],
      press3: undefined,
      sent: ["v3.3", "first", "v4.2"],
      status: "success",
    });

    // 4th stale refusal: refuses the read with the server's own error and sends no 5th first page.
    tree.change();
    const press4 = await readNextTreePage(client, key, "graph").then(
      (brought) => ({ brought }),
      (error: unknown) => ({
        code: error instanceof ApiError ? error.code : error,
        message: error instanceof Error ? error.message : String(error),
      })
    );
    const { error, status } = client.getQueryState(read.queryKey) ?? {};
    expect(
      {
        code: error instanceof ApiError ? error.code : error,
        message: error?.message,
        nodes: nodesOf(key),
        press4,
        sent: tree.sent.splice(0),
        status,
      },
      "the 4th stale refusal"
    ).toEqual({
      code: "TREE_CURSOR_STALE",
      message: tree.staleWords,
      nodes: ["c1", "t4", "c2"],
      press4: { code: "TREE_CURSOR_STALE", message: tree.staleWords },
      sent: ["v4.3"],
      status: "error",
    });

    // Retry clears the count and reads again from the first page; the next press then merges page 3.
    await observer.refetch();
    await readNextTreePage(client, key, "graph");
    expect(
      {
        nodes: nodesOf(key),
        sent: tree.sent.splice(0),
        status: client.getQueryState(read.queryKey)?.status,
      },
      "Retry and the press after it"
    ).toEqual({
      nodes: ["c1", "t5", "c2", "c3"],
      sent: ["first", "v5.2", "v5.3"],
      status: "success",
    });
  } finally {
    unobserve();
  }
});

// A later page that merges moves the read on and clears the stale restart count: 2 stale refusals,
// then a merged page 2, then 2 more stale refusals on page 3 (4 stale refusals spread over two
// reads) do not refuse the read, and the next press merges page 3.
test("a later page that merges clears the stale restart count so 4 stale refusals spread over two reads do not refuse the read", async () => {
  const key = "CORE-1";
  const tree = threePageVersionedTree(key);
  const read = outlineQuery(key, "graph");
  await client.fetchQuery(read);
  const unobserve = new QueryObserver(client, read).subscribe(() => undefined);
  try {
    tree.sent.length = 0;

    // 2 stale refusals on page 2.
    tree.change();
    await readNextTreePage(client, key, "graph");
    tree.change();
    await readNextTreePage(client, key, "graph");

    // Page 2 merges: clears the stale restart count.
    await readNextTreePage(client, key, "graph");
    expect(
      { nodes: nodesOf(key), status: client.getQueryState(read.queryKey)?.status },
      "after page 2 merges"
    ).toEqual({ nodes: ["c1", "t3", "c2"], status: "success" });

    // 2 more stale refusals on page 3 (4th stale refusal overall, 2nd since the merge): not refused.
    tree.change();
    await readNextTreePage(client, key, "graph");
    tree.change();
    const fourthOverall = await readNextTreePage(client, key, "graph").then(
      (brought) => ({ brought }),
      (error: unknown) => ({ refused: refusalOf(error) })
    );
    expect(
      {
        fourthOverall,
        nodes: nodesOf(key),
        status: client.getQueryState(read.queryKey)?.status,
      },
      "the 4th stale refusal spread over two reads"
    ).toEqual({
      fourthOverall: { brought: undefined },
      nodes: ["c1", "t5", "c2"],
      status: "success",
    });

    await readNextTreePage(client, key, "graph");
    expect(
      { nodes: nodesOf(key), status: client.getQueryState(read.queryKey)?.status },
      "the final page merges"
    ).toEqual({ nodes: ["c1", "t5", "c2", "c3"], status: "success" });
  } finally {
    unobserve();
  }
});

// Decision 619 (4) under the page's own retry (`queryRetry`, `main.tsx`'s `retry`): where every
// later page answers 409 TREE_CURSOR_STALE, the 4th refusal refuses the read after 4 first pages,
// and TanStack does not run the read again, since each run would begin a read from the first page
// that clears the count and starts the bound of 3 restarts over, to 12 first pages in all. The
// server refuses at most 12 later pages (`threePageVersionedTree`'s cap), so a read with no bound
// ends.
test("under the page's retry, a read whose later pages keep answering 409 TREE_CURSOR_STALE sends 4 first pages and is refused with that error", async () => {
  // TanStack waits out each retry's delay on the clock: the real one, so a retry at no delay runs.
  jest.useRealTimers();
  const retrying = new QueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  const key = "CORE-1";
  const tree = threePageVersionedTree(key);
  const read = outlineQuery(key, "graph");
  await retrying.fetchQuery(read);
  const unobserve = new QueryObserver(retrying, read).subscribe(() => undefined);
  try {
    await readNextTreePage(retrying, key, "graph");
    tree.sent.length = 0;

    // The documents change right after every first page from here on: every later page is stale.
    tree.changeAfterFirst(Number.POSITIVE_INFINITY);
    await retrying.refetchQueries({ exact: true, queryKey: read.queryKey });
    const { error, status } = retrying.getQueryState(read.queryKey) ?? {};
    expect(
      {
        code: error instanceof ApiError ? error.code : error,
        firstPages: tree.sent.filter((cursor) => cursor === "first").length,
        message: error?.message,
        sent: tree.sent.splice(0),
        status,
      },
      "the read whose later pages keep answering stale"
    ).toEqual({
      code: "TREE_CURSOR_STALE",
      firstPages: 4,
      message: tree.staleWords,
      sent: ["first", "v1.2", "first", "v2.2", "first", "v3.2", "first", "v4.2"],
      status: "error",
    });
  } finally {
    unobserve();
    retrying.clear();
  }
});

// A later page refused on any other code is a refused read, as it was before that restart: another
// 409 (DOC_SCHEMA), a 400 INVALID_QUERY - a malformed cursor, whose words also say to read the
// first page again - and a 500. The press is refused and the answer stays as it was, and a read
// made again whose next page is refused fails and keeps the answer it held. Neither reads the
// first page again. Each refusal reads an issue of its own.
test("a later page refused on another code - another 409, a 400 or a 500 - is a refused read, and no read starts again from its first page", async () => {
  const refusals = [
    { code: "DOC_SCHEMA", status: 409 },
    { code: "INVALID_QUERY", status: 400 },
    { code: "INTERNAL", status: 500 },
  ] as const;
  // The refusal the next later page answers, if any.
  let refusing: (typeof refusals)[number] | undefined;
  const sent: string[] = [];
  answerRequests(
    http.get("/api/v1/issues/:key/tree", ({ params, request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      sent.push(cursor ?? "first");
      const key = String(params.key);
      if (cursor === null) {
        return Response.json(
          treeAnswer([treeNode("c1", "comment", key), treeNode("t1", "plan_task", key)], [], {
            cursor: "p2",
          })
        );
      }
      if (refusing !== undefined) {
        return Response.json(
          { code: refusing.code, error: "the page was refused" },
          { status: refusing.status }
        );
      }
      return Response.json(treeAnswer([treeNode("c2", "comment", key)], [], { cursor: null }));
    })
  );
  const seen: unknown[] = [];
  for (const [index, refusal] of refusals.entries()) {
    const key = `CORE-${index + 1}`;
    const read = outlineQuery(key, "graph");
    refusing = undefined;
    await client.fetchQuery(read);
    const unobserve = new QueryObserver(client, read).subscribe(() => undefined);
    try {
      sent.length = 0;
      refusing = refusal;
      const pressed = await readNextTreePage(client, key, "graph").then(
        (brought) => ({ brought }),
        (error: unknown) => ({ refused: refusalOf(error) })
      );
      const press = { nodes: nodesOf(key), pressed, sent: sent.splice(0) };

      refusing = undefined;
      await readNextTreePage(client, key, "graph");
      sent.length = 0;
      refusing = refusal;
      await client.refetchQueries({ exact: true, queryKey: read.queryKey });
      const { error, status } = client.getQueryState(read.queryKey) ?? {};
      seen.push({
        press,
        readAgain: { failed: refusalOf(error), nodes: nodesOf(key), sent: sent.splice(0), status },
      });
    } finally {
      unobserve();
    }
  }
  expect(seen).toEqual(
    refusals.map(({ code, status }) => ({
      press: {
        nodes: ["c1", "t1"],
        pressed: { refused: `${status} ${code}` },
        sent: ["p2"],
      },
      readAgain: {
        failed: `${status} ${code}`,
        nodes: ["c1", "t1", "c2"],
        sent: ["first", "p2"],
        status: "error",
      },
    }))
  );
});

/** An event of issue CORE-1 of `type`, with the payload its reader reads, as the feed hands it to
 *  the page; the feed's union is wider than these cases need. */
function issueEvent(type: string, payload: Record<string, unknown>): DispatchEvent {
  return {
    actor: { id: "block-index", kind: "system" },
    artifact_id: null,
    created_at: "2026-11-27T12:56:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: false,
    payload,
    project: "CORE",
    seq: 1,
    type,
  } as unknown as DispatchEvent;
}

// While an issue's block index catches up it sends one `artifact.indexed` for each pass, and each
// read the issue's outline again with every page it had loaded. An index read of the issue comes
// 2.5 s after its last pass (`INDEX_REFRESH_QUIET_MS`), but at most 10 s after the first pass of
// the burst, and no sooner than 10 s after the issue's previous index read
// (`INDEX_REFRESH_SPACING_MS`). So a pass after 10 s with no pass and no index read reads the
// outline at 2.5 s; a catch-up of a pass each second for 30 s and then one each 3 s for 30 s, which
// a quiet time alone would read once for each later pass, reads it no two times within 10 s; and
// no pass waits longer than 10 s for its read. An event of another type reads the outline at once,
// as it did. Each event is refreshed as the feed refreshes it (`eventRefreshTargets`,
// `refreshQueries`), and the case notes when each read of the outline begins.
test("the block index's events of one issue read its outline 2.5 s after a lone pass, never twice within 10 s, and no more than 10 s after any pass; another event reads it at once", async () => {
  const key = "CORE-1";
  answerRequests(
    http.get("/api/v1/issues/:key/tree", () =>
      Response.json(treeAnswer([treeNode("c1", "comment", key)], [], { cursor: null }))
    )
  );
  const read = outlineQuery(key, "conversation");
  await client.fetchQuery(read);
  const outline = client.getQueryCache().find({ exact: true, queryKey: read.queryKey });
  // When each read of the outline began, from here on.
  const begun: number[] = [];
  const unwatch = client.getQueryCache().subscribe((change) => {
    if (change.query === outline && change.type === "updated" && change.action.type === "fetch") {
      begun.push(Date.now());
    }
  });
  const unobserve = new QueryObserver(client, read).subscribe(() => undefined);
  const send = (type: string, payload: Record<string, unknown>) =>
    refreshQueries(client, eventRefreshTargets(issueEvent(type, payload), "alice"));
  // Each pass sent: when, and how many reads had begun by then, so its read is the next to begin.
  const passes: { readonly at: number; readonly after: number }[] = [];
  const indexed = () => {
    passes.push({ at: Date.now(), after: begun.length });
    send("artifact.indexed", { artifact_ids: [`artifact-${passes.length}`] });
  };
  // Moves the clock `ms` on and lets a read the outline began then land.
  const step = async (ms: number) => {
    jest.advanceTimersByTime(ms);
    if (outline?.state.fetchStatus === "fetching") await outline.fetch();
  };
  try {
    // Past the scheduler's interval since the load's read.
    await step(MIN_REFETCH_INTERVAL_MS);
    const lone = Date.now();
    indexed();
    await step(INDEX_REFRESH_QUIET_MS - 1);
    expect(begun, "a lone pass read the outline before its quiet time ended").toEqual([]);
    await step(1);
    expect(
      begun.map((at) => at - lone),
      "a lone pass did not read the outline at the end of its quiet time"
    ).toEqual([INDEX_REFRESH_QUIET_MS]);

    await step(INDEX_REFRESH_SPACING_MS);
    for (let second = 0; second <= 30; second += 1) {
      indexed();
      await step(1_000);
    }
    for (let pass = 0; pass < 10; pass += 1) {
      indexed();
      await step(3_000);
    }
    await step(INDEX_REFRESH_SPACING_MS);
    const gaps = begun.slice(1).map((at, index) => at - (begun[index] ?? at));
    expect(
      gaps.filter((gap) => gap < INDEX_REFRESH_SPACING_MS),
      `two index reads came within 10 s; the reads began after ${gaps.join(", ")} ms`
    ).toEqual([]);
    const waits = passes.map(({ at, after }) => (begun[after] ?? Number.POSITIVE_INFINITY) - at);
    expect(Math.max(...waits), "a pass waited longer than 10 s for its read").toBeLessThanOrEqual(
      INDEX_REFRESH_SPACING_MS
    );

    const again = Date.now();
    const reads = begun.length;
    indexed();
    await step(INDEX_REFRESH_QUIET_MS);
    expect(
      begun.slice(reads).map((at) => at - again),
      "a pass after 10 s with no pass and no index read did not read the outline at 2.5 s"
    ).toEqual([INDEX_REFRESH_QUIET_MS]);

    await step(MIN_REFETCH_INTERVAL_MS);
    send("artifact.version", { artifact_id: "artifact-1", number: 2 });
    expect(begun.length, "a document's version did not read the outline at once").toBe(reads + 2);
    await step(0);
  } finally {
    unobserve();
    unwatch();
  }
});
