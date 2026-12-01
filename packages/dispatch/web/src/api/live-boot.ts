// The live socket the page's head opens (dispatch://INFRA-2918). A page of a route whose first
// screen reads live views (the Evals tab's, `features/evals/firstPaintViews.ts`) opens its live
// socket and subscribes those views from a script in its head, which runs as the document is
// parsed, so Dispatch reads them while the page's scripts load rather than once its shell has
// mounted. The head keeps each frame Dispatch sends until the page's own live socket starts
// (`adoptLiveBoot`, `live-socket.ts`), which takes the socket, the subscriptions and those frames
// over, so the page asks for nothing twice and loses no frame. Nothing here imports React, the query
// cache or the page's code: the head script, `src/head.ts`, reaches this module through
// `features/evals/firstPaintViews.ts`, and `web/vite.config.ts` (`headScript`) bundles it with
// every module it imports and writes it into the head whole.
import { LIVE_SOCKET_WEB_BUILD_PARAM } from "@legion/contracts";

import type { DeliveryLiveView, LiveSubscribe } from "./types";

/** WebSocket's OPEN state: a socket past it is closing or closed. Named here rather than read off
 *  `WebSocket`, which a unit test's stand-in socket does not carry. */
const OPEN = 1;

/** The live route on this page's own origin, as `features/doc/connection.ts`'s `wsUrl` builds the
 *  document socket's, naming `build` where it is one (`LIVE_SOCKET_WEB_BUILD_PARAM`). The head
 *  opens its socket before the page's entry chunk is in the document, so it names no build; the
 *  page's socket names the page's build on every socket it opens (`runningBuild`), the first
 *  reconnect of an adopted head socket among them. */
export function liveSocketUrl(build = ""): string {
  const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  const query =
    build === "" ? "" : `?${new URLSearchParams({ [LIVE_SOCKET_WEB_BUILD_PARAM]: build })}`;
  return `${protocol}//${window.location.host}/ws/live${query}`;
}

/** One subscription the head sent: its sub, which the page's own socket never gives one (`s<n>`),
 *  and its view. */
interface BootSubscription {
  readonly sub: string;
  readonly view: DeliveryLiveView;
}

/** What the head hands the page's live socket. */
export interface LiveBoot {
  readonly socket: WebSocket;
  readonly subs: readonly BootSubscription[];
  /** Whether the head sent its subscribes, which it does as the socket opens: until then the
   *  page's socket answers the open itself and sends them. */
  readonly sent: boolean;
  /** Each frame's data, in the order the frames arrived. */
  readonly frames: readonly unknown[];
}

declare global {
  interface Window {
    /** The head's live socket, until the page takes it over (`takeLiveBoot`). */
    __dispatchLiveBoot?: { readonly take: () => LiveBoot | null };
  }
}

/** Opens the page's live socket and subscribes `views` once it opens, keeping every frame that
 *  arrives until the page takes the socket over (`takeLiveBoot`). A socket that ends before then,
 *  as one whose reader has not signed in does, is handed over as none: the page's socket opens its
 *  own. Nothing is opened for no view. */
export function startLiveBoot(views: readonly DeliveryLiveView[]): void {
  if (views.length === 0) return;
  const socket = new WebSocket(liveSocketUrl());
  const subs = views.map((view, index) => ({ sub: `h${index + 1}`, view }));
  const frames: unknown[] = [];
  let sent = false;
  let ended = false;
  const onOpen = () => {
    for (const { sub, view } of subs) {
      const frame: LiveSubscribe = { type: "subscribe", sub, view };
      socket.send(JSON.stringify(frame));
    }
    sent = true;
  };
  const onMessage = (event: MessageEvent) => {
    frames.push(event.data);
  };
  const onEnd = () => {
    ended = true;
  };
  socket.addEventListener("open", onOpen);
  socket.addEventListener("message", onMessage);
  socket.addEventListener("error", onEnd);
  socket.addEventListener("close", onEnd);
  window.__dispatchLiveBoot = {
    take: () => {
      // From here on the page's own listeners hear every event: removed and added in one task,
      // no frame falls between them.
      socket.removeEventListener("open", onOpen);
      socket.removeEventListener("message", onMessage);
      socket.removeEventListener("error", onEnd);
      socket.removeEventListener("close", onEnd);
      return ended || socket.readyState > OPEN ? null : { frames, sent, socket, subs };
    },
  };
}

/** The head's live socket (`startLiveBoot`), taken over: null where the head opened none, where it
 *  has ended, and at every call after the first. */
export function takeLiveBoot(): LiveBoot | null {
  const boot = window.__dispatchLiveBoot;
  if (boot === undefined) return null;
  window.__dispatchLiveBoot = undefined;
  return boot.take();
}
