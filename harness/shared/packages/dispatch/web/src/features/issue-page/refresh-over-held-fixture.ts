import { expect } from "bun:test";
import type { QueryClient, QueryKey } from "@tanstack/react-query";
import { act, screen } from "@testing-library/react";

import { CONTROL_LABELS } from "./page-words";

export interface RefreshOverHeld {
  readonly client: QueryClient;
  readonly queryKey: QueryKey;
  readonly failNextFetch?: () => void;
  readonly refresh: () => Promise<unknown>;
  readonly refreshFailed?: () => void;
  readonly held: string;
  readonly stillDrawn: () => void;
}

export async function failRefreshOverHeld(read: RefreshOverHeld): Promise<void> {
  read.failNextFetch?.();
  await act(async () => {
    await read.refresh();
  });
  expect(
    read.client.getQueryState(read.queryKey)?.status,
    `the refresh over ${read.held} did not fail`
  ).toBe("error");
  read.refreshFailed?.();
  expect(
    screen.queryByRole("alert"),
    `a failed refresh said a failure over ${read.held}`
  ).toBeNull();
  expect(screen.queryByRole("button", { name: CONTROL_LABELS.retry })).toBeNull();
  read.stillDrawn();
  read.failNextFetch?.();
  await act(async () => {
    await read.client.resetQueries({ queryKey: read.queryKey });
  });
}
