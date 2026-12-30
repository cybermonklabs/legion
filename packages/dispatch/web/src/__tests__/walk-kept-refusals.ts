import { expect } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { screen, within } from "@testing-library/react";

import { NetworkError } from "../api/client";
import { tick } from "./fake-clock";
import { refusedBeforeKey } from "./refused-before-key";
import { stopTheLateWrite } from "./stop-late-write";
import { userOnFakeClock } from "./user";

const REFUSED = ` Dispatch's last answer: "This attempt was forbidden".`;

const EVERYWHERE = [
  ["pending", "refused"],
  ["page", "refused"],
  ["pending", "refused"],
  ["pending", "refused"],
  ["pending", "stopped"],
  ["page", "refused"],
  ["page", "stopped"],
  ["pending", "refused"],
] as const;

export async function walkKeptRefusals({
  client,
  doubt,
  place,
  sent,
  steps = EVERYWHERE,
  stopped = doubt,
  toldAloud = true,
}: {
  readonly client: QueryClient;
  readonly doubt: string;
  readonly place: () => HTMLElement;
  readonly sent: {
    readonly mock: { readonly calls: readonly unknown[] };
    readonly mockImplementation: (answer: () => Promise<never>) => unknown;
  };
  readonly steps?: readonly (readonly ["page" | "pending", "refused" | "stopped"])[];
  readonly stopped?: string;
  readonly toldAloud?: boolean;
}): Promise<void> {
  const pending = () => screen.getByTestId("pending-writes");
  const user = userOnFakeClock();
  for (const [index, [from, end]] of steps.entries()) {
    const step = `step ${index + 1}, a Retry of ${from} that was ${end}`;
    const calls = sent.mock.calls.length;
    sent.mockImplementation(() =>
      Promise.reject(
        end === "refused" ? refusedBeforeKey() : new NetworkError("/", new TypeError("lost"))
      )
    );
    const part = from === "page" ? place() : pending();
    await user.click(within(part).getByRole("button", { name: "Retry" }));
    if (end === "stopped") await stopTheLateWrite(client);
    else await tick(0);
    expect(sent.mock.calls.length, step).toBeGreaterThan(calls);
    const said = place().textContent ?? "";
    expect(said, step).toContain(end === "refused" ? doubt + REFUSED : stopped);
    if (end === "stopped") expect(said, step).not.toContain(REFUSED);
    expect(pending().textContent, step).toContain("it may have been");
    if (toldAloud) {
      const alerts = place().parentElement?.querySelectorAll('[role="alert"]') ?? [];
      expect(alerts.length, step).toBe(from === "page" ? 1 : 0);
    }
  }
}

export const FROM_PENDING = [
  ["pending", "refused"],
  ["pending", "refused"],
  ["pending", "stopped"],
  ["pending", "refused"],
] as const;
