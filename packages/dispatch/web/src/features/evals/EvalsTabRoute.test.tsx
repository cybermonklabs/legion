import { afterEach, beforeEach, test as bunTest, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { lazy, type ReactNode } from "react";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { deliverySettings } from "../../__tests__/delivery-settings";
import { evalsAnswer, itemsPage } from "../../__tests__/evals-fixture";
import {
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
  snapshotFrame,
} from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import { takeLiveBoot } from "../../api/live-boot";
import { adoptLiveBoot } from "../../api/live-socket";
import type {
  DeliveryLiveBody,
  LegionSetting,
  LiveSubscribe,
  ProjectDeliverySettings,
} from "../../api/types";
import { EvalsTab } from "./EvalsTab";
import { EvalsTabRoute } from "./EvalsTabRoute";
import { bootFirstPaint } from "./firstPaintViews";

// The Evals tab's layout route opens the views of the tab's first paint as its child route
// matches, while the page's code loads (dispatch://INFRA-2918, T33: the tab's first subscribe came
// 225 ms after the navigation, and its job lists' after the CI evals view's frame was drawn), and
// the tab and its job lists take them over once they mount (holdFirstPaint, releaseFirstPaint,
// releaseJobList). Before either, the page's head subscribes the same views as the document is
// parsed (bootFirstPaint), and the route's queries take the head's subscriptions over. Each row
// draws the routes as app.tsx's router declares them.

let sockets: FakeLiveSockets;
const spies: { mockRestore: () => void }[] = [];
beforeEach(() => {
  sockets = installFakeLiveSockets();
});
afterEach(() => {
  takeLiveBoot()?.socket.close();
  sockets.restore();
  for (const spy of spies.splice(0)) spy.mockRestore();
});

/** A row of this file, its page unmounted inside its body, as EvalsTab.test.tsx's rows are: the
 *  tab's timers are real ones. */
const test = (name: string, body: () => Promise<void>): void =>
  bunTest(name, async () => {
    try {
      await body();
    } finally {
      cleanup();
    }
  });

const SEARCH = "?window=84d&repo=acme%2Fwidgets";

/** The project's daemon read and delivery settings read answering what the row hands them, each
 *  read of an eval's detail nothing. */
function stubReads(
  daemon: Promise<LegionSetting | null>,
  settings: Promise<ProjectDeliverySettings | null>
): void {
  spies.push(
    spyOn(api, "getLegionDaemon").mockImplementation(() => daemon),
    spyOn(api, "getProjectDeliverySettings").mockImplementation(() => settings),
    spyOn(api, "listIssues"),
    spyOn(api, "getEval").mockImplementation(() => Promise.withResolvers<never>().promise)
  );
}

/** `routes` at the Evals tab's address of ACME, at `search`, reading through `queryClient`. */
function renderRoutes(
  routes: ReactNode,
  search = SEARCH,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
): void {
  render(
    <MemoryRouter initialEntries={[`/projects/ACME/evals${search}`]}>
      <QueryClientProvider client={queryClient}>
        <Routes>{routes}</Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** `page` at the Evals tab's route, under the tab's layout route, as app.tsx's router declares
 *  them. */
function renderRoute(page: ReactNode, search = SEARCH, queryClient?: QueryClient): void {
  renderRoutes(
    <Route element={<EvalsTabRoute fallback={<p>Loading…</p>} />}>
      <Route element={page} path="/projects/:key/evals" />
    </Route>,
    search,
    queryClient
  );
}

/** The live socket the page's head opens on ACME's Evals tab at `search` (`bootFirstPaint`),
 *  opened as Dispatch accepts it: the head has sent its subscribes. */
function headSocket(search = SEARCH): FakeLiveSocket {
  bootFirstPaint({ pathname: "/projects/ACME/evals", search }, Date.now());
  const socket = sockets.latest();
  socket.open();
  return socket;
}

/** Dispatch's first answer to `frame`'s view: an evals view's evals, an items view's rows or the
 *  daemon's read, none holding anything. */
function emptyAnswer(frame: LiveSubscribe): DeliveryLiveBody {
  if (frame.view.kind === "items") return itemsPage([]);
  if (frame.view.kind === "legion-read") return { error: null, ok: true, read_at: null };
  return evalsAnswer([]);
}

/** The live socket a render opened after the `before` sockets the row's earlier renders opened,
 *  opened as Dispatch accepts it, once it has sent `count` subscribes. */
async function subscribed(count: number, before = 0): Promise<FakeLiveSocket> {
  await waitFor(() => expect(sockets.sockets.length).toBeGreaterThan(before));
  const socket = sockets.latest();
  act(() => socket.open());
  await waitFor(() => expect(socket.subscribes().length).toBe(count));
  return socket;
}

/** The views `socket` was sent subscribes of, each as its JSON, in order. */
const viewsOf = (socket: FakeLiveSocket): string[] =>
  socket
    .subscribes()
    .map((frame) => JSON.stringify(frame.view))
    .sort();

/** The subscribe `socket` was sent of the evals view of `kind`. */
function evalsSubscribe(socket: FakeLiveSocket, kind: string) {
  return socket
    .subscribes()
    .find(
      (frame) =>
        frame.view.kind === "evals" && new URLSearchParams(frame.view.query).get("kind") === kind
    );
}

/** The subs of the items views `socket` was sent subscribes of. */
const itemsSubs = (socket: FakeLiveSocket): string[] =>
  socket
    .subscribes()
    .filter((frame) => frame.view.kind === "items")
    .map((frame) => frame.sub);

test("the route opens the views the tab's first paint reads, while the page's code has not loaded", async () => {
  const pending = (): Promise<never> => Promise.withResolvers<never>().promise;
  stubReads(pending(), Promise.resolve(deliverySettings("ACME")));
  // The tab, at the tab's route with no layout route over it, its daemon read unanswered: its first
  // render's four evals views and its header's legion-read view, then, once the CI evals view has
  // answered, its two job lists' items views.
  renderRoutes(<Route element={<EvalsTab project="ACME" />} path="/projects/:key/evals" />);
  const socket = await subscribed(5);
  const ci = evalsSubscribe(socket, "ci");
  act(() => socket.receive(snapshotFrame(ci?.sub ?? "none", evalsAnswer([]))));
  await waitFor(() => expect(socket.subscribes()).toHaveLength(7));
  const tab = viewsOf(socket);
  cleanup();

  const NeverLoaded = lazy(() => Promise.withResolvers<{ default: () => ReactNode }>().promise);
  renderRoute(<NeverLoaded />);
  expect(viewsOf(await subscribed(7, 1))).toEqual(tab);
});

test("the tab takes the route's views over once its code loads, and the route's hold goes with its mount", async () => {
  const daemon = Promise.withResolvers<LegionSetting | null>();
  stubReads(daemon.promise, Promise.resolve(deliverySettings("ACME")));
  const page = Promise.withResolvers<{ default: () => ReactNode }>();
  const Later = lazy(() => page.promise);
  renderRoute(<Later />);
  const socket = await subscribed(7);

  // The page's code loads: the tab subscribes none of its views again, and drops none, its job
  // lists' among them, which its CI section draws only once the CI evals view has answered.
  await act(async () => {
    page.resolve({ default: () => <EvalsTab project="ACME" /> });
    await page.promise;
  });
  await waitFor(() => expect(document.querySelector("[data-section]")).not.toBeNull());
  expect(socket.subscribes()).toHaveLength(7);
  expect(socket.unsubscribes()).toHaveLength(0);

  // The CI evals view answers: the CI section's box reads its job lists' views, which the route
  // opened and holds until the lists the section draws take them over, with no subscribe and no
  // unsubscribe.
  const ci = evalsSubscribe(socket, "ci");
  act(() => socket.receive(snapshotFrame(ci?.sub ?? "none", evalsAnswer([]))));
  await waitFor(() => expect(document.querySelectorAll('[data-section="ci"] h3')).toHaveLength(2));
  expect(socket.subscribes()).toHaveLength(7);
  expect(socket.unsubscribes()).toHaveLength(0);

  // The project names no daemon: the tab drops its Legion evals view, which the route's hold,
  // gone with the tab's mount, keeps no more.
  const legion = evalsSubscribe(socket, "legion");
  await act(async () => {
    daemon.resolve(null);
    await daemon.promise;
  });
  await waitFor(() =>
    expect(socket.unsubscribes().map((frame) => frame.sub)).toContain(legion?.sub ?? "none")
  );
});

test("a tab that draws no CI section lets go of the job lists' views the route opened", async () => {
  const pending = (): Promise<never> => Promise.withResolvers<never>().promise;
  stubReads(pending(), Promise.resolve({ ...deliverySettings("ACME"), delivery: false }));
  const page = Promise.withResolvers<{ default: () => ReactNode }>();
  const Later = lazy(() => page.promise);
  renderRoute(<Later />);
  const socket = await subscribed(7);
  expect(itemsSubs(socket)).toHaveLength(2);
  // The page's code loads, and its delivery settings say delivery is off: no CI section draws.
  await act(async () => {
    page.resolve({ default: () => <EvalsTab project="ACME" /> });
    await page.promise;
  });
  await waitFor(() =>
    expect(socket.unsubscribes().map((frame) => frame.sub)).toEqual(
      expect.arrayContaining(itemsSubs(socket))
    )
  );
});

/** Addresses of the tab that each read the window, the compare range and the repositories
 *  another way: the default ones, a preset with repositories, the compare range off, a custom
 *  compare range, a custom window with a repository named twice and an empty one, and a facet and
 *  a search, which the first paint does not read. */
const ADDRESSES = [
  "",
  SEARCH,
  "?compare=off",
  "?window=7d&compare_from=2026-09-01&compare_to=2026-09-08",
  "?from=2026-10-01&to=2026-10-15&repo=acme%2Fwidgets&repo=acme%2Fwidgets&repo=",
  "?window=84d&author=alice&q=fix",
];

test("the page's head subscribes, as the document is parsed, the views the route opens at every address of the tab", async () => {
  const pending = (): Promise<never> => Promise.withResolvers<never>().promise;
  stubReads(pending(), pending());
  const NeverLoaded = lazy(() => Promise.withResolvers<{ default: () => ReactNode }>().promise);
  for (const search of ADDRESSES) {
    const head = headSocket(search);
    takeLiveBoot();
    // With no head to take over, the route subscribes the views on a socket of its own.
    const before = sockets.sockets.length;
    renderRoute(<NeverLoaded />, search);
    const route = await subscribed(7, before);
    expect(viewsOf(head), search).toEqual(viewsOf(route));
    cleanup();
  }
});

test("the route's views take the head's subscriptions over: nothing is subscribed again, and a frame that came before the page started paints its section", async () => {
  stubReads(
    Promise.withResolvers<LegionSetting | null>().promise,
    Promise.resolve(deliverySettings("ACME"))
  );
  const head = headSocket();
  expect(head.subscribes()).toHaveLength(7);
  const ci = evalsSubscribe(head, "ci");
  head.receive(snapshotFrame(ci?.sub ?? "none", evalsAnswer([])));

  // The page starts: its socket is the head's, and its route, then its tab once the tab's code has
  // loaded, open the views the head did.
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  adoptLiveBoot(queryClient);
  const page = Promise.withResolvers<{ default: () => ReactNode }>();
  const Later = lazy(() => page.promise);
  renderRoute(<Later />, SEARCH, queryClient);
  await act(async () => {
    page.resolve({ default: () => <EvalsTab project="ACME" /> });
    await page.promise;
  });
  await waitFor(() =>
    expect(document.querySelector('[data-section="ci"]')).toHaveAttribute("data-state", "painted")
  );
  await waitFor(() => expect(document.querySelectorAll('[data-section="ci"] h3')).toHaveLength(2));
  expect(sockets.sockets).toHaveLength(1);
  expect(head.subscribes()).toHaveLength(7);
  expect(head.unsubscribes()).toHaveLength(0);
});

test("with the first paint's views answered before the tab's code loads, the target cards and every other section's box show in the tab's first commit, and each other section draws only after", async () => {
  stubReads(
    Promise.withResolvers<LegionSetting | null>().promise,
    Promise.resolve(deliverySettings("ACME"))
  );
  const page = Promise.withResolvers<{ default: () => ReactNode }>();
  const Later = lazy(() => page.promise);
  renderRoute(<Later />);
  const socket = await subscribed(7);
  for (const frame of socket.subscribes()) {
    act(() => socket.receive(snapshotFrame(frame.sub, emptyAnswer(frame))));
  }

  // Each mark the page sets, with whether each section below the cards had drawn then.
  const later = ["legion", "ci", "deploys", "logged"];
  const marks: { name: string; drawn: (string | null)[] }[] = [];
  const mark = performance.mark.bind(performance);
  spies.push(
    spyOn(performance, "mark").mockImplementation((name, options) => {
      marks.push({
        drawn: later.map(
          (id) =>
            document.querySelector(`[data-section="${id}"]`)?.getAttribute("data-drawn") ?? null
        ),
        name,
      });
      return mark(name, options);
    })
  );
  await act(async () => {
    page.resolve({ default: () => <EvalsTab project="ACME" /> });
    await page.promise;
  });
  const at = (name: string) => marks.findIndex((one) => one.name === name);
  await waitFor(() =>
    expect(marks.map((one) => one.name)).toEqual(
      expect.arrayContaining(later.map((id) => `dispatch:evals-section:${id}`))
    )
  );
  const cards = at("dispatch:evals-section:cards");
  expect(cards).toBeGreaterThan(-1);
  for (const id of later) {
    // Its box shows in the commit the cards' box shows in, before the cards draw, from the tab's
    // own code: no section below the cards has drawn then.
    const box = at(`dispatch:evals-section-box:${id}`);
    expect(box, id).toBeGreaterThan(-1);
    expect(box, id).toBeLessThan(cards);
    expect(marks[box]?.drawn, id).toEqual(later.map(() => "false"));
    // It draws once its code has loaded, after its box.
    expect(at(`dispatch:evals-section:${id}`), id).toBeGreaterThan(cards);
  }
});
