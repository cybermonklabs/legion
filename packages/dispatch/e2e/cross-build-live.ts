import { LIVE_SOCKET_WEB_BUILD_PARAM } from "@legion/contracts";

import type { LiveServerFrame } from "../web/src/api/types";
import { baseUrl } from "./api";
import { harnessPorts } from "./harness-ports";
import { type LiveSocketHandshakes, probeLiveSocketUpgrade } from "./live-socket-watch";
import { type BrowserContext, expect } from "./test";

export async function expectBuildlessPageRefused(
  context: BrowserContext,
  handshakes: LiveSocketHandshakes,
  received: readonly LiveServerFrame[]
): Promise<void> {
  await expect
    .poll(() => handshakes.attempts.some((attempt) => attempt.status === 101 && attempt.closed), {
      message: "the proxy accepted and then closed the historical page's live socket",
    })
    .toBe(true);
  expect(
    handshakes.attempts.every(
      (attempt) => !new URL(attempt.url).searchParams.has(LIVE_SOCKET_WEB_BUILD_PARAM)
    )
  ).toBe(true);
  expect(
    handshakes.attempts.every((attempt) => attempt.status === undefined || attempt.status === 101)
  ).toBe(true);

  const attempted = handshakes.attempts[0];
  if (attempted === undefined) throw new Error("the historical page attempted no /ws/live");
  const attemptedUrl = new URL(attempted.url);
  const backend = new URL(
    `${attemptedUrl.pathname}${attemptedUrl.search}`,
    `http://127.0.0.1:${harnessPorts().dispatchA.port}`
  );
  const cookies = await context.cookies(baseUrl);
  const origin = new URL(baseUrl);
  const refusal = await probeLiveSocketUpgrade(backend, {
    Cookie: cookies.map(({ name, value }) => `${name}=${value}`).join("; "),
    Host: origin.host,
    Origin: origin.origin,
  });
  expect(refusal.status, "Dispatch A refused the page's actual buildless upgrade URL").toBe(400);
  expect(JSON.parse(refusal.body) as { code: string }).toMatchObject({
    code: "WEB_BUILD_REQUIRED",
  });
  expect(received, "the historical page received no live frames").toEqual([]);
}
