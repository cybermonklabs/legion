import { expect, jest, test } from "bun:test";
import { MAX_REFERENCE_TARGET_BYTES, sleep } from "@legion/contracts";
import { QueryObserver } from "@tanstack/react-query";
import { IDBFactory } from "fake-indexeddb";
import { http } from "msw";

import { jump, onFakeClock, onRealTurns, settle, tick } from "../../__tests__/fake-clock";
import { answerRequests } from "../../__tests__/network";
import {
  ADMISSION_DATABASE,
  ADMISSION_KEY,
  ADMISSION_STORE,
  type Admission,
  type AdmissionOrigin,
  type AdmissionRecord,
  BackgroundAdmission,
} from "../../api/background-admission";
import { createApiClient, type ReadAdmission } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import { openInteractiveScope, readInBackground, readingAs } from "../../api/read-purpose";
import { knownSessionQuery } from "./known-sessions";

/** Answers `GET /api/v1/agents/known` as Dispatch would for a registry listing `s-listed` alone,
 *  and records each request's query. */
function answerKnownSessions(): URLSearchParams[] {
  const asked: URLSearchParams[] = [];
  answerRequests(
    http.get("/api/v1/agents/known", ({ request }) => {
      const query = new URL(request.url).searchParams;
      asked.push(query);
      return Response.json({
        sessions: query
          .getAll("id")
          .filter((id) => id === "s-listed")
          .map((id) => ({ session_id: id, title: "Planner" })),
      });
    })
  );
  return asked;
}

test("a page's session reads are one request naming each session in an id parameter", async () => {
  const asked = answerKnownSessions();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });

  const [listed, never] = await Promise.all([
    client.fetchQuery(knownSessionQuery("s-listed")),
    client.fetchQuery(knownSessionQuery("s-never")),
  ]);

  expect(asked.map((query) => query.getAll("id"))).toEqual([["s-listed", "s-never"]]);
  expect(asked[0]?.has("session")).toBe(false);
  expect(listed).toEqual({ known: true, title: "Planner" });
  expect(never).toEqual({ known: false, title: undefined });
});

test("an id longer than a reference names is answered unknown and never sent, and its batch still reads", async () => {
  const asked = answerKnownSessions();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const longest = "s".repeat(MAX_REFERENCE_TARGET_BYTES);
  const past = `${longest}s`;

  const [listed, atBound, pastBound] = await Promise.all([
    client.fetchQuery(knownSessionQuery("s-listed")),
    client.fetchQuery(knownSessionQuery(longest)),
    client.fetchQuery(knownSessionQuery(past)),
  ]);

  expect(asked.map((query) => query.getAll("id"))).toEqual([["s-listed", longest]]);
  expect(listed).toEqual({ known: true, title: "Planner" });
  expect(atBound).toEqual({ known: false, title: undefined });
  expect(pastBound).toEqual({ known: false, title: undefined });
});

/** An admission a row lets requests through by hand (`grant`, the oldest first): what the page's
 *  client asks before each attempt of a background read, seen from outside. A request whose signal
 *  aborts leaves it and rejects with the signal's reason, as the page's does. `starts` counts the
 *  starts the client said it handed to transport (`Admission.started`), once each. The fixture of
 *  `api/query-client.test.ts`'s held-admission rows, which a test file cannot import. */
function heldAdmission() {
  const waiting: { readonly admit: (admission: Admission) => void }[] = [];
  let starts = 0;
  const admission: ReadAdmission = {
    admit({ signal }) {
      if (signal?.aborted === true) return Promise.reject(signal.reason);
      const { promise, resolve, reject } = Promise.withResolvers<Admission>();
      const entry = { admit: resolve };
      waiting.push(entry);
      signal?.addEventListener(
        "abort",
        () => {
          const at = waiting.indexOf(entry);
          if (at === -1) return;
          waiting.splice(at, 1);
          reject(signal.reason);
        },
        { once: true }
      );
      return promise;
    },
  };
  return {
    admission,
    grant: () => {
      let handed = false;
      waiting.shift()?.admit({
        started: () => {
          if (!handed) starts += 1;
          handed = true;
        },
      });
    },
    starts: () => starts,
    waiting: () => waiting.length,
  };
}

/**
 * A Dispatch behind the browser's budget of background starts, as the page's client reaches it:
 * every background attempt waits for `admission` to let it start - `held` (`heldAdmission`)
 * unless the row gives its own - and `GET /api/v1/agents/known` is answered as
 * `answerKnownSessions` answers it, at once, or once the row calls `answer` after `hold`. `sent`
 * keeps each request's ids and the read it named; `client` makes a query client reading through
 * it.
 */
