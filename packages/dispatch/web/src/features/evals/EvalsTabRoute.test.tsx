import { afterEach, beforeEach, test as bunTest, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { lazy, type ReactNode } from "react";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { deliverySettings } from "../../__tests__/delivery-settings";
import { answerJobLists, evalsAnswer, itemsPage } from "../../__tests__/evals-fixture";
import {
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
  snapshotFrame,
} from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import { takeLiveBoot } from "../../api/live-boot";
import { adoptLiveBoot } from "../../api/live-socket";
import { projectDeliverySettingsQuery } from "../../api/queries";
import type {
  DeliveryLiveBody,
  LegionSetting,
  LiveSubscribe,
  ProjectDeliverySettings,
} from "../../api/types";
import { preloadable } from "../shell/preloadable";
import { EvalsTab } from "./EvalsTab";
import { EvalsTabRoute } from "./EvalsTabRoute";
import { bootFirstPaint } from "./firstPaintViews";

// The Evals tab's layout route opens the views of the tab's first paint as its child route
// matches, while the page's code loads (dispatch://INFRA-2918: the tab's own first subscribe came
// well after the navigation, and its job lists' after the CI evals view's frame was drawn), and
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

/** How many views the tab's first render subscribes: its four evals views, the layout view of each
 *  of the two kinds that have one, and the header's legion-read view. */
const FIRST_RENDER_VIEWS = 7;

/** How many views the first paint holds once the CI evals view has answered: the first render's,
 *  and the CI section's two job lists' items views. */
const FIRST_PAINT_VIEWS = FIRST_RENDER_VIEWS + 2;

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
  if (frame.view.kind === "evals-layout") {
    const { compare, limit, offset, total, window } = evalsAnswer([]);
    return { compare, items: [], limit, offset, total, window };
  }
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
  const socket = await subscribed(FIRST_RENDER_VIEWS);
  const ci = evalsSubscribe(socket, "ci");
  act(() => socket.receive(snapshotFrame(ci?.sub ?? "none", evalsAnswer([]))));
  await waitFor(() => expect(socket.subscribes()).toHaveLength(FIRST_PAINT_VIEWS));
  const tab = viewsOf(socket);
  cleanup();

  const NeverLoaded = lazy(() => Promise.withResolvers<{ default: () => ReactNode }>().promise);
  renderRoute(<NeverLoaded />);
  expect(viewsOf(await subscribed(FIRST_PAINT_VIEWS, 1))).toEqual(tab);
});

test("the tab takes the route's views over once its code loads, and the route's hold goes with its mount", async () => {
  const daemon = Promise.withResolvers<LegionSetting | null>();
  stubReads(daemon.promise, Promise.resolve(deliverySettings("ACME")));
  const page = Promise.withResolvers<{ default: () => ReactNode }>();
  const Later = lazy(() => page.promise);
  renderRoute(<Later />);
  const socket = await subscribed(FIRST_PAINT_VIEWS);

  // The page's code loads: the tab subscribes none of its views again, and drops none, its job
  // lists' among them, which its CI section draws only once the CI evals view has answered.
  await act(async () => {
    page.resolve({ default: () => <EvalsTab project="ACME" /> });
    await page.promise;
  });
  await waitFor(() => expect(document.querySelector("[data-section]")).not.toBeNull());
  expect(socket.subscribes()).toHaveLength(FIRST_PAINT_VIEWS);
  expect(socket.unsubscribes()).toHaveLength(0);

  // The CI evals view answers: the CI section's box reads its job lists' views, which the route
  // opened and holds until the lists the section draws take them over, with no subscribe and no
  // unsubscribe. Once both lists have answered the box shows, and the section draws them.
  const ci = evalsSubscribe(socket, "ci");
  act(() => socket.receive(snapshotFrame(ci?.sub ?? "none", evalsAnswer([]))));
  await answerJobLists(socket);
  await waitFor(() => expect(document.querySelectorAll('[data-section="ci"] h3')).toHaveLength(2));
  expect(socket.subscribes()).toHaveLength(FIRST_PAINT_VIEWS);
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
  const socket = await subscribed(FIRST_PAINT_VIEWS);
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
    const route = await subscribed(FIRST_PAINT_VIEWS, before);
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
  expect(head.subscribes()).toHaveLength(FIRST_PAINT_VIEWS);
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
  // The CI section draws its job lists once both of the head's items views have answered.
  await answerJobLists(head);
  await waitFor(() => expect(document.querySelectorAll('[data-section="ci"] h3')).toHaveLength(2));
  expect(sockets.sockets).toHaveLength(1);
  expect(head.subscribes()).toHaveLength(FIRST_PAINT_VIEWS);
  expect(head.unsubscribes()).toHaveLength(0);
});

