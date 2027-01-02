import type { Page } from "@playwright/test";

import {
  SERVER_PROCESSES_READ,
  serverProcesses,
} from "../../../web/src/__tests__/server-processes";
import { answerTo, type LiveClientFrame } from "../../fake/live";
import { isLiveSocketUrl } from "../../live-socket-watch";

export async function answerTheBuildPoll(page: Page, origin = ""): Promise<void> {
  await page.route(`${origin}${SERVER_PROCESSES_READ}`, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    const entry = await page.evaluate(() => {
      const script = document.querySelector<HTMLScriptElement>('script[src^="/assets/"]');
      return script === null ? "" : new URL(script.src).pathname;
    });
    await route.fulfill({ json: serverProcesses(entry) });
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
