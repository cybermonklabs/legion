import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import {
  InfiniteQueryObserver,
  QueryObserver,
  type QueryObserverOptions,
} from "@tanstack/react-query";

import { resetReadObservation } from "../lib/read-observation";
import { api, createApiClient } from "./client";
import { projectDocumentsQuery } from "./project-documents";
import { inboxQuery, inboxThreadsQuery, priorityHistoryQuery } from "./queries";
import { DispatchQueryClient } from "./query-client";
import { refreshQueries, trackQueryFetches } from "./query-refresh";
import { type ReadContext, readingAs } from "./read-purpose";

type Answer = (url: URL, request: number) => Response;

interface Sent {
  readonly path: string;
  readonly read: string | null;
}

let sent: Sent[] = [];
let answer: Answer = () => Response.json({});
let network: ReturnType<typeof spyOn>;
const stops: (() => void)[] = [];

beforeEach(() => {
  jest.useFakeTimers();
  resetReadObservation();
  sent = [];
  answer = () => Response.json({});
  network = spyOn(globalThis, "fetch").mockImplementation((async (
    input: string,
    init?: RequestInit
  ) => {
    const url = new URL(input, "http://localhost");
    sent.push({ path: url.pathname, read: new Headers(init?.headers).get("Dispatch-Web-Read") });
    return answer(url, sent.length);
  }) as typeof fetch);
});

afterEach(() => {
  for (const stop of stops.splice(0)) stop();
  network.mockRestore();
  jest.useRealTimers();
});

async function advance(ms: number): Promise<void> {
  for (let elapsed = 0; elapsed < ms; elapsed += 50) {
    jest.advanceTimersByTime(Math.min(50, ms - elapsed));
    for (let index = 0; index < 40; index += 1) await Promise.resolve();
  }
}

function page(): DispatchQueryClient {
  const client = new DispatchQueryClient();
  client.mount();
  stops.push(() => {
    client.unmount();
    client.clear();
  });
  trackQueryFetches(client);
  return client;
}

const reads = () => sent.map(({ read }) => read);

const agents = {
  queryFn: () => createApiClient().listAgents(),
  queryKey: ["agents"],
  retry: false,
} as const;

function show(client: DispatchQueryClient, options: QueryObserverOptions): void {
  stops.push(new QueryObserver(client, options).subscribe(() => undefined));
}

test("a first read names initial while the page loads and interactive after it, and a refetch names interactive", async () => {
  const client = page();
  show(client, agents);
  await advance(100);
  show(client, { ...agents, queryKey: ["agents", "second"] });
  await advance(100);
  await client.refetchQueries({ queryKey: ["agents"] });
  expect(reads()).toEqual(["initial", "initial", "interactive", "interactive"]);

  await advance(2_000);
  show(client, { ...agents, queryKey: ["agents", "third"] });
  await advance(100);
  expect(reads().at(-1)).toBe("interactive");
});

test("the load of a page that never goes quiet ends after its cap", async () => {
  const client = page();
  const own = () => reads().filter((read) => read !== "background");
  show(client, { ...agents, refetchInterval: 1_000 });
  await advance(14_000);
  show(client, { ...agents, queryKey: ["agents", "in the load"] });
  await advance(50);
  expect(own()).toEqual(["initial", "initial"]);
  await advance(1_500);
  show(client, { ...agents, queryKey: ["agents", "after the load"] });
  await advance(50);
  expect(own()).toEqual(["initial", "initial", "interactive"]);
});

const starts: readonly [string, (client: DispatchQueryClient) => void | Promise<void>][] = [
  ["an event", (client) => refreshQueries(client, [{ queryKey: ["agents"] }])],
  ["a refresh of the whole cache", (client) => refreshQueries(client)],
  ["the window's focus", () => void window.dispatchEvent(new Event("visibilitychange"))],
  ["the network's return", () => void window.dispatchEvent(new Event("online"))],
  ["a poll", () => advance(60_000)],
  [
    "a poll that waits for the network",
    async () => {
      window.dispatchEvent(new Event("offline"));
      await advance(60_000);
      expect(reads()).toEqual(["initial"]);
      window.dispatchEvent(new Event("online"));
    },
  ],
];

