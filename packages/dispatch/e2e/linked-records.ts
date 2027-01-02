import type { Page, Response } from "@playwright/test";

import { apiPath } from "./api-path";

export function linkedIssueKeys(read: URL): string[] {
  return apiPath(read.pathname) === "issues" ? read.searchParams.getAll("key") : [];
}

export function readsLinkedIssue(key: string): (read: URL) => boolean {
  return (read) => linkedIssueKeys(read).includes(key);
}

export function missingIssueAnswered(page: Page, key: string): Promise<Response> {
  return page.waitForResponse(async (response) => {
    if (!readsLinkedIssue(key)(new URL(response.url())) || !response.ok()) return false;
    const { items }: { readonly items: readonly { readonly key: string }[] } =
      await response.json();
    return items.every((row) => row.key !== key);
  });
}

export function readsLinkedDocument(key: string, address: string): (read: URL) => boolean {
  const reads = (read: URL): boolean =>
    apiPath(read.pathname) === `issues/${key}/artifacts` &&
    read.searchParams.get("slug") === address;
  return (read) =>
    apiPath(read.pathname) === "reference-reads"
      ? read.searchParams.getAll("read").some((member) => reads(new URL(member, read)))
      : reads(read);
}
