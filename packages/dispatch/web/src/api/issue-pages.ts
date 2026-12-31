import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import type { IssueSummary, IssueSummaryPage } from "./types";

export const ISSUE_PAGE_ROWS = 200;

const ISSUE_PAGES_IN_FLIGHT = 4;
let pagesOut = 0;
const waiting: (() => void)[] = [];

async function withPageSlot(read: () => Promise<IssueSummaryPage>): Promise<IssueSummaryPage> {
  if (pagesOut < ISSUE_PAGES_IN_FLIGHT) {
    pagesOut += 1;
  } else {
    const place = Promise.withResolvers<void>();
    waiting.push(place.resolve);
    await place.promise;
  }
  try {
    return await read();
  } finally {
    const next = waiting.shift();
    if (next === undefined) pagesOut -= 1;
    else next();
  }
}

export async function everyIssue(
  readPage: (page: { limit: number; offset: number }) => Promise<IssueSummaryPage>
): Promise<IssueSummary[]> {
  let failure: { error: unknown } | undefined;
  const read = (offset: number) =>
    withPageSlot(async () => {
      if (failure !== undefined) throw failure.error;
      try {
        return await readPage({ limit: MAX_ISSUE_PAGE_LIMIT, offset });
      } catch (error) {
        failure ??= { error };
        throw error;
      }
    });
  for (let attempt = 0; attempt < 3; attempt += 1) {
    const first = await read(0);
    const offsets: number[] = [];
    for (
      let offset = MAX_ISSUE_PAGE_LIMIT - 1;
      offset + 1 < first.total;
      offset += MAX_ISSUE_PAGE_LIMIT - 1
    ) {
      offsets.push(offset);
    }
    const pages = [first, ...(await Promise.all(offsets.map(read)))];
    const issues = new Map<string, IssueSummary>();
    for (const page of pages) {
      for (const issue of page.issues ?? []) issues.set(issue.key, issue);
    }
    const consistent = pages.every((page, index) => {
      if (page.total !== issues.size) return false;
      if (index === 0) return true;
      const before = pages[index - 1]?.issues?.at(-1);
      const after = page.issues?.[0];
      return (
        before !== undefined &&
        after !== undefined &&
        before.key === after.key &&
        before.status === after.status &&
        before.rank === after.rank
      );
    });
    if (consistent) return [...issues.values()];
  }
  throw new Error("The issues kept changing while they were read. Try again.");
}