function knownSessionServer(admission?: ReadAdmission) {
  const held = heldAdmission();
  const sent: { readonly ids: readonly string[]; readonly read: string | null }[] = [];
  const unanswered: (() => void)[] = [];
  let holding = false;
  const api = createApiClient(
    async (input, init) => {
      const ids = new URL(String(input), location.href).searchParams.getAll("id");
      sent.push({ ids, read: new Headers(init?.headers).get("Dispatch-Web-Read") });
      if (holding) {
        const { promise, resolve } = Promise.withResolvers<void>();
        unanswered.push(resolve);
        await promise;
      }
      return Response.json({
        sessions: ids
          .filter((id) => id === "s-listed")
          .map((id) => ({ session_id: id, title: "Planner" })),
      });
    },
    undefined,
    undefined,
    "initial",
    admission ?? held.admission
  );
  return {
    answer: () => unanswered.shift()?.(),
    client: () => new DispatchQueryClient({ api, defaultOptions: { queries: { retry: false } } }),
    held,
    hold: () => {
      holding = true;
    },
    sent,
  };
}

/** Starts a background read of each of `sessions`, as an event's refresh does. */
function readInTheBackground(client: DispatchQueryClient, ...sessions: string[]): void {
  for (const session of sessions) {
    void readInBackground(client, () => client.prefetchQuery(knownSessionQuery(session)));
  }
}

/** Starts a recovery read of each of `sessions`, as the whole-cache refresh after an incomplete
 *  replay does. */
function readInRecovery(client: DispatchQueryClient, ...sessions: string[]): void {
  for (const session of sessions) {
    void readingAs(client, { origin: "recovery", purpose: "background" }, () =>
      client.prefetchQuery(knownSessionQuery(session))
    );
  }
}

/** Removes the query of `session` from the cache. */
function remove(client: DispatchQueryClient, session: string): void {
  client.removeQueries({ exact: true, queryKey: knownSessionQuery(session).queryKey });
}

/** What the cache holds for each of `sessions`. */
function answers(client: DispatchQueryClient, ...sessions: string[]): unknown[] {
  return sessions.map((session) => client.getQueryData(knownSessionQuery(session).queryKey));
}

/** When a read reaches a background batch in the rows below: before the batch is sent, or while
 *  its request waits for its start. */
const WHENS = ["before the batch is sent", "while it waits for its start"] as const;

// A person's read that meets a background read waiting in the batch - before the batch is sent,
// or while its request waits for its start - promotes the batch's one request, which every read of
// it shares (`ReadOwner.promoted`): it goes at once, names `interactive`, takes no start, and
// answers every id it names.
for (const when of WHENS) {
  test(`a person's read of one session in a background batch sends the batch's one request at once, named interactive (${when})`, async () => {
    await onFakeClock(async () => {
      const server = knownSessionServer();
      const client = server.client();
      try {
        readInTheBackground(client, "s-listed", "s-never");
        if (when === "while it waits for its start") {
          await jump(0);
          expect({ sent: server.sent, waiting: server.held.waiting() }).toEqual({
            sent: [],
            waiting: 1,
          });
        }
        void client.prefetchQuery(knownSessionQuery("s-never"));
        await jump(0);
        expect({
          sent: server.sent,
          starts: server.held.starts(),
          waiting: server.held.waiting(),
        }).toEqual({
          sent: [{ ids: ["s-listed", "s-never"], read: "interactive" }],
          starts: 0,
          waiting: 0,
        });
        await settle();
        expect(answers(client, "s-listed", "s-never")).toEqual([
          { known: true, title: "Planner" },
          { known: false, title: undefined },
        ]);
      } finally {
        client.clear();
      }
    });
  });
}

