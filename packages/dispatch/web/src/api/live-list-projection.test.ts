// The projection's state table: what a list view's frame does to the read it replaces. Each row
// holds a test kind's view on the client's one socket, as a page's holder does, and reads the read
// it is projected into, as a page's reader does.
import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import type { CredentialRequestsLiveBody } from "@legion/contracts";
import { until } from "@legion/test-fixtures/wait";
import { hashKey, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import credentialRequestsDelta from "../../../../contracts/fixtures/live/credential_requests_delta.json";
import credentialRequestsSnapshot from "../../../../contracts/fixtures/live/credential_requests_snapshot.json";
import { appQueryClient, inABrowser } from "../__tests__/app-query-client";
import {
  credentialTestList,
  errorFrame,
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
  listDeltaFrame,
} from "../__tests__/live-socket-harness";
import { applyDelta } from "../features/delivery/lib/applyDelta";
import {
  type LiveList,
  listViewQuery,
  liveAnswered,
  projectedReadQuery,
  refusedAnswer,
  useLiveAnswered,
  useLiveHoldAnswered,
} from "./live-list-projection";
import { liveSocketFor } from "./live-socket";
import { DispatchQueryClient, holdBackReads } from "./query-client";
import type { CredentialPendingResponse, DeliveryLiveDelta, DeliveryLiveSnapshot } from "./types";

/** Dispatch's own frames of a credential view (`packages/contracts/fixtures/live`): three requests,
 *  then a delta that adds two, moves one to expired and drops the third. */
const snapshotFrame = credentialRequestsSnapshot as unknown as DeliveryLiveSnapshot;
const deltaFrame = credentialRequestsDelta as unknown as DeliveryLiveDelta;
const snapshotBody = snapshotFrame.body as CredentialRequestsLiveBody;
const afterBody = applyDelta(snapshotBody, deltaFrame);

/** The read the test kind's view is projected into (`credentialTestList`). */
type CredentialRead = CredentialPendingResponse | null;

let sockets: FakeLiveSockets;
let client: DispatchQueryClient;
const stops: (() => void)[] = [];

beforeEach(() => {
  sockets = installFakeLiveSockets({ answerCredentialRequests: false });
  client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
});

afterEach(() => {
  for (const stop of stops.splice(0)) stop();
  liveSocketFor(client).close();
  client.clear();
  sockets.restore();
});

/** Lets the socket's frames, the landings they start and the reads' promises run. */
async function settle() {
  for (let i = 0; i < 10; i += 1) await Promise.resolve();
}

/** The page holding `list`'s view and reading the read it is projected into: the socket opened for
 *  it, the view's subscription on it, and `letGo` to drop the view. */
async function held(list: LiveList<"pending", CredentialRead>): Promise<{
  socket: FakeLiveSocket;
  sub: string;
  read: QueryObserver<CredentialRead>;
  letGo: () => void;
}> {
  const view = new QueryObserver(client, listViewQuery(list));
  const read = new QueryObserver(client, projectedReadQuery(list));
  const letGo = view.subscribe(() => {});
  stops.push(
    letGo,
    read.subscribe(() => {})
  );
  await settle();
  const socket = sockets.latest();
  socket.open();
  return { socket, sub: socket.subscribed("credential_requests").sub, read, letGo };
}

test("a frame counts as a read of the projected key", async () => {
  const { list } = credentialTestList();
  const readHash = hashKey(list.readQuery.queryKey);
  // What the Inbox counts as Dispatch's answers (`useInboxReads`): each success of a fetch, and no
  // write of the data by hand.
  let answers = 0;
  const attempts: string[] = [];
  stops.push(
    client.getQueryCache().subscribe((event) => {
      if (event.type !== "updated" || event.query.queryHash !== readHash) return;
      if (event.action.type === "success" && event.action.manual !== true) answers += 1;
    }),
    client.onAttempt((queryHash) => {
      if (queryHash === readHash) attempts.push(queryHash);
    })
  );
  const { socket, sub } = await held(list);

  socket.receive({ ...snapshotFrame, sub });
  await settle();
  expect(client.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
    pending: snapshotBody.pending,
  });
  expect(answers, "answers after the snapshot").toBe(1);

  socket.receive({ ...deltaFrame, sub });
  await settle();
  expect(client.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
    pending: afterBody.pending,
  });
  expect(answers, "answers after the delta").toBe(2);
  // Each was a read of the key as its request starts, which `keepAnswer` stamps.
  expect(attempts).toHaveLength(2);
});

