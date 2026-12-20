import type { Page, Response } from "@playwright/test";

/**
 * A page's reads named as single reads, however the page sends them. A surface that gathers its
 * reads - a document view (a document's editor, a past version, a priority's description) and
 * the margin's open asks, the surfaces `ReadTogether` and `MarginReadTogether` wrap
 * (`web/src/features/refs/reference-reads-together.ts`) - sends each one's single GET as a `read`
 * parameter of a read of several (`GET /api/v1/reference-reads`), whose answer holds one member
 * per read: the read as asked, and the status and body its single route answers. Every other
 * surface - the Conversation, the new issue page's outline, the Inbox's cards - sends the same
 * GET alone; a record both kinds draw on one page has one query, which may fetch it either way.
 * A row names the single read it holds or waits for, and the helpers here find it in either
 * request.
 */

const READ_SEVERAL = /^\/api\/v\d+\/reference-reads$/;

/** The single reads the request to `url` carries, each as a URL on its origin: every `read` of a
 *  read of several, else the request itself. */
function readsOf(url: URL): URL[] {
  if (!READ_SEVERAL.test(url.pathname)) return [url];
  return url.searchParams.getAll("read").map((read) => new URL(read, url));
}

function field(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
}

/** The members of a read of several's answer that name their read: the read as asked, and the
 *  status its single route answered. */
async function membersOf(response: Response): Promise<{ read: string; status: unknown }[]> {
  let answer: unknown;
  try {
    answer = await response.json();
  } catch {
    // A request the page dropped as it navigated away has no body and answered no read; a throw
    // here would end the caller's wait instead of skipping this response.
    return [];
  }
  const items = field(answer, "items");
  if (!Array.isArray(items)) return [];
  return items.flatMap((item: unknown) => {
    const read = field(item, "read");
    return typeof read === "string" ? [{ read, status: field(item, "status") }] : [];
  });
}

/** Reads of a page held unanswered until `release`. */
export interface HeldReads {
  /** Settles once the page has sent a request that carries a held read. */
  readonly requested: Promise<void>;
  /** Lets every held request go, and every later one. */
  release(): void;
}

/** Holds every request of `page` that carries a read `matches`, from now until `release`. A read
 *  of several is held whole, so the reads the page gathered beside the matching one wait too. */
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

/** The response that answers a read `matches` with `status`, once the page has it: the read's own
 *  response where it was sent alone, or a read of several whose member for it has that status. */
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