// A background batch whose every read leaves the cache - each query removed, or every one at a
// sign-out - is called off before it is sent, whether it has yet to ask for its start or waits for
// it (`ReadOwner.released`): it sends nothing, even once a start comes.
for (const when of WHENS) {
  for (const leaving of ["each query removed", "a sign-out"] as const) {
    test(`a background batch whose every read leaves the cache sends nothing, even once a start comes (${leaving}, ${when})`, async () => {
      await onFakeClock(async () => {
        const server = knownSessionServer();
        const client = server.client();
        try {
          readInTheBackground(client, "s-listed", "s-never");
          if (when === "while it waits for its start") {
            await jump(0);
            expect(server.held.waiting()).toBe(1);
          }
          if (leaving === "a sign-out") {
            // As a sign-out does (`app.tsx`): every query but the sign-in check's.
            client.removeQueries({ predicate: (query) => query.queryKey[0] !== "whoami" });
          } else {
            remove(client, "s-listed");
            remove(client, "s-never");
          }
          await jump(0);
          expect(server.held.waiting()).toBe(0);
          server.held.grant();
          await jump(0);
          expect({ sent: server.sent, starts: server.held.starts() }).toEqual({
            sent: [],
            starts: 0,
          });
        } finally {
          client.clear();
        }
      });
    });
  }
}

// A background batch whose every read's fetch TanStack gives up with a cancel - as
// `replaceQueryData` and `askSignInAgain` make one before they read again - is called off, whether
// it has yet to ask for its start or waits for it (`ReadOwner.ended`): it sends nothing, even once
// a start comes.
for (const when of WHENS) {
  test(`a background batch whose every read's fetch TanStack cancels sends nothing, even once a start comes (${when})`, async () => {
    await onFakeClock(async () => {
      const server = knownSessionServer();
      const client = server.client();
      try {
        readInTheBackground(client, "s-listed", "s-never");
        if (when === "while it waits for its start") {
          await jump(0);
          expect(server.held.waiting()).toBe(1);
        }
        // Every read of the batch, as one cancel of the key their queries share.
        void client.cancelQueries({ queryKey: ["known-session"] });
        await jump(0);
        expect(server.held.waiting()).toBe(0);
        server.held.grant();
        await jump(0);
        expect({ sent: server.sent, starts: server.held.starts() }).toEqual({
          sent: [],
          starts: 0,
        });
      } finally {
        client.clear();
      }
    });
  });
}

// One read leaving the cache leaves the batch's request for the reads still held: removed before
// the batch is sent or while it waits for its start, the request still waits for its start, goes
// once in the background, and answers the read that stayed.
for (const when of WHENS) {
  test(`a background batch one of whose reads leaves the cache still goes once, when its start comes, for the read still held (${when})`, async () => {
    await onFakeClock(async () => {
      const server = knownSessionServer();
      const client = server.client();
      try {
        readInTheBackground(client, "s-listed", "s-never");
        if (when === "while it waits for its start") await jump(0);
        remove(client, "s-listed");
        await jump(0);
        expect({ sent: server.sent, waiting: server.held.waiting() }).toEqual({
          sent: [],
          waiting: 1,
        });
        server.held.grant();
        await jump(0);
        expect({ sent: server.sent, starts: server.held.starts() }).toEqual({
          sent: [{ ids: ["s-listed", "s-never"], read: "background" }],
          starts: 1,
        });
        await settle();
        expect(answers(client, "s-never")).toEqual([{ known: false, title: undefined }]);
      } finally {
        client.clear();
      }
    });
  });
}

// A person's read promotes the batch only while its query is held: one removed right after it
// promoted the batch - before the batch is sent, or while the promoted request is still on its way
// from its wait for a start to transport - leaves the batch no exemption, and the request waits
// for its start for the read still held, goes once in the background, and answers it.
for (const when of WHENS) {
  test(`a person's read removed right after it promoted its batch leaves the request waiting for its start for the read still held (${when})`, async () => {
    await onFakeClock(async () => {
      const server = knownSessionServer();
      const client = server.client();
      try {
        readInTheBackground(client, "s-listed", "s-never");
        if (when === "while it waits for its start") await jump(0);
        void client.prefetchQuery(knownSessionQuery("s-listed"));
        remove(client, "s-listed");
        await jump(0);
        expect({ sent: server.sent, waiting: server.held.waiting() }).toEqual({
          sent: [],
          waiting: 1,
        });
        server.held.grant();
        await jump(0);
        expect({ sent: server.sent, starts: server.held.starts() }).toEqual({
          sent: [{ ids: ["s-listed", "s-never"], read: "background" }],
          starts: 1,
        });
        await settle();
        expect(answers(client, "s-never")).toEqual([{ known: false, title: undefined }]);
      } finally {
        client.clear();
      }
    });
  });
}

