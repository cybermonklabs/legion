import { useQuery } from "@tanstack/react-query";
import type { Tree } from "../../../shared/types";
import { translateApiTimestamps } from "../../../shared/wire-time";

class ActivityApiError extends Error {
  constructor(
    message: string,
    readonly retryable: boolean
  ) {
    super(message);
  }
}

export function activityRetry(failureCount: number, error: unknown) {
  return failureCount < 2 && error instanceof ActivityApiError && error.retryable;
}

export async function api<T>(path: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers);
  headers.set("Accept", "application/json");
  let response: Response;
  try {
    response = await fetch(path, { ...init, headers });
  } catch (error) {
    if (init?.signal?.aborted) throw error;
    throw new ActivityApiError("Could not reach Activity. Try again.", true);
  }
  const body = await response.json().catch(() => null);
  if (!response.ok) {
    const retryable = response.status >= 500 || response.status === 408 || response.status === 429;
    const message =
      typeof body?.message === "string"
        ? body.message
        : typeof body?.error === "string"
          ? body.error
          : "Activity could not load this view.";
    throw new ActivityApiError(message, retryable);
  }
  if (body === null)
    throw new ActivityApiError("Activity returned an unreadable answer. Try again.", true);
  return translateApiTimestamps(
    new URL(path, "https://activity.example.invalid").pathname,
    body,
    "decode"
  ) as T;
}

export function scopeParams(root: string, related?: readonly string[]) {
  const params = new URLSearchParams({ root });
  if (related) params.set("related", related.join(","));
  return params;
}

export function useTree(rootKey: string, related?: readonly string[], enabled = true) {
  return useQuery({
    queryKey: ["tree", rootKey, related],
    enabled,
    queryFn: ({ signal }) => api<Tree>(`/api/tree?${scopeParams(rootKey, related)}`, { signal }),
  });
}
