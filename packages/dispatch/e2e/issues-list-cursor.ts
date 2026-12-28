import type { APIRequestContext, Page, Response } from "@playwright/test";
import { baseUrl } from "./api";
import { expect } from "./test";

export const PAGE_LIMIT = 100;

export interface IssuePage {
  items:
    | {
        key: string;
        parent?: string | null;
        ancestors?: string[] | null;
        ancestor_path?: string[] | null;
      }[]
    | null;
  total: number;
  limit: number;
  offset: number;
  next_cursor: string | null;
}

export async function enableIssuesAcross(page: Page): Promise<void> {
  await page.goto("/settings");
  await page
    .getByRole("region", { name: "Preview" })
    .getByRole("checkbox", { exact: true, name: "Issues across projects" })
    .check();
}

export function isIssuesRead(response: Response): boolean {
  return (
    response.request().method() === "GET" && new URL(response.url()).pathname === "/api/v2/issues"
  );
}

export function issuePageParams(filters: URLSearchParams, cursor?: string): URLSearchParams {
  const query = new URLSearchParams(filters);
  query.set("limit", String(PAGE_LIMIT));
  if (cursor === undefined) query.set("offset", "0");
  else query.set("cursor", cursor);
  return query;
}

export function expectPage(page: IssuePage, expected: readonly string[], depth: number): void {
  const rows = expected.slice(depth, depth + PAGE_LIMIT);
  expect(page.total).toBe(expected.length);
  expect(page.limit).toBe(PAGE_LIMIT);
  expect((page.items ?? []).map(({ key }) => key)).toEqual(rows);
  if (depth + rows.length === expected.length) {
    expect(page.next_cursor).toBeNull();
  } else {
    expect(page.next_cursor).toEqual(expect.any(String));
    expect(page.next_cursor).not.toBe("");
  }
}

export async function readIssueKeys(
  request: APIRequestContext,
  filters: URLSearchParams
): Promise<string[]> {
  const keys: string[] = [];
  const cursors = new Set<string>();
  let cursor: string | undefined;
  let total: number | undefined;
  do {
    const query = issuePageParams(filters, cursor);
    const response = await request.get(`${baseUrl}/api/v2/issues?${query}`);
    const text = await response.text();
    expect(response.status(), text).toBe(200);
    const answer = JSON.parse(text) as IssuePage;
    total ??= answer.total;
    expect(answer.total).toBe(total);
    expect(answer.limit).toBe(PAGE_LIMIT);
    const pageKeys = (answer.items ?? []).map(({ key }) => key);
    expect(pageKeys).toHaveLength(Math.min(PAGE_LIMIT, total - keys.length));
    keys.push(...pageKeys);
    if (keys.length === total) {
      expect(answer.next_cursor).toBeNull();
      return keys;
    }
    expect(typeof answer.next_cursor).toBe("string");
    if (!answer.next_cursor || cursors.has(answer.next_cursor)) {
      throw new Error(`Cursor repeated or missing after ${keys.length} of ${total} rows`);
    }
    cursors.add(answer.next_cursor);
    cursor = answer.next_cursor;
  } while (cursor !== undefined);
  throw new Error("The cursor walk did not reach a terminal page");
}