// A read lends the batch its purpose only while its query is held: a person's read removed before
// the batch is sent no longer takes the batch out of the budget, and the most urgent read still
// held names the request - a background read's waits for its start, and the page's first load's
// goes at once as `initial`.
test("a person's read removed before its batch is sent leaves a batch of background reads waiting for its start", async () => {
  await onFakeClock(async () => {
    const server = knownSessionServer();
    const client = server.client();
    try {
      void client.prefetchQuery(knownSessionQuery("s-listed"));
      readInTheBackground(client, "s-never");
      remove(client, "s-listed");
      await jump(0);
      expect({ sent: server.sent, waiting: server.held.waiting() }).toEqual({
        sent: [],
        waiting: 1,
      });
      server.held.grant();
      await jump(0);
      expect({ sent: server.sent, starts: server.held.starts() }).toEqual({
        sent: [{ ids: ["s-listed", "s-never"], read: "background" }],
        starts: 1,
      });
    } finally {
      client.clear();
    }
  });
});

test("a person's read removed before its batch is sent leaves the page's first load to name the batch, sent at once as initial", async () => {
  await onFakeClock(async () => {
    const server = knownSessionServer();
    const client = server.client();
    try {
      void client.prefetchQuery(knownSessionQuery("s-listed"));
      readInTheBackground(client, "s-never");
      void readingAs(client, { purpose: "initial" }, () =>
        client.prefetchQuery(knownSessionQuery("s-other"))
      );
      remove(client, "s-listed");
      await jump(0);
      expect({
        sent: server.sent,
        starts: server.held.starts(),
        waiting: server.held.waiting(),
      }).toEqual({
        sent: [{ ids: ["s-listed", "s-never", "s-other"], read: "initial" }],
        starts: 0,
        waiting: 0,
      });
    } finally {
      client.clear();
    }
  });
});

// A background read a person's read has met counts as theirs among the reads still held
// (`attemptReadKind`): it outranks the page's first load, so a batch holding both, met before it
// is sent, goes once, at once, and names `interactive`.
test("a batch holding a background read a person's read met and the page's first load goes once at once, named interactive", async () => {
  await onFakeClock(async () => {
    const server = knownSessionServer();
    const client = server.client();
    try {
      readInTheBackground(client, "s-listed");
      void client.prefetchQuery(knownSessionQuery("s-listed"));
      void readingAs(client, { purpose: "initial" }, () =>
        client.prefetchQuery(knownSessionQuery("s-never"))
      );
      await jump(0);
      expect({
        sent: server.sent,
        starts: server.held.starts(),
        waiting: server.held.waiting(),
      }).toEqual({
        sent: [{ ids: ["s-listed", "s-never"], read: "interactive" }],
        starts: 0,
        waiting: 0,
      });
    } finally {
      client.clear();
    }
  });
});

/** Writes the browser's budget of background starts as empty as of now, as a tab that had just
 *  taken its last token would leave it: the record every tab reads (`budgetOf` in
 *  `api/client.test.ts`). */
async function emptyBudget(shared: IDBFactory): Promise<void> {
  const opening = shared.open(ADMISSION_DATABASE, 1);
  const opened = Promise.withResolvers<IDBDatabase>();
  opening.onupgradeneeded = () => {
    opening.result.createObjectStore(ADMISSION_STORE);
  };
  opening.onsuccess = () => opened.resolve(opening.result);
  opening.onerror = () => opened.reject(opening.error);
  const database = await opened.promise;
  try {
    const transaction = database.transaction(ADMISSION_STORE, "readwrite");
    const record: AdmissionRecord = { tokens: 0, updatedAt: Date.now() };
    transaction.objectStore(ADMISSION_STORE).put(record, ADMISSION_KEY);
    const committed = Promise.withResolvers<void>();
    transaction.oncomplete = () => committed.resolve();
    transaction.onabort = () => committed.reject(transaction.error);
    await committed.promise;
  } finally {
    database.close();
  }
}

/**
 * A Dispatch behind the page's own coordinator of background starts (`BackgroundAdmission`),
 * which starts a targeted request before any recovery one, over a budget left empty
 * (`emptyBudget`): `knownSessionServer`'s, with `asked`, the origin each request asked the
 * coordinator for, in order. `waits` counts the coordinator's waits for a token still out.
 * `nextStart` moves the clock to the end of the first such wait, once the coordinator waits for
 * one, and lets the start it brings reach transport.
 */