/** The Evals tab's route over a page whose code had loaded when the route first rendered, as the
 *  entry preloads it (main.tsx), reading through `queryClient`: the tab renders in the route's
 *  first render, so its observers attach before the route's effect. */
async function renderLoadedRoute(queryClient: QueryClient): Promise<void> {
  const page = preloadable(() =>
    Promise.resolve({ default: (): ReactNode => <EvalsTab project="ACME" /> })
  );
  page.preload();
  await page.load();
  const Lazy = lazy(page.load);
  renderRoutes(
    <Route element={<EvalsTabRoute fallback={<p>Loading…</p>} page={page} />}>
      <Route element={<Lazy />} path="/projects/:key/evals" />
    </Route>,
    SEARCH,
    queryClient
  );
}

test("with the page's code loaded when the route renders, the tab takes the head's job lists' subscriptions over: neither items view is subscribed again, and the CI box is sized from the head's answers", async () => {
  stubReads(
    Promise.withResolvers<LegionSetting | null>().promise,
    Promise.resolve(deliverySettings("ACME"))
  );
  // The head subscribed the first paint's views, and Dispatch answered the CI evals view and both
  // job lists before the page started.
  const head = headSocket();
  expect(head.subscribes()).toHaveLength(FIRST_PAINT_VIEWS);
  const ci = evalsSubscribe(head, "ci");
  head.receive(snapshotFrame(ci?.sub ?? "none", evalsAnswer([])));
  await answerJobLists(head);

  // The page starts with its code loaded (main.tsx preloads it): the tab renders in the route's
  // first render, so its observers attach before the route's effect, which finds the CI evals view
  // observed. The CI box opens the job lists only once the CI evals answer has rendered, a turn
  // after the head's answer resolves, with nothing else keeping the head's subscriptions.
  const marks: string[] = [];
  const mark = performance.mark.bind(performance);
  spies.push(
    spyOn(performance, "mark").mockImplementation((name, options) => {
      marks.push(name);
      return mark(name, options);
    })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  adoptLiveBoot(queryClient);
  await renderLoadedRoute(queryClient);
  expect(document.querySelector("[data-section]")).not.toBeNull();
  await waitFor(() =>
    expect(document.querySelector('[data-section="ci"]')).toHaveAttribute("data-state", "painted")
  );

  // The CI evals answer has rendered, so the CI box has read its job lists' views: both are the
  // head's, subscribed once, and none was let go.
  expect(sockets.sockets).toHaveLength(1);
  expect(itemsSubs(head)).toHaveLength(2);
  expect(head.subscribes()).toHaveLength(FIRST_PAINT_VIEWS);
  expect(head.unsubscribes()).toHaveLength(0);
  // Each list's answer is the head's, which the CI box is sized from, so the section shows its box
  // with no answer to anything the page subscribed itself.
  await waitFor(() => expect(marks).toContain("dispatch:evals-section-box:ci"));
});

test("with the page's code loaded when the route renders, a tab whose first render draws no CI section lets go of the head's job lists' subscriptions, which no list takes over", async () => {
  const settings = { ...deliverySettings("ACME"), delivery: false };
  stubReads(Promise.withResolvers<LegionSetting | null>().promise, Promise.resolve(settings));
  const head = headSocket();
  const jobLists = itemsSubs(head);
  expect(jobLists).toHaveLength(2);

  // The project's delivery settings are in the page's cache already, so the tab's first render
  // draws no CI section: the tab lets go of the job lists' hold (`releaseJobLists`) in an effect
  // that runs before the route's, in which the route would begin to hold them.
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(projectDeliverySettingsQuery("ACME").queryKey, settings);
  adoptLiveBoot(queryClient);
  await renderLoadedRoute(queryClient);
  expect(document.querySelector("[data-section]")).not.toBeNull();
  expect(document.querySelector('[data-section="ci"]')).toBeNull();
  await waitFor(() =>
    expect(head.unsubscribes().map((frame) => frame.sub)).toEqual(expect.arrayContaining(jobLists))
  );
});

test("with the first paint's views answered before the tab's code loads, the target cards draw and every other section's box shows in the tab's first commit, and each other section draws only after", async () => {
  stubReads(
    Promise.withResolvers<LegionSetting | null>().promise,
    Promise.resolve(deliverySettings("ACME"))
  );
  const page = Promise.withResolvers<{ default: () => ReactNode }>();
  const Later = lazy(() => page.promise);
  renderRoute(<Later />);
  const socket = await subscribed(FIRST_PAINT_VIEWS);
  for (const frame of socket.subscribes()) {
    act(() => socket.receive(snapshotFrame(frame.sub, emptyAnswer(frame))));
  }

  // Each mark the page sets, with what each section below the cards read then: whether it had
  // drawn, and its state in the document.
  const later = ["legion", "ci", "deploys", "logged"];
  const marks: { name: string; drawn: (string | null)[]; states: (string | null)[] }[] = [];
  const mark = performance.mark.bind(performance);
  const read = (attribute: string) =>
    later.map(
      (id) => document.querySelector(`[data-section="${id}"]`)?.getAttribute(attribute) ?? null
    );
  spies.push(
    spyOn(performance, "mark").mockImplementation((name, options) => {
      marks.push({ drawn: read("data-drawn"), name, states: read("data-state") });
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
  // The cards draw in the commit that shows their box: the two marks are one section's effects of
  // one commit, with no other mark between them.
  const cards = at("dispatch:evals-section:cards");
  expect(cards).toBeGreaterThan(-1);
  expect(at("dispatch:evals-section-box:cards")).toBe(cards - 1);
  // That commit is the one that shows every other section's box, from the tab's own code: as the
  // cards' drawing was marked the document held each of them, painted and not drawn, and none had
  // been marked yet, which each is in the same commit's effects, after the cards'.
  expect(marks[cards]?.states).toEqual(later.map(() => "painted"));
  expect(marks[cards]?.drawn).toEqual(later.map(() => "false"));
  for (const id of later) {
    const box = at(`dispatch:evals-section-box:${id}`);
    expect(box, id).toBeGreaterThan(cards);
    expect(box, id).toBeLessThanOrEqual(cards + later.length);
    expect(marks[box]?.drawn, id).toEqual(later.map(() => "false"));
    // It draws once its code has loaded, after its box.
    expect(at(`dispatch:evals-section:${id}`), id).toBeGreaterThan(cards + later.length);
  }
});

/** A fallback that counts each time it renders. */
function countedFallback(): { fallback: ReactNode; renders: () => number } {
  let renders = 0;
  function Fallback(): ReactNode {
    renders += 1;
    return <p>Loading…</p>;
  }
  return { fallback: <Fallback />, renders: () => renders };
}

function Page(): ReactNode {
  return <p>the page</p>;
}

test("a route told its page's code draws its fallback, its views opened, until that code has loaded, then the page in the render that follows, which nothing suspends", async () => {
  stubReads(
    Promise.withResolvers<LegionSetting | null>().promise,
    Promise.resolve(deliverySettings("ACME"))
  );
  const code = Promise.withResolvers<{ default: () => ReactNode }>();
  const page = preloadable(() => code.promise);
  const Lazy = lazy(page.load);
  const { fallback, renders } = countedFallback();
  renderRoutes(
    <Route element={<EvalsTabRoute fallback={fallback} page={page} />}>
      <Route element={<Lazy />} path="/projects/:key/evals" />
    </Route>
  );
  await subscribed(FIRST_PAINT_VIEWS);
  expect(screen.getByText("Loading…")).toBeInTheDocument();
  const shown = renders();
  expect(shown).toBeGreaterThan(0);

  await act(async () => {
    code.resolve({ default: Page });
    await code.promise;
  });
  expect(await screen.findByText("the page")).toBeInTheDocument();
  // No boundary showed the fallback again for the page: it drew in the route's next render.
  expect(renders()).toBe(shown);
});

test("a route whose page's code had loaded when it first rendered draws the page in that render, and never its fallback", async () => {
  stubReads(
    Promise.withResolvers<LegionSetting | null>().promise,
    Promise.resolve(deliverySettings("ACME"))
  );
  const page = preloadable(() => Promise.resolve({ default: Page }));
  page.preload();
  await page.load();
  const Lazy = lazy(page.load);
  const { fallback, renders } = countedFallback();
  renderRoutes(
    <Route element={<EvalsTabRoute fallback={fallback} page={page} />}>
      <Route element={<Lazy />} path="/projects/:key/evals" />
    </Route>
  );
  expect(screen.getByText("the page")).toBeInTheDocument();
  expect(renders()).toBe(0);
  await subscribed(FIRST_PAINT_VIEWS);
});
