import { test } from "@playwright/test";

import type { FakeModelRequest, FakeModelRequests, FakeModelRule } from "./fake-model";
import { harnessPorts } from "./harness-ports";

const usesFakeModel = !process.env.PLAYWRIGHT_BASE_URL;

function fixtureURL(path: string): string {
  return `http://127.0.0.1:${harnessPorts().fakeModel.port}${path}`;
}

async function fixtureWrite(path: string, body: unknown): Promise<void> {
  const response = await fetch(fixtureURL(path), {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json" },
    method: "PUT",
  });
  if (!response.ok) {
    throw new Error(`fake model ${path}: ${response.status} ${await response.text()}`);
  }
}

export async function setModelRules(rules: readonly FakeModelRule[]): Promise<void> {
  test.skip(!usesFakeModel, "a deployed run starts no stand-in model");
  await fixtureWrite("/__fixture/rules", rules);
}

export async function modelRequests(): Promise<readonly FakeModelRequest[]> {
  const response = await fetch(fixtureURL("/__fixture/requests"));
  if (!response.ok) {
    throw new Error(`fake model /__fixture/requests: ${response.status}`);
  }
  return ((await response.json()) as FakeModelRequests).requests;
}

export async function forgetModelRequests(): Promise<void> {
  await fixtureWrite("/__fixture/requests", {});
}

export async function releaseModelCalls(wait?: {
  key: string;
  signal: AbortSignal;
}): Promise<number> {
  const query = wait === undefined ? "" : `?${new URLSearchParams({ key: wait.key })}`;
  const response = await fetch(fixtureURL(`/__fixture/release${query}`), {
    method: "PUT",
    signal: wait?.signal,
  });
  if (!response.ok) {
    throw new Error(`fake model /__fixture/release: ${response.status} ${await response.text()}`);
  }
  return ((await response.json()) as { released: number }).released;
}

export async function resetFakeModel(): Promise<void> {
  if (!usesFakeModel) return;
  await fixtureWrite("/__fixture/reset", {});
}