test("a projection waits for a read hold and lands at its end", async () => {
  const { list } = credentialTestList();
  const { socket, sub } = await held(list);
  socket.receive({ ...snapshotFrame, sub });
  await settle();
  const before = client.getQueryData<CredentialRead>(list.readQuery.queryKey);

  const release = holdBackReads(client, { keys: [list.readQuery.queryKey] });
  socket.receive({ ...deltaFrame, sub });
  await settle();
  // The view's body moved, and the read it projects did not while the write's hold stands.
  expect(client.getQueryData<CredentialRequestsLiveBody>(list.bodyQuery.queryKey)).toEqual(
    afterBody
  );
  expect(client.getQueryData<CredentialRead>(list.readQuery.queryKey)).toBe(before);

  release();
  await settle();
  expect(client.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
    pending: afterBody.pending,
  });
});

test("a local patch stays until the frame that carries its row", async () => {
  const { list } = credentialTestList();
  const { socket, sub } = await held(list);
  socket.receive({ ...snapshotFrame, sub });
  await settle();
  const [first, second] = snapshotBody.pending ?? [];
  if (first === undefined || second === undefined) throw new Error("the fixture holds 3 requests");
  const patched = new Set([first.record_id, second.record_id]);
  const patch = (row: NonNullable<CredentialRequestsLiveBody["pending"]>[number]) =>
    patched.has(row.record_id) ? { ...row, reason: "held here" } : row;

  // A writer patches two rows of the read, as a Dismiss or a snooze patches its own.
  client.setQueryData<CredentialPendingResponse | null>(list.readQuery.queryKey, (read) =>
    read === undefined || read === null ? read : { pending: (read.pending ?? []).map(patch) }
  );

  // The delta carries the second row (now expired) and not the first: the first keeps its patch,
  // the second is the frame's.
  socket.receive({ ...deltaFrame, sub });
  await settle();
  expect(client.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
    pending: (afterBody.pending ?? []).map((row) =>
      row.record_id === first.record_id ? patch(row) : row
    ),
  });

  // A frame that carries the first row replaces its patch too.
  socket.receive(listDeltaFrame(sub, "3", "pending", { upsert: [first] }));
  await settle();
  expect(client.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
    pending: afterBody.pending,
  });
});

test("a rollback while a frame carrying its row is held behind the write's read hold shows that frame's row once the hold ends", async () => {
  const { list } = credentialTestList();
  const { socket, sub } = await held(list);
  socket.receive({ ...snapshotFrame, sub });
  await settle();
  const before = client.getQueryData<CredentialRead>(list.readQuery.queryKey);
  const [first] = before?.pending ?? [];
  if (first === undefined) throw new Error("the fixture holds 3 requests");

  // A write takes the row out optimistically and holds the read while it is out.
  const release = holdBackReads(client, { keys: [list.readQuery.queryKey] });
  client.setQueryData<CredentialRead>(list.readQuery.queryKey, (read) =>
    read === undefined || read === null
      ? read
      : { pending: (read.pending ?? []).filter((row) => row.record_id !== first.record_id) }
  );
  // Dispatch's frame that carries the row anew comes while the hold stands, and waits.
  const newer = { ...first, reason: "asked again" };
  socket.receive(listDeltaFrame(sub, "2", "pending", { upsert: [newer] }));
  await settle();
  // Dispatch refuses the write: its rollback puts back the rows as the read held them.
  client.setQueryData<CredentialRead>(list.readQuery.queryKey, before);
  release(1);
  await settle();

  expect(
    client
      .getQueryData<CredentialRead>(list.readQuery.queryKey)
      ?.pending?.find((row) => row.record_id === first.record_id)
  ).toEqual(newer);
});

