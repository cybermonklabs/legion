import { expect, test } from "bun:test";
import type { Frame, Page, Request } from "@playwright/test";

import { isLiveSocket, loadsDocument, watchApiRequests, watchTraffic } from "../traffic";

const MAIN_FRAME = {
  committed: "about:blank",
  url(): string {
    return this.committed;
  },
};

function eventPage(): { page: Page; emit(event: string, target: Frame | Request): void } {
  const handlers = new Map<string, ((target: Frame | Request) => void)[]>();
  const page = {
    mainFrame: () => MAIN_FRAME,
    on: (event: string, handler: (target: Frame | Request) => void) => {
      handlers.set(event, [...(handlers.get(event) ?? []), handler]);
    },
  } as unknown as Page;
  return {
    emit: (event, target) => {
      for (const handler of handlers.get(event) ?? []) handler(target);
    },
    page,
  };
}

function request(url: string, load = false): Request {
  return {
    frame: () => MAIN_FRAME,
    isNavigationRequest: () => load,
    method: () => "GET",
    url: () => url,
  } as unknown as Request;
}

const watchers: readonly (readonly [string, (page: Page) => { quietFor(ms: number): boolean }])[] =
  [
    ["watchTraffic", watchTraffic],
    ["watchApiRequests", watchApiRequests],
  ];

const ends = ["requestfinished", "requestfailed"];

test("a live socket's upgrade that never finishes does not keep the page from going quiet", () => {
  const quiet = watchers.map(([watcher, watch]) => {
    const { emit, page } = eventPage();
    const traffic = watch(page);
    emit("request", request("http://127.0.0.1/ws/live"));
    const read = request("http://127.0.0.1/api/v1/issues/LAY-3");
    emit("request", read);
    emit("requestfinished", read);
    return { quiet: traffic.quietFor(0), watcher };
  });
  expect(quiet).toEqual(watchers.map(([watcher]) => ({ quiet: true, watcher })));
});

test("a read still in flight keeps the page from going quiet", () => {
  const quiet = watchers.flatMap(([watcher, watch]) =>
    ends.map((end) => {
      const { emit, page } = eventPage();
      const traffic = watch(page);
      const read = request("http://127.0.0.1/api/v1/issues/LAY-3");
      emit("request", read);
      const inFlight = traffic.quietFor(0);
      emit(end, read);
      return { end, inFlight, ended: traffic.quietFor(0), watcher };
    })
  );
  expect(quiet).toEqual(
    watchers.flatMap(([watcher]) =>
      ends.map((end) => ({ end, ended: true, inFlight: false, watcher }))
    )
  );
});

test("a request that a navigation leaves with no answer does not keep the page from going quiet", () => {
  const quiet = watchers.map(([watcher, watch]) => {
    const { emit, page } = eventPage();
    const traffic = watch(page);
    emit("request", request("http://127.0.0.1/api/v1/signins"));
    const load = request("http://127.0.0.1/issues/LAY-3", true);
    emit("request", load);
    const loading = traffic.quietFor(0);
    MAIN_FRAME.committed = load.url();
    emit("framenavigated", MAIN_FRAME as unknown as Frame);
    emit("requestfinished", load);
    return { loaded: traffic.quietFor(0), loading, watcher };
  });
  expect(quiet).toEqual(watchers.map(([watcher]) => ({ loaded: true, loading: false, watcher })));
});

test("a sub-frame's navigation, a frame not yet created and a request that is no navigation drop nothing", () => {
  const quiet = watchers.map(([watcher, watch]) => {
    const { emit, page } = eventPage();
    const traffic = watch(page);
    const pending = request("http://127.0.0.1/api/v1/issues/LAY-3");
    emit("request", pending);
    const subFrame = { url: () => "http://127.0.0.1/embedded" };
    const embedded = {
      ...request("http://127.0.0.1/embedded", true),
      frame: () => subFrame,
    } as unknown as Request;
    const unborn = request("http://127.0.0.1/new-frame", true);
    for (const other of [
      embedded,
      {
        ...unborn,
        frame: () => {
          throw new Error("Frame for this navigation request is not available");
        },
      } as unknown as Request,
      request("http://127.0.0.1/assets/index.js"),
    ]) {
      emit("request", other);
      if (other === embedded) emit("framenavigated", subFrame as unknown as Frame);
      emit("requestfinished", other);
    }
    const kept = traffic.quietFor(0);
    emit("requestfinished", pending);
    return { ended: traffic.quietFor(0), kept, watcher };
  });
  expect(quiet).toEqual(watchers.map(([watcher]) => ({ ended: true, kept: false, watcher })));
});

test("a path under /ws/ is the live socket, and no other path is", () => {
  const paths = ["/ws/live", "/api/v1/ws/x", "/wsx"];
  expect(
    paths.map((path) => ({ path, socket: isLiveSocket(new URL(path, "http://127.0.0.1")) }))
  ).toEqual([
    { path: "/ws/live", socket: true },
    { path: "/api/v1/ws/x", socket: false },
    { path: "/wsx", socket: false },
  ]);
});

test("only a navigation of the page's main frame loads a new document into it", () => {
  const { page } = eventPage();
  const load = request("http://127.0.0.1/issues/LAY-3", true);
  const framed = { ...load, frame: () => ({}) } as unknown as Request;
  const read = request("http://127.0.0.1/api/v1/issues/LAY-3");
  expect([load, framed, read].map((one) => loadsDocument(page, one))).toEqual([true, false, false]);
});
