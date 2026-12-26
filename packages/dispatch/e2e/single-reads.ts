import type { Page, Response } from "@playwright/test";

const READ_SEVERAL = /^\/api\/v\d+\/reference-reads$/;

export function readsOf(url: URL): URL[] {
  if (!READ_SEVERAL.test(url.pathname)) return [url];
  return url.searchParams.getAll("read").map((read) => new URL(read, url));
}

function field(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
}

async function membersOf(response: Response): Promise<{ read: string; status: unknown }[]> {
  let answer: unknown;
  try {
    answer = await response.json();
  } catch {
    return [];
  }
  const items = field(answer, "items");
  if (!Array.isArray(items)) return [];
  return items.flatMap((item: unknown) => {
    const read = field(item, "read");
    return typeof read === "string" ? [{ read, status: field(item, "status") }] : [];
  });
}

export async function answeredReads(
  response: Response
): Promise<{ path: string; status: number | null }[]> {
  const url = new URL(response.url());
  if (!READ_SEVERAL.test(url.pathname)) {
    return [{ path: `${url.pathname}${url.search}`, status: response.status() }];
  }
  return (await membersOf(response)).map((member) => {
    const read = new URL(member.read, url);
    return {
      path: `${read.pathname}${read.search}`,
      status: typeof member.status === "number" ? member.status : null,
    };
  });
}

export interface HeldReads {
  readonly requested: Promise<void>;
  release(): void;
}

export async function holdReads(page: Page, matches: (read: URL) => boolean): Promise<HeldReads> {
  const released = Promise.withResolvers<void>();
  const requested = Promise.withResolvers<void>();
  await page.route(
    (url) => readsOf(url).some(matches),
    async (route) => {
      requested.resolve();
      await released.promise;
      await route.continue();
    }
  );
  return { release: released.resolve, requested: requested.promise };
}

export function readAnswered(
  page: Page,
  matches: (read: URL) => boolean,
  status: number
): Promise<Response> {
  return page.waitForResponse(async (response) => {
    const url = new URL(response.url());
    if (!readsOf(url).some(matches)) return false;
    if (!READ_SEVERAL.test(url.pathname)) return response.status() === status;
    return (await membersOf(response)).some(
      (member) => member.status === status && matches(new URL(member.read, url))
    );
  });
}
