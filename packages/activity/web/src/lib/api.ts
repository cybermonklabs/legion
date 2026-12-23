import { useQuery } from "@tanstack/react-query";
import type { Tree } from "../../../shared/types";

export async function api<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await fetch(path, {
    ...init,
    headers: { Accept: "application/json", ...init?.headers },
  });
  const body = await response.json();
  if (!response.ok)
    throw new Error(typeof body.error === "string" ? body.error : "Could not load this view.");
  return body as T;
}

export function scopeParams(root: string, related?: readonly string[]) {
  const params = new URLSearchParams({ root });
  if (related) params.set("related", related.join(","));
  return params;
}

export function useTree(rootKey: string, related?: readonly string[]) {
  return useQuery({
    queryKey: ["tree", rootKey, related],
    queryFn: ({ signal }) => api<Tree>(`/api/tree?${scopeParams(rootKey, related)}`, { signal }),
  });
}
