import { type APIRequestContext, expect } from "@playwright/test";

import { routeUrl } from "../../web/src/api/paths";
import type { AgentMessageV2 } from "../../web/src/api/types";
import {
  byId,
  type PageAt,
  pageReadOf,
  readWhole,
  type WholePage,
} from "../../web/src/api/whole-list";

export function input(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`Set ${name} from envoy-session-delivery.sh --serve`);
  return value;
}

export const origin = new URL(input("SEND_ROW_ORIGIN"));
if (origin.protocol !== "http:" || origin.hostname !== "127.0.0.1") {
  throw new Error("SEND_ROW_ORIGIN must name the loopback Dispatch stack");
}

export const contextOptions = {
  extraHTTPHeaders: { "X-Dispatch-User": "live-delivery" },
  viewport: { height: 950, width: 1280 },
};

/** Every conversation of `session`, every page of `GET /api/v2/agents/{session_id}/messages`,
 *  read as the live view's client reads them (`listAgentMessages`, web/src/api/client.ts): by key,
 *  each page at the present, since a reply the session stores moves its thread to the front while
 *  the pages are read. Each conversation is its root message's own fields with its `replies`. */
export async function readConversations(
  request: APIRequestContext,
  session: string
): Promise<readonly AgentMessageV2[]> {
  const { items } = await readWhole<AgentMessageV2, WholePage<AgentMessageV2>>(
    async (at: PageAt) => {
      const url = new URL(
        routeUrl("/api/v2/agents/{session_id}/messages", { session_id: session }, at),
        origin
      ).href;
      const response = await request.get(url);
      await expect(response, `GET ${url}`).toBeOK();
      const page: WholePage<AgentMessageV2> = await response.json();
      return pageReadOf(new Headers(response.headers()), page);
    },
    byId
  );
  return items;
}