for (const [name, start] of starts) {
  test(`a read that ${name} starts names background, also on its retry`, async () => {
    const client = page();
    show(client, {
      ...agents,
      refetchInterval: name.startsWith("a poll") ? 60_000 : false,
      retry: 1,
      retryDelay: 100,
      staleTime: 1_000,
    });
    await advance(3_000);
    expect(reads()).toEqual(["initial"]);
    answer = (_url, request) =>
      request === 2 ? Response.json({ error: "busy" }, { status: 503 }) : Response.json({});
    if (name === "the network's return") window.dispatchEvent(new Event("offline"));
    await start(client);
    await advance(3_000);
    expect(reads()).toEqual(["initial", "background", "background"]);
  });
}

test("a person's read that waits behind a background one names interactive", async () => {
  const client = page();
  const held = Promise.withResolvers<void>();
  show(client, {
    ...agents,
    queryFn: async () => {
      const answered = await createApiClient().listAgents();
      if (sent.length === 2) await held.promise;
      return answered;
    },
  });
  await advance(3_000);
  refreshQueries(client, [{ queryKey: ["agents"] }]);
  await advance(100);
  void client.invalidateQueries({ queryKey: ["agents"] });
  held.resolve();
  await advance(100);
  expect(reads()).toEqual(["initial", "background", "interactive"]);
});

test("a background read that takes the place of an unanswered first read keeps its purpose", async () => {
  const client = page();
  const { promise } = Promise.withResolvers<never>();
  show(client, {
    ...agents,
    queryFn: async () => {
      const answered = await createApiClient().listAgents();
      return sent.length === 1 ? promise : answered;
    },
  });
  await advance(100);
  refreshQueries(client, [{ discardData: true, queryKey: ["agents"] }]);
  await advance(1_500);
  expect(reads()).toEqual(["initial", "initial"]);
});

const rows = (from: number, count: number) =>
  Array.from({ length: count }, (_, index) => ({
    at: `${from + index}`,
    id: `row-${from + index}`,
  }));

test("each page of a list and each of a history's requests names the purpose of its read", async () => {
  const client = page();
  answer = (url) => {
    const offset = Number(url.searchParams.get("offset"));
    const limit = Number(url.searchParams.get("limit"));
    return Response.json({
      items: rows(offset, offset === 0 ? 200 : 2),
      limit,
      offset,
      total: 201,
    });
  };
  const documents = new InfiniteQueryObserver(client, projectDocumentsQuery("CORE"));
  stops.push(documents.subscribe(() => undefined));
  show(client, priorityHistoryQuery("p1") as unknown as QueryObserverOptions);
  await advance(100);
  await documents.fetchNextPage();
  await advance(3_000);
  const first = sent.length;
  expect(reads()).toEqual(["initial", "initial", "initial", "interactive"]);
  refreshQueries(client);
  await advance(3_000);
  expect(sent.length).toBe(2 * first);
  expect(new Set(reads().slice(first))).toEqual(new Set(["background"]));
});

test("a background refresh of several held pages names background on each", async () => {
  const client = page();
  const observer = new InfiniteQueryObserver(client, {
    getNextPageParam: (_last: unknown, pages: unknown[]) => pages.length,
    initialPageParam: 0,
    queryFn: () => createApiClient().listAgents(),
    queryKey: ["agents", "pages"],
    retry: false,
  });
  stops.push(observer.subscribe(() => undefined));
  await advance(3_000);
  await observer.fetchNextPage();
  await advance(1_500);
  refreshQueries(client);
  await advance(1_500);
  expect(reads()).toEqual(["initial", "interactive", "background", "background"]);
});

test("one request that answers several reads names background only where each of them is", async () => {
  const client = page();
  const getMyInbox = spyOn(api, "getMyInbox").mockImplementation((query) =>
    createApiClient().getMyInbox(query)
  );
  stops.push(() => getMyInbox.mockRestore());
  answer = () =>
    Response.json(
      { counts: {}, items: [], total: 0 },
      { headers: { [DISPATCH_AS_OF_HEADER]: "2026-12-01T00:00:00Z" } }
    );
  const fresh = { retry: false, staleTime: 0 };
  const bothHalves = async (
    threads: ReadContext["purpose"],
    asks: ReadContext["purpose"]
  ): Promise<void> => {
    void readingAs({ purpose: threads }, () =>
      client.fetchQuery({ ...inboxThreadsQuery(), ...fresh })
    );
    void readingAs({ purpose: asks }, () => client.fetchQuery({ ...inboxQuery("bob"), ...fresh }));
    await advance(100);
  };

  await bothHalves("background", "background");
  await bothHalves("background", "interactive");
  await bothHalves("interactive", "background");

  expect(reads()).toEqual(["background", "interactive", "interactive"]);
});