test("a frame carrying a row a held write patched, landed once Dispatch takes the write, keeps the patch until the next frame that carries the row", async () => {
  const { list } = credentialTestList();
  const { socket, sub } = await held(list);
  socket.receive({ ...snapshotFrame, sub });
  await settle();
  const [first] = client.getQueryData<CredentialRead>(list.readQuery.queryKey)?.pending ?? [];
  if (first === undefined) throw new Error("the fixture holds 3 requests");
  const without = (read: CredentialRead | undefined) =>
    read === undefined || read === null
      ? read
      : { pending: (read.pending ?? []).filter((row) => row.record_id !== first.record_id) };

  // A write takes the row out optimistically and holds the read while it is out.
  const release = holdBackReads(client, { keys: [list.readQuery.queryKey] });
  client.setQueryData<CredentialRead>(list.readQuery.queryKey, without);
  // A frame Dispatch composed before it took the write carries the row, and waits.
  socket.receive(listDeltaFrame(sub, "2", "pending", { upsert: [{ ...first, reason: "again" }] }));
  await settle();
  // Dispatch takes the write: the held frame lands, and the row stays out, as the write left it.
  release();
  await settle();
  expect(
    client
      .getQueryData<CredentialRead>(list.readQuery.queryKey)
      ?.pending?.some((row) => row.record_id === first.record_id)
  ).toBe(false);

  // The frame Dispatch sends for the write carries the row as it holds it now.
  socket.receive(listDeltaFrame(sub, "3", "pending", { remove: [first.record_id] }));
  await settle();
  expect(client.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual(
    without({ pending: snapshotBody.pending })
  );
});

test("the projected read's queryFn sends no request", async () => {
  const fetches = spyOn(globalThis, "fetch");
  const { list, routeReads } = credentialTestList();
  try {
    const { socket, sub, read } = await held(list);
    socket.receive({ ...snapshotFrame, sub });
    await settle();

    // Every way a page asks a read again answers from the view's body.
    await read.refetch();
    await client.invalidateQueries({ queryKey: list.readQuery.queryKey });
    await client.refetchQueries({ queryKey: list.readQuery.queryKey });
    const second = new QueryObserver(client, projectedReadQuery(list));
    stops.push(second.subscribe(() => {}));
    await settle();

    expect(client.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
      pending: snapshotBody.pending,
    });
    expect(fetches).not.toHaveBeenCalled();
    expect(routeReads(), "reads of the route the view replaces").toBe(0);
    // Nor was the view subscribed again: one subscription answers every read.
    expect(socket.subscribes()).toHaveLength(1);
  } finally {
    fetches.mockRestore();
  }
});

// A view that has answered and that Dispatch, which serves it, then refuses for another reason
// reads its route once, as an older build's refusal does. Nothing keeps those rows current until
// the view's next frame, so the read then fails with that refusal, keeping the route's rows,
// rather than standing as the view's current answer.
test("a refusal of a view that has answered reads its route once and fails its read, keeping those rows, until the view's next frame", async () => {
  const route = { pending: afterBody.pending };
  const { list, routeReads } = credentialTestList(route);
  const { socket, sub, read } = await held(list);
  socket.receive({ ...snapshotFrame, sub });
  await settle();
  expect(read.getCurrentResult().status).toBe("success");

  socket.receive(errorFrame(sub, "INTERNAL_ERROR", "the viewer was not resolved"));
  await until("the refused view's read fails after the route's answer", () => {
    const { fetchStatus, status } = read.getCurrentResult();
    return routeReads() === 1 && status === "error" && fetchStatus === "idle";
  });
  const failed = read.getCurrentResult();
  expect(failed.error).toMatchObject({ code: "INTERNAL_ERROR" });
  expect(failed.data, "the route's rows").toEqual(route);
  expect(routeReads(), "reads of the route the view replaces").toBe(1);

  // The view's next frame.
  socket.receive({ ...snapshotFrame, sub });
  await settle();
  const answered = read.getCurrentResult();
  expect(answered.status).toBe("success");
  expect(answered.data).toEqual({ pending: snapshotBody.pending });
  expect(routeReads()).toBe(1);
});

// A caller outside React that reads a refused view's read once (`refusedAnswer`, a press) takes the
// route's rows only once the refusal's one route read has brought them: not the rows the view's
// last answer left while that read is out, and nothing once the view's next frame ends the refusal.
test("a refused view's read gives a caller that reads it once the route's rows only from the landing of its one route read to the view's next frame", async () => {
  const route = Promise.withResolvers<CredentialRead>();
  const list: LiveList<"pending", CredentialRead> = {
    ...credentialTestList().list,
    fallback: () => route.promise,
  };
  const { socket, sub, read } = await held(list);
  socket.receive({ ...snapshotFrame, sub });
  await settle();
  expect(read.getCurrentResult().status).toBe("success");
  expect(refusedAnswer(client, list), "the view's answer").toBeUndefined();

  socket.receive(errorFrame(sub, "INTERNAL_ERROR", "the viewer was not resolved"));
  await settle();
  expect(client.getQueryState(list.readQuery.queryKey)).toMatchObject({
    data: { pending: snapshotBody.pending },
    fetchStatus: "fetching",
    status: "error",
  });
  expect(refusedAnswer(client, list), "while the route read is out").toBeUndefined();

  route.resolve({ pending: afterBody.pending });
  await until(
    "the refused view's read fails after the route's answer",
    () => read.getCurrentResult().fetchStatus === "idle"
  );
  expect(refusedAnswer(client, list), "once the route read lands").toEqual({
    pending: afterBody.pending,
  });

  socket.receive({ ...snapshotFrame, sub });
  await settle();
  expect(read.getCurrentResult().status).toBe("success");
  expect(refusedAnswer(client, list), "after the view's next frame").toBeUndefined();
});

