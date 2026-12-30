import { expect } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { screen, within } from "@testing-library/react";

import { ApiError, NetworkError } from "../api/client";
import { tick } from "./fake-clock";
import { refusedBeforeKey } from "./refused-before-key";
import { stopTheLateWrite } from "./stop-late-write";
import { userOnFakeClock } from "./user";

const DENIED = "You may not do this";
const CLOSED = "This issue is closed now";

const ENDS = {
  denied: () => new ApiError(403, { code: "FORBIDDEN", error: DENIED }),
  final: () => new ApiError(409, { code: "ISSUE_CLOSED", error: CLOSED }),
  refused: refusedBeforeKey,
  stopped: () => new NetworkError("/", new TypeError("lost")),
} as const;

type KeptStep = readonly ["page" | "pending", keyof typeof ENDS];

export interface KeptOrder {
  readonly order: string;
  readonly steps: readonly KeptStep[];
}

export const PENDING_ORDERS: readonly KeptOrder[] = [
  {
    order: "Pending changes alone",
    steps: [
      ["pending", "refused"],
      ["pending", "refused"],
      ["pending", "stopped"],
      ["pending", "refused"],
      ["pending", "final"],
    ],
  },
  {
    order: "Pending changes alone, with a verdict first",
    steps: [
      ["pending", "denied"],
      ["pending", "denied"],
      ["pending", "stopped"],
      ["pending", "final"],
    ],
  },
];

export const ORDERS_WITHOUT_KEY: readonly KeptOrder[] = [
  {
    order: "Pending changes first",
    steps: [
      ["pending", "refused"],
      ["page", "refused"],
      ["pending", "refused"],
      ["pending", "refused"],
      ["pending", "stopped"],
      ["page", "refused"],
      ["page", "stopped"],
      ["pending", "refused"],
      ["page", "final"],
    ],
  },
  {
    order: "the page first",
    steps: [
      ["page", "refused"],
      ["pending", "refused"],
      ["pending", "stopped"],
      ["page", "refused"],
      ["pending", "final"],
    ],
  },
];

export const KEPT_ORDERS: readonly KeptOrder[] = [
  ...ORDERS_WITHOUT_KEY,
  {
    order: "Pending changes first, with a verdict",
    steps: [
      ["pending", "denied"],
      ["page", "denied"],
      ["pending", "denied"],
      ["page", "stopped"],
      ["pending", "final"],
    ],
  },
  {
    order: "the page first, with a verdict",
    steps: [
      ["page", "denied"],
      ["pending", "denied"],
      ["pending", "stopped"],
      ["page", "final"],
    ],
  },
];

const lastAnswerOf = (text: string) => /Dispatch's last answer: "([^"]*)"/.exec(text)?.[1];

export async function walkKeptRefusals({
  client,
  doubt,
  place,
  retriesOnPage = true,
  sent,
  steps,
  stopped = doubt,
  toldAloud = true,
}: {
  readonly client: QueryClient;
  readonly doubt: string;
  readonly place: () => HTMLElement | null;
  readonly retriesOnPage?: boolean;
  readonly sent: {
    readonly mock: { readonly calls: readonly unknown[] };
    readonly mockImplementation: (answer: () => Promise<never>) => unknown;
  };
  readonly steps: readonly KeptStep[];
  readonly stopped?: string;
  readonly toldAloud?: boolean;
}): Promise<void> {
  const pending = () => screen.getByTestId("pending-writes");
  const page = () => place() as HTMLElement;
  const retryIn = (part: HTMLElement) => within(part).queryByRole("button", { name: "Retry" });
  const user = userOnFakeClock();
  let openForGood = false;
  for (const [index, [from, end]] of steps.entries()) {
    const step = `step ${index + 1}, a Retry of ${from} that was ${end}`;
    const calls = sent.mock.calls.length;
    const answer = ENDS[end]();
    sent.mockImplementation(() => Promise.reject(answer));
    const retry = retryIn(from === "page" ? page() : pending());
    expect(retry, step).not.toBeNull();
    await user.click(retry as HTMLElement);
    if (end === "stopped") await stopTheLateWrite(client);
    else await tick(0);
    expect(sent.mock.calls.length, step).toBeGreaterThan(calls);
    if (end === "refused") openForGood = true;
    const unsure = openForGood || end === "stopped";

    const said = page().textContent ?? "";
    const listed = within(pending()).getByRole("listitem").textContent ?? "";
    if (end === "stopped") {
      expect(said, step).toContain(stopped);
    } else {
      expect(said, step).toContain(answer.message);
      if (unsure) expect(said, step).toContain(`${doubt} Dispatch's last answer: `);
      else expect(said, step).not.toContain(doubt);
      expect(listed, step).toContain(answer.message);
    }
    expect(listed.includes("it may have been"), step).toBe(unsure);
    expect(lastAnswerOf(listed), step).toBe(lastAnswerOf(said));
    expect(retryIn(pending()) === null, step).toBe(end === "final");
    if (retriesOnPage) expect(retryIn(page()) === null, step).toBe(end === "final");
    else expect(said, step).not.toContain("With a Retry");
    if (toldAloud) {
      const alerts = page().parentElement?.querySelectorAll('[role="alert"]') ?? [];
      expect(alerts.length, step).toBe(from === "page" ? 1 : 0);
    }
  }
  await user.click(within(pending()).getByRole("button", { name: "Discard" }));
  await tick(0);
  expect(screen.queryByTestId("pending-writes")).toBeNull();
  const left = place()?.textContent ?? "";
  expect(left, "after Discard").not.toContain(doubt);
  expect(left, "after Discard").not.toContain(CLOSED);
}
