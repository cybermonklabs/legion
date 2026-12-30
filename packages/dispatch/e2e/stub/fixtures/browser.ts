import type { Page } from "@playwright/test";

import { isLiveSocketUrl } from "../../live-socket-watch";
import { answerTo, type LiveClientFrame } from "../live-frames";

export async function answerTheBuildPoll(page: Page, origin: string): Promise<void> {
  await page.route(`${origin}/api/v1/dashboard/builds`, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    const entry = await page.evaluate(() => {
      const script = document.querySelector<HTMLScriptElement>('script[src^="/assets/"]');
      return script === null ? "" : new URL(script.src).pathname;
    });
    await route.fulfill({ json: { live: [entry], serving: entry } });
  });
}

export async function answerTheLiveSocket(page: Page): Promise<void> {
  await page.routeWebSocket(isLiveSocketUrl, (socket) => {
    socket.onMessage((sent) => {
      if (typeof sent !== "string") return;
      let frame: LiveClientFrame;
      try {
        frame = JSON.parse(sent) as LiveClientFrame;
      } catch {
        return;
      }
      const answer = answerTo(frame);
      if (answer !== undefined) socket.send(JSON.stringify(answer));
    });
  });
}