// A view let go and held again while the route read of its refusal is out, and refused again, is
// a new hold. The rows that earlier read brings answer no refusal of it; the new hold makes a
// route read of its own once that read settles, with nobody asking, and its rows answer the hold.
test("a view held and refused again while its refusal's route read is out answers with a route read of its own, never the earlier one's rows", async () => {
  const earlier = Promise.withResolvers<CredentialRead>();
  const later = Promise.withResolvers<CredentialRead>();
  let routeReads = 0;
  const list: LiveList<"pending", CredentialRead> = {
    ...credentialTestList().list,
    fallback: () => {
      routeReads += 1;
      return routeReads === 1 ? earlier.promise : later.promise;
    },
  };
  const unknownView = "view kind credential_requests is unknown";
  const { socket, sub, read, letGo } = await held(list);
  socket.receive(errorFrame(sub, "INVALID_FRAME", unknownView));
  await until("the refusal's route read goes out", () => routeReads === 1);

  letGo();
  await until(
    "the let-go view's body leaves the cache",
    () => client.getQueryState(list.bodyQuery.queryKey) === undefined
  );
  stops.push(new QueryObserver(client, listViewQuery(list)).subscribe(() => {}));
  await settle();
  // The page closed the socket once it held no view, so the hold goes out on a new one.
  const reheld = sockets.latest();
  expect(reheld, "the socket the hold opened").not.toBe(socket);
  reheld.open();
  await until("the view is held again", () => reheld.subscribes().length > 0);
  const again = reheld.subscribed("credential_requests").sub;
  reheld.receive(errorFrame(again, "INVALID_FRAME", unknownView));
  await settle();

  earlier.resolve({ pending: snapshotBody.pending });
  await until(
    "the earlier route read settles",
    () => routeReads === 2 || read.getCurrentResult().fetchStatus === "idle"
  );
  expect(client.getQueryData(list.readQuery.queryKey), "the earlier hold's rows").toBeUndefined();
  expect(refusedAnswer(client, list), "between the two route reads").toBeUndefined();
  expect(liveAnswered(client, list.readQuery.queryKey), "between the two route reads").toBe(false);
  expect(routeReads, "route reads once the earlier one settles").toBe(2);

  later.resolve({ pending: afterBody.pending });
  await until(
    "the new hold's route read lands",
    () => read.getCurrentResult().fetchStatus === "idle"
  );
  expect(liveAnswered(client, list.readQuery.queryKey), "the new hold").toBe(true);
  expect(client.getQueryState(list.readQuery.queryKey)).toMatchObject({
    data: { pending: afterBody.pending },
    error: { code: "INVALID_FRAME" },
    status: "error",
  });
  expect(refusedAnswer(client, list)).toEqual({ pending: afterBody.pending });
  expect(routeReads).toBe(2);
});

