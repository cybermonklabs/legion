import { request, test } from "@playwright/test";

import type { FakeDecisionRequests, FakeDecisions } from "./fake-decider";
import { usesFakeDecisions } from "./harness-decisions";
import { harnessPorts } from "./harness-ports";

async function fixtureWrite(path: string, body: unknown): Promise<void> {
  const context = await request.newContext({ ignoreHTTPSErrors: true });
  try {
    const response = await context.put(
      `https://127.0.0.1:${harnessPorts().fakeDecider.port}${path}`,
      { data: body }
    );
    if (!response.ok()) {
      throw new Error(
        `stand-in decision model ${path}: ${response.status()} ${await response.text()}`
      );
    }
  } finally {
    await context.dispose();
  }
}

export async function setDecisions(decisions: FakeDecisions): Promise<void> {
  test.skip(
    !usesFakeDecisions,
    "this run's server decides with no stand-in decision model (DISPATCH_E2E_DECISIONS=fake)"
  );
  await fixtureWrite("/__fixture/decisions", decisions);
}

export async function deciderRequests(): Promise<number> {
  const context = await request.newContext({ ignoreHTTPSErrors: true });
  try {
    const response = await context.get(
      `https://127.0.0.1:${harnessPorts().fakeDecider.port}/__fixture/requests`
    );
    if (!response.ok()) {
      throw new Error(`stand-in decision model /__fixture/requests: ${response.status()}`);
    }
    return ((await response.json()) as FakeDecisionRequests).count;
  } finally {
    await context.dispose();
  }
}

export async function resetFakeDecider(): Promise<void> {
  if (!usesFakeDecisions) return;
  await fixtureWrite("/__fixture/reset", {});
}