async function coordinatedServer() {
  const shared = new IDBFactory();
  await emptyBudget(shared);
  // When each of the coordinator's waits for a token still out ends.
  const waits = new Set<{ readonly at: number }>();
  const coordinator = new BackgroundAdmission({
    indexedDB: shared,
    locks: undefined,
    now: () => Date.now(),
    visibility: { isFocused: () => true, subscribe: () => () => {} },
    wait: (ms, signal) => {
      const end = { at: Date.now() + ms };
      waits.add(end);
      return sleep(ms, signal).finally(() => waits.delete(end));
    },
  });
  const asked: AdmissionOrigin[] = [];
  const server = knownSessionServer({
    admit: (request) => {
      asked.push(request.origin);
      return coordinator.admit(request);
    },
  });
  const nextStart = async (what: string) => {
    await onRealTurns(() => waits.size === 1, `the coordinator waiting for a token for ${what}`);
    const next = Math.min(...[...waits].map(({ at }) => at));
    jest.advanceTimersByTime(Math.max(1, next - Date.now()));
    const sent = server.sent.length;
    await onRealTurns(() => server.sent.length === sent + 1, `${what} sent`);
  };
  return { asked, nextStart, server, waits: () => waits.size };
}

// A batch's request waits for its start as urgent as the most urgent read still held on it: once
// its only targeted read leaves the cache while a recovery read stays, it withdraws its request
// for a start and asks again as a recovery read. So, through the page's own coordinator
// (`BackgroundAdmission`, which starts a targeted request before any recovery one), a targeted
// read asked after it starts first, and the batch still goes once, for the read that stayed.
test("a waiting batch whose only targeted read leaves the cache asks again as recovery, and a targeted read asked later starts first", async () => {
  await onFakeClock(async () => {
    const { asked, nextStart, server, waits } = await coordinatedServer();
    const client = server.client();
    try {
      readInTheBackground(client, "s-listed");
      readInRecovery(client, "s-never");
      await jump(0);
      await onRealTurns(() => waits() === 1, "the batch waiting for a token");
      remove(client, "s-listed");
      await settle();
      readInTheBackground(client, "s-other");
      await jump(0);
      await nextStart("the first start");
      await nextStart("the second start");
      // What each request asked the coordinator for, in order, and what reached transport.
      expect({ asked, sent: server.sent }).toEqual({
        asked: ["targeted", "recovery", "targeted"],
        sent: [
          { ids: ["s-other"], read: "background" },
          { ids: ["s-listed", "s-never"], read: "background" },
        ],
      });
      await settle();
      expect(answers(client, "s-never", "s-other")).toEqual([
        { known: false, title: undefined },
        { known: false, title: undefined },
      ]);
    } finally {
      client.clear();
    }
  });
});

// A targeted refresh that reaches a read of a recovery batch still waiting for its start makes
// the batch's one request a targeted one (`ReadOwner.targeted`). So the page's own coordinator,
// which starts a targeted request before any recovery one, admits that batch before a recovery
// request asked before it, and the batch still goes once.
test("a targeted refresh of a read of a recovery batch waiting for its start has the batch admitted before a recovery request asked before it", async () => {
  await onFakeClock(async () => {
    const { asked, nextStart, server, waits } = await coordinatedServer();
    const client = server.client();
    try {
      readInRecovery(client, "s-other");
      await jump(0);
      await onRealTurns(() => waits() === 1, "the first batch waiting for a token");
      readInRecovery(client, "s-listed", "s-never");
      await jump(0);
      await onRealTurns(() => asked.length === 2, "the second batch asking for a start");
      refreshQueries(client, [{ exact: true, queryKey: knownSessionQuery("s-never").queryKey }]);
      await settle();
      await nextStart("the first start");
      await nextStart("the second start");
      // What each request asked the coordinator for, in order, and what reached transport.
      expect({ asked, sent: server.sent }).toEqual({
        asked: ["recovery", "recovery"],
        sent: [
          { ids: ["s-listed", "s-never"], read: "background" },
          { ids: ["s-other"], read: "background" },
        ],
      });
      await settle();
      expect(answers(client, "s-listed", "s-never", "s-other")).toEqual([
        { known: true, title: "Planner" },
        { known: false, title: undefined },
        { known: false, title: undefined },
      ]);
    } finally {
      client.clear();
    }
  });
});