// A refusal of a view that has answered takes its last answer from the view as held now until the
// route read in its place lands (`useLiveAnswered`), but not the hold's answer
// (`useLiveHoldAnswered`): the read fails with the refusal, keeping the rows that answer brought,
// and a reader keeps drawing them, one drawn after the refusal too. Once the view is let go, the
// rows it left in its read are no answer of any hold.
test("a hold its view answered stays answered through a refusal, for a reader drawn after it too, until the view is let go", async () => {
  const route = Promise.withResolvers<CredentialRead>();
  const list: LiveList<"pending", CredentialRead> = {
    ...credentialTestList().list,
    fallback: () => route.promise,
  };
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  // Each reader this row draws, unmounted as the row ends.
  const drawn: { unmount(): void }[] = [];
  /** Draws a reader of the read's two answers, and gives what it reads as it is drawn again. */
  const reader = () => {
    const hook = renderHook(
      () => ({
        current: useLiveAnswered(list.readQuery.queryKey),
        hold: useLiveHoldAnswered(list.readQuery.queryKey),
      }),
      { wrapper }
    );
    drawn.push(hook);
    return hook.result;
  };
  const { socket, sub, letGo } = await held(list);
  try {
    const first = reader();
    await act(async () => {
      socket.receive({ ...snapshotFrame, sub });
      await settle();
    });
    expect(first.current, "after the snapshot").toEqual({ current: true, hold: true });

    await act(async () => {
      socket.receive(errorFrame(sub, "INVALID_FRAME", "view kind credential_requests is unknown"));
      await settle();
    });
    expect(client.getQueryState(list.readQuery.queryKey)).toMatchObject({
      data: { pending: snapshotBody.pending },
      fetchStatus: "fetching",
      status: "error",
    });
    expect(first.current, "while the route read is out").toEqual({ current: false, hold: true });
    const late = reader();
    expect(late.current, "drawn while the route read is out").toEqual({
      current: false,
      hold: true,
    });

    await act(async () => {
      route.resolve({ pending: afterBody.pending });
      await settle();
    });
    expect(first.current, "once the route read lands").toEqual({ current: true, hold: true });

    await act(async () => {
      letGo();
      await until(
        "the let-go view's body leaves the cache",
        () => client.getQueryState(list.bodyQuery.queryKey) === undefined
      );
    });
    expect(late.current, "after the view is let go").toEqual({ current: false, hold: false });
  } finally {
    for (const hook of drawn) hook.unmount();
  }
});

// The page's own query defaults ask a failed read again (`APP_QUERY_DEFAULTS`, a 500 among the
// failures they retry). A refused view's read still shows no success from the refusal until the
// view's next frame: it settles at once as the refusal, holding the route's rows, and asks nothing
// again.
test("under the page's query defaults a refused view's read is never a success before its next frame", async () => {
  await inABrowser(async () => {
    const app = appQueryClient();
    const route = { pending: afterBody.pending };
    const { list, routeReads } = credentialTestList(route);
    const read = new QueryObserver(app, projectedReadQuery(list));
    const shown: string[] = [];
    let refused = false;
    const stopView = new QueryObserver(app, listViewQuery(list)).subscribe(() => {});
    const stopRead = read.subscribe((result) => {
      if (refused) shown.push(result.status);
    });
    try {
      await settle();
      const socket = sockets.latest();
      socket.open();
      const { sub } = socket.subscribed("credential_requests");
      socket.receive({ ...snapshotFrame, sub });
      await until("the snapshot lands in the read", () => read.getCurrentResult().isSuccess);

      refused = true;
      socket.receive(errorFrame(sub, "INTERNAL_ERROR", "the viewer was not resolved"));
      await until("the route's rows land in the failed read", () => {
        const { fetchStatus, status } = read.getCurrentResult();
        return routeReads() === 1 && status === "error" && fetchStatus === "idle";
      });
      await settle();
      expect(shown, "the read's states from the refusal on").not.toContain("success");
      expect(read.getCurrentResult()).toMatchObject({
        data: route,
        error: { code: "INTERNAL_ERROR" },
        fetchStatus: "idle",
        status: "error",
      });
      expect(routeReads()).toBe(1);
    } finally {
      stopRead();
      stopView();
      liveSocketFor(app).close();
      app.clear();
    }
  });
});

// A projection lives while the cache holds its read or its view's body. A refusal while no read
// was made leaves the route due for the read's next answer; once the refused view's body leaves
// the cache with its last observer, nothing of it stays, and the next page's read waits for its
// own view's snapshot rather than reading the route the view replaces.
test("a refused view that leaves the cache with no read made leaves no route read due for the next page", async () => {
  const { list, routeReads } = credentialTestList();
  const stopView = new QueryObserver(client, listViewQuery(list)).subscribe(() => {});
  await settle();
  const refusedOn = sockets.latest();
  refusedOn.open();
  const { sub: refused } = refusedOn.subscribed("credential_requests");
  refusedOn.receive(errorFrame(refused, "INVALID_FRAME", "view kind unknown"));
  await settle();
  stopView();
  await until(
    "the refused view's body leaves the cache with its last observer",
    () => client.getQueryState(list.bodyQuery.queryKey) === undefined
  );

  const { socket, sub } = await held(list);
  socket.receive({ ...snapshotFrame, sub });
  await settle();
  expect(client.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
    pending: snapshotBody.pending,
  });
  expect(routeReads(), "reads of the route the view replaces").toBe(0);
});
