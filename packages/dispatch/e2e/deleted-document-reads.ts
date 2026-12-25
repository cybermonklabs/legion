import { type HeldRequests, holdRequests } from "./held-press";
import type { Page } from "./test";

export function holdDocumentInventory(
  page: Page,
  { id, key }: { id: string; key: string }
): Promise<HeldRequests> {
  // The removal event must not replace the mounted editor before its admission handles the text read.
  return holdRequests(
    page,
    "GET",
    new RegExp(`/api/v1/(?:issues/${key}(?:/artifacts(?:/[^/?]+)?)?|artifacts/${id})(?:\\?|$)`, "u")
  );
}