// A targeted refresh that reaches a read of a recovery batch already sent - after its start came,
// or at once beside the page's first load - finds a fetch that has begun to compose its answer
// (`ReadOwner.composing`). The answer on its way was composed before the refresh, so it does not
// answer the refresh. A second request follows for the read the refresh named, once the first
// has landed and the interval since that read began has passed.
for (const sending of ["after its start came", "at once beside the page's first load"] as const) {
  test(`a targeted refresh of a read of a recovery batch already sent is followed by a second request (${sending})`, async () => {
    await onFakeClock(async () => {
      const server = knownSessionServer();
      server.hold();
      const client = server.client();
      // Drawn and answered before, so the whole-cache refresh reads them again.
      const unsubscribes = ["s-listed", "s-never"].map((session) => {
        client.setQueryData(knownSessionQuery(session).queryKey, {
          known: session === "s-listed",
          title: undefined,
        });
        return new QueryObserver(client, knownSessionQuery(session)).subscribe(() => {});
      });
      try {
        // The whole-cache refresh after an incomplete replay.
        refreshQueries(client);
        if (sending === "at once beside the page's first load") {
          void readingAs(client, { purpose: "initial" }, () =>
            client.prefetchQuery(knownSessionQuery("s-other"))
          );
        }
        await jump(0);
        if (sending === "after its start came") {
          expect(server.held.waiting()).toBe(1);
          server.held.grant();
          await jump(0);
        }
        const first =
          sending === "after its start came"
            ? { ids: ["s-listed", "s-never"], read: "background" }
            : { ids: ["s-listed", "s-never", "s-other"], read: "initial" };
        expect(server.sent).toEqual([first]);
        refreshQueries(client, [{ exact: true, queryKey: knownSessionQuery("s-never").queryKey }]);
        server.answer();
        await jump(0);
        await settle();
        await tick(MIN_REFETCH_INTERVAL_MS);
        server.held.grant();
        await jump(0);
        expect({ requests: server.sent, sending }).toEqual({
          requests: [first, { ids: ["s-never"], read: "background" }],
          sending,
        });
      } finally {
        for (const unsubscribe of unsubscribes) unsubscribe();
        client.clear();
      }
    });
  });
}

// A read whose query left the cache promotes nothing: a person's read meeting its fetch after the
// removal - an observer of the removed query mounting again in a person's scope, which TanStack
// adds to that query before it reads a new one - leaves the batch waiting for its start for the
// read still held, and the person's session is read in a request of its own.
test("a removed read met by a person's read after its removal leaves its batch waiting for its start for the read still held", async () => {
  await onFakeClock(async () => {
    const server = knownSessionServer();
    const client = server.client();
    const listed = new QueryObserver(client, knownSessionQuery("s-listed"));
    const unsubscribes = [
      listed.subscribe(() => {}),
      new QueryObserver(client, knownSessionQuery("s-never")).subscribe(() => {}),
    ];
    try {
      await jump(0);
      expect({ sent: server.sent, waiting: server.held.waiting() }).toEqual({
        sent: [],
        waiting: 1,
      });
      remove(client, "s-listed");
      openInteractiveScope(client);
      unsubscribes[0]?.();
      unsubscribes[0] = listed.subscribe(() => {});
      await jump(0);
      expect({ sent: server.sent, waiting: server.held.waiting() }).toEqual({
        sent: [{ ids: ["s-listed"], read: "interactive" }],
        waiting: 1,
      });
      server.held.grant();
      await jump(0);
      expect(server.sent).toEqual([
        { ids: ["s-listed"], read: "interactive" },
        { ids: ["s-listed", "s-never"], read: "background" },
      ]);
    } finally {
      for (const unsubscribe of unsubscribes) unsubscribe();
      client.clear();
    }
  });
});

// A background batch's request handed to transport is no longer any observer's to end: its last
// observer leaving - TanStack's lazy `signal` unread - neither aborts it nor drops its answer.
test("a background batch out at transport lands its answer after its last observer leaves", async () => {
  await onFakeClock(async () => {
    const server = knownSessionServer();
    server.hold();
    const client = server.client();
    const unsubscribe = new QueryObserver(client, knownSessionQuery("s-listed")).subscribe(
      () => {}
    );
    try {
      await jump(0);
      server.held.grant();
      await jump(0);
      expect(server.sent).toEqual([{ ids: ["s-listed"], read: "background" }]);
      unsubscribe();
      server.answer();
      await jump(0);
      await settle();
      expect(client.getQueryState(knownSessionQuery("s-listed").queryKey)).toMatchObject({
        data: { known: true, title: "Planner" },
        fetchStatus: "idle",
        status: "success",
      });
    } finally {
      unsubscribe();
      client.clear();
    }
  });
});
