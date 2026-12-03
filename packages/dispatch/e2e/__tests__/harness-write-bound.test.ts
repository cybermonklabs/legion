import { expect, spyOn, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";

import { createIssue, getIssue, harnessWriteBound } from "../api";

// The harness holds its own writes, its calls that are not a GET, to `harnessWriteBound` in
// flight at once (e2e/api.ts says why). These rows hold it to that against a stand-in Dispatch of
// each row's own, a `Bun.serve` on a port the kernel picks, which counts the writes it holds:
// arrived and not yet answered. A write is answered before the harness gives its place back, so
// the stand-in never holds more than the harness let through to it.
//
// Nothing waits on the clock. A stand-in lets its writes go at a fact of the run: every write
// the harness has handed to `fetch` has arrived, or the row's own release. It reads the first
// from a spy on the global `fetch`, which e2e/api.ts calls and which the spy calls through to,
// since no server can tell a write still on its way from one that was never sent: a stand-in
// that let its writes go once it held as many as the bound would cap its own count there, and
// hold an unbounded harness to the bound as well. Holding them until nothing is on its way, the
// stand-in holds at once every write the harness sent before any answer came back.
//
// Every call goes `as: "agent"`, which sends the bearer and signs nobody in, so the stand-in
// serves no sign-in. It answers `{}`, which is no route's shape, so a row reads an answer as
// `unknown`. This half loads no preload and registers no DOM, so `fetch` and `Response` are Bun's
// own.

const asAgentTo = (origin: string) => ({ as: "agent" as const, baseUrl: origin });

/** A stand-in Dispatch of the row's own. It answers a GET at once, `{}`, and holds each write
 *  that arrives: until every write this process has handed to `fetch` has arrived, or, under
 *  `heldUntilReleased`, until `release`. A write it lets go is answered as `answer` says from its
 *  place in the order of arrival, the first 0. `stop` stops it and takes the spy off `fetch`. */
function standInDispatch(
  options: { answer?: (arrival: number) => Response; heldUntilReleased?: boolean } = {}
) {
  const answer = options.answer ?? (() => Response.json({}, { status: 201 }));
  const handedToFetch = spyOn(globalThis, "fetch");
  let held = 0;
  let arrived = 0;
  let most = 0;
  let released = false;
  const waiting: (() => void)[] = [];
  const full = Promise.withResolvers<void>();
  const letAllGo = () => {
    for (const go of waiting.splice(0)) go();
  };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    // A held write sends nothing while it waits, which Bun's default 10 s idle timeout would cut.
    idleTimeout: 0,
    port: 0,
    async fetch(request) {
      if (request.method === "GET") return Response.json({});
      const arrival = arrived;
      arrived += 1;
      held += 1;
      most = Math.max(most, held);
      if (held === harnessWriteBound) full.resolve();
      const { promise, resolve } = Promise.withResolvers<void>();
      waiting.push(resolve);
      const sent = handedToFetch.mock.calls.filter(
        ([, init]) => (init?.method ?? "GET") !== "GET"
      ).length;
      if (released || (options.heldUntilReleased !== true && arrived === sent)) letAllGo();
      await promise;
      held -= 1;
      return answer(arrival);
    },
  });
  return {
    arrived: () => arrived,
    /** Resolves once the stand-in holds `harnessWriteBound` writes at once. */
    full: full.promise,
    held: () => held,
    most: () => most,
    origin: server.url.origin,
    release() {
      released = true;
      letAllGo();
    },
    stop() {
      server.stop(true);
      handedToFetch.mockRestore();
    },
  };
}

// Two whole rounds of the bound and three more, so the last writes go out with fewer than the
// bound in flight.
test("writes sent all at once reach the server at most harnessWriteBound at a time, and each is answered", async () => {
  const writes = harnessWriteBound * 2 + 3;
  const dispatch = standInDispatch();
  try {
    const answers = await settled(
      `every one of ${writes} writes sent at once is answered`,
      Promise.all(
        Array.from({ length: writes }, (_, index) =>
          createIssue({ project: "CORE", title: `Write ${index}` }, asAgentTo(dispatch.origin))
        )
      )
    );
    expect(answers as unknown).toEqual(Array.from({ length: writes }, () => ({})));
    expect(dispatch.arrived()).toBe(writes);
    expect(dispatch.most()).toBe(harnessWriteBound);
  } finally {
    dispatch.stop();
  }
});

// The server sheds no GET, so a read holds no place: with every place held by a write the
// stand-in has not answered, a read still goes out and is answered.
test("a GET sent while harnessWriteBound writes are held takes no place and is answered at once", async () => {
  const dispatch = standInDispatch({ heldUntilReleased: true });
  const writes = Array.from({ length: harnessWriteBound }, (_, index) =>
    createIssue({ project: "CORE", title: `Held write ${index}` }, asAgentTo(dispatch.origin))
  );
  try {
    await settled(`the stand-in holds ${harnessWriteBound} writes`, dispatch.full);
    const read = await settled(
      `a GET sent while ${harnessWriteBound} writes are held is answered`,
      getIssue("CORE-1", asAgentTo(dispatch.origin))
    );
    expect(read as unknown).toEqual({});
    expect(dispatch.held()).toBe(harnessWriteBound);
    dispatch.release();
    expect(await settled("every held write is answered", Promise.all(writes))).toHaveLength(
      harnessWriteBound
    );
  } finally {
    dispatch.release();
    await Promise.allSettled(writes);
    dispatch.stop();
  }
});

// A write refused 503 SERVICE_BUSY throws at its caller, and its place goes back all the same: the
// one write past the bound reaches the server only once a refused one has given its place up.
test("a write the server answers 503 SERVICE_BUSY gives its place back", async () => {
  const writes = harnessWriteBound + 1;
  const dispatch = standInDispatch({
    answer: (arrival) =>
      arrival < harnessWriteBound
        ? Response.json(
            {
              code: "SERVICE_BUSY",
              error:
                "the server is serving as many writes at once as its connection pool allows; retry",
            },
            { status: 503 }
          )
        : Response.json({}, { status: 201 }),
  });
  try {
    const outcomes = await settled(
      `every one of ${writes} writes is answered`,
      Promise.allSettled(
        Array.from({ length: writes }, (_, index) =>
          createIssue({ project: "CORE", title: `Busy write ${index}` }, asAgentTo(dispatch.origin))
        )
      )
    );
    const refusals = outcomes
      .slice(0, harnessWriteBound)
      .map((outcome) => (outcome.status === "rejected" ? String(outcome.reason) : outcome.status));
    for (const refusal of refusals) expect(refusal).toContain("failed: 503 ");
    for (const refusal of refusals) expect(refusal).toContain("SERVICE_BUSY");
    expect(outcomes[harnessWriteBound] as unknown).toEqual({ status: "fulfilled", value: {} });
    expect(dispatch.arrived()).toBe(writes);
    expect(dispatch.most()).toBe(harnessWriteBound);
  } finally {
    dispatch.stop();
  }
});
