import { afterEach, beforeEach, expect, test } from "bun:test";

import { evalsAnswer } from "../__tests__/evals-fixture";
import {
  errorFrame,
  type FakeLiveSockets,
  installFakeLiveSockets,
  snapshotFrame,
} from "../__tests__/live-socket-harness";
import { startLiveBoot, takeLiveBoot } from "./live-boot";
import type { DeliveryLiveView } from "./types";

// The page's head opens the live socket and subscribes the views of its route's first screen as
// the document is parsed (dispatch://INFRA-2918, T33), and hands the socket, its subscriptions and
// every frame that came on it to the page's own live socket as the page starts (`takeLiveBoot`).

let sockets: FakeLiveSockets;
beforeEach(() => {
  sockets = installFakeLiveSockets();
});
afterEach(() => {
  takeLiveBoot();
  sockets.restore();
});

const VIEWS: DeliveryLiveView[] = [
  { kind: "evals", project: "ACME", query: "kind=delivery&limit=200", window: { preset: 28 } },
  { kind: "legion-read", project: "ACME" },
];

test("the head subscribes each view as its socket opens, and hands the socket over with every frame that came", () => {
  startLiveBoot(VIEWS);
  expect(sockets.sockets).toHaveLength(1);
  const socket = sockets.latest();
  const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  expect(socket.url).toBe(`${protocol}//${window.location.host}/ws/live`);
  expect(socket.sent).toEqual([]);

  socket.open();
  expect(socket.sent).toEqual([
    { sub: "h1", type: "subscribe", view: VIEWS[0] },
    { sub: "h2", type: "subscribe", view: VIEWS[1] },
  ]);
  const snapshot = snapshotFrame("h1", evalsAnswer([]));
  const refusal = errorFrame("h2", "LEGION_NOT_CONFIGURED", "no daemon");
  socket.receive(snapshot);
  socket.receive(refusal);

  const boot = takeLiveBoot();
  expect(boot?.socket).toBe(socket as unknown as WebSocket);
  expect(boot?.sent).toBe(true);
  expect(boot?.subs).toEqual([
    { sub: "h1", view: VIEWS[0] },
    { sub: "h2", view: VIEWS[1] },
  ]);
  expect(boot?.frames.map((data) => JSON.parse(String(data)))).toEqual([snapshot, refusal]);

  // From here on the page's own listeners hear the socket: the head keeps no later frame and
  // hands nothing over again.
  socket.receive(snapshotFrame("h2", evalsAnswer([])));
  expect(boot?.frames).toHaveLength(2);
  expect(takeLiveBoot()).toBeNull();
});

test("a socket the head has not seen open is handed over with nothing sent, and the head sends nothing once it opens", () => {
  startLiveBoot(VIEWS);
  const boot = takeLiveBoot();
  expect(boot?.sent).toBe(false);
  expect(boot?.frames).toEqual([]);
  sockets.latest().open();
  expect(sockets.latest().sent).toEqual([]);
});

test("a socket that ended before the page took it over, as one whose reader has not signed in does, is handed over as none", () => {
  startLiveBoot(VIEWS);
  sockets.latest().drop(1008);
  expect(takeLiveBoot()).toBeNull();

  // A browser that reports the failed handshake as an error alone, with no close yet.
  startLiveBoot(VIEWS);
  sockets.latest().fail();
  expect(takeLiveBoot()).toBeNull();
});

test("the head opens no socket for no view, and has nothing to hand over", () => {
  startLiveBoot([]);
  expect(sockets.sockets).toHaveLength(0);
  expect(takeLiveBoot()).toBeNull();
});
