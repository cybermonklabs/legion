import {
  DISPATCH_WEB_BROWSER_HEADER,
  DISPATCH_WEB_BUILD_HEADER,
  DISPATCH_WEB_READ_HEADER,
  type DISPATCH_WEB_READS,
  DISPATCH_WEB_TAB_HEADER,
  LIVE_SOCKET_WEB_BUILD_PARAM,
  SOCKET_WEB_BROWSER_PARAM,
  SOCKET_WEB_TAB_PARAM,
} from "@legion/contracts/dispatch-api-limits";
import { uuidV4 } from "@legion/contracts/ids";

import { runningBuild, runningEntry } from "./build";

export type WebRead = (typeof DISPATCH_WEB_READS)[number];

export const WEB_BROWSER_KEY = "dispatch.web-browser";

const IDENTIFIER = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;

let mintedBrowser: string | undefined;
let tab: string | undefined;

function webBrowser(): string {
  try {
    const kept = window.localStorage.getItem(WEB_BROWSER_KEY);
    if (kept !== null && IDENTIFIER.test(kept)) return kept;
  } catch {}
  mintedBrowser ??= uuidV4();
  try {
    window.localStorage.setItem(WEB_BROWSER_KEY, mintedBrowser);
  } catch {}
  return mintedBrowser;
}

function webTab(): string {
  tab ??= uuidV4();
  return tab;
}

export function webRequestHeaders(read: WebRead): Record<string, string> {
  const build = runningEntry();
  return {
    ...(build === "" ? {} : { [DISPATCH_WEB_BUILD_HEADER]: build }),
    [DISPATCH_WEB_BROWSER_HEADER]: webBrowser(),
    [DISPATCH_WEB_TAB_HEADER]: webTab(),
    [DISPATCH_WEB_READ_HEADER]: read,
  };
}

export function webSocketParameters(): Record<string, string> {
  const build = runningBuild();
  return {
    ...(build === "" ? {} : { [LIVE_SOCKET_WEB_BUILD_PARAM]: build }),
    [SOCKET_WEB_BROWSER_PARAM]: webBrowser(),
    [SOCKET_WEB_TAB_PARAM]: webTab(),
  };
}

export function resetWebIdentity(): void {
  mintedBrowser = undefined;
  tab = undefined;
}
