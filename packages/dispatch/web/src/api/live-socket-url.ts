// The address of the page's live socket, in a module of its own that reads no DOM global, so the
// browser tests' Node code imports it as the app does.
import { LIVE_SOCKET_WEB_BUILD_PARAM } from "@legion/contracts/dispatch-api-limits";

/**
 * `GET /ws/live` on the origin of `location`, `wss:` under `https:` and `ws:` otherwise, naming
 * `build` in `LIVE_SOCKET_WEB_BUILD_PARAM` where it is not empty: a browser sets no header on a
 * websocket, so its address is where a page names its build to Dispatch. The app's socket
 * (`liveSocketUrl` in `live-socket.ts`) and the tab-work measure's observer page
 * (`e2e/tab-work/observer.ts`) both build their address here, so the two cannot drift.
 */
export function liveSocketAddress(
  location: { readonly host: string; readonly protocol: string },
  build: string
): string {
  const protocol = location.protocol === "https:" ? "wss:" : "ws:";
  const query =
    build === "" ? "" : `?${new URLSearchParams({ [LIVE_SOCKET_WEB_BUILD_PARAM]: build })}`;
  return `${protocol}//${location.host}/ws/live${query}`;
}
