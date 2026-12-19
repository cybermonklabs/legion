/** A broadcast Dispatch refuses, for the real-stack rows that read how the Agents page shows a
 *  refused send. It answers an API route itself, so it lives apart from `agents.ts`, which
 *  stubbed spec files import: only real-stack spec files import this module. */
import type { Page } from "@playwright/test";

/** The reason `refuseBroadcasts` gives, which a refused row shows after `Could not send to N
 *  agents: `. */
export const BROADCAST_REFUSED = "no selected session can receive this message";

/** Refuses every broadcast POST as Dispatch does one no selected session can receive (400
 *  `BROADCAST_EMPTY`), until `allow()`. A broadcast tries a failed fetch, a 5xx or a 429 again
 *  under its key until Dispatch answers, so a refusal is a 4xx of Dispatch's own. The selected
 *  sessions stay live, so the page's 15 s agent poll cannot empty the list mid-row. */
export async function refuseBroadcasts(page: Page): Promise<{ allow: () => void }> {
  let refusing = true;
  await page.route("**/api/v1/broadcasts", (route) =>
    refusing && route.request().method() === "POST"
      ? route.fulfill({
          body: JSON.stringify({ code: "BROADCAST_EMPTY", error: BROADCAST_REFUSED }),
          contentType: "application/json",
          status: 400,
        })
      : route.fallback()
  );
  return {
    allow: () => {
      refusing = false;
    },
  };
}
