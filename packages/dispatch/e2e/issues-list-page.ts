import { baseUrl, createIssue, devSignInPath } from "./api";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import {
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Request,
  type Response,
} from "./test";
import type { Point } from "./touch";

export const viewport = { width: 1440, height: 900 };

export async function storedOrder(where: string): Promise<string[]> {
  const keys = await sql(
    `select string_agg(key, ',' order by rank, created_at, key collate "C") from issues ${where}`
  );
  return keys === "" ? [] : keys.split(",");
}

export const boardOrder = () => storedOrder("");
export const openOrder = () => storedOrder("where closed_at is null");

export async function storedRanks(keys: readonly string[]): Promise<string[]> {
  const named = keys.map((key) => `'${key}'`).join(", ");
  const ranks = await sql(
    `select string_agg(key || '=' || rank, ',' order by key collate "C") from issues where key in (${named})`
  );
  return ranks === "" ? [] : ranks.split(",");
}

export const among = (order: readonly string[], keys: readonly string[]) =>
  order.filter((key) => keys.includes(key));

export const rowsOf = (page: Page) =>
  page.getByRole("table", { name: "Issues across projects" }).locator("[data-issue-row]");
export const shownOn = (page: Page) => () =>
  rowsOf(page).evaluateAll((all) => all.map((row) => row.getAttribute("data-issue-row")));
export const summary = (page: Page) => page.getByText(/open issues? in board order/);

export const isListRead = (url: URL) => url.pathname === "/api/v2/issues";
export const isMoveOf = (key: string) => (request: Request) =>
  request.method() === "PATCH" && new URL(request.url()).pathname === `/api/v1/issues/${key}`;

export function itemKeys(body: string): unknown[] {
  const items: unknown = JSON.parse(body).items;
  return (Array.isArray(items) ? items : []).map((item: unknown) =>
    typeof item === "object" && item !== null && "key" in item ? item.key : null
  );
}

export async function signInOnNextStart(page: Page, login: string): Promise<void> {
  await page.route(
    "**/auth/start?*",
    async (route) => {
      const start = new URL(route.request().url());
      const dev = new URL(devSignInPath(login), start);
      dev.searchParams.set("next", start.searchParams.get("next") ?? "/");
      await route.fulfill({ headers: { location: dev.href }, status: 302 });
    },
    { times: 1 }
  );
}

export async function grabPoint(row: Locator): Promise<Point> {
  await row.scrollIntoViewIfNeeded();
  const point = await row.evaluate((element) => {
    const box = element.getBoundingClientRect();
    for (let step = 1; step < 24; step += 1) {
      const x = box.left + (box.width * step) / 24;
      const y = box.top + box.height / 2;
      const hit = document.elementFromPoint(x, y);
      if (hit !== null && element.contains(hit) && hit.closest("a,button") === null) {
        return { x, y };
      }
    }
    return null;
  });
  if (point === null) throw new Error("The row has no spot outside its links and buttons.");
  return point;
}

export async function seedInOrder(project: string, titles: readonly string[]): Promise<string[]> {
  const keys: string[] = [];
  for (const title of titles) keys.push((await createIssue({ project, title })).key);
  return keys;
}

export async function seedMany(project: string, count: number, title: string): Promise<void> {
  for (let start = 0; start < count; start += 25) {
    await Promise.all(
      Array.from({ length: Math.min(25, count - start) }, (_, index) =>
        createIssue({ project, title: `${title} ${start + index + 1}` })
      )
    );
  }
}

export async function dragOnto(page: Page, grab: Locator, target: Locator): Promise<void> {
  const from = await grab.boundingBox();
  const to = await target.boundingBox();
  if (from === null || to === null) throw new Error("The rows to drag are not drawn.");
  const x = from.x + from.width / 2;
  const y = from.y + from.height / 2;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x, y + 10);
  await page.mouse.move(x, to.y + to.height / 2, { steps: 15 });
  await page.mouse.up();
}

interface ListRead {
  readonly url: URL;
  readonly body: Promise<string>;
}

export function listReads(page: Page): ListRead[] {
  const reads: ListRead[] = [];
  page.on("response", (response: Response) => {
    const url = new URL(response.url());
    if (response.request().method() !== "GET" || !isListRead(url)) return;
    reads.push({ url, body: response.text().catch(() => "") });
  });
  return reads;
}

export function listRequests(page: Page): URL[] {
  const sent: URL[] = [];
  page.on("request", (request: Request) => {
    const url = new URL(request.url());
    if (request.method() === "GET" && isListRead(url)) sent.push(url);
  });
  return sent;
}

export const described = (urls: readonly URL[]) =>
  urls.map((url) => `${url.pathname}${url.search}`);

export async function untilQuiet(count: () => number, quietMs: number): Promise<void> {
  let seen = -1;
  await expect
    .poll(
      () => {
        const now = count();
        const still = now === seen;
        seen = now;
        return still;
      },
      { intervals: [quietMs], message: `${quietMs} ms with no new request`, timeout: 30_000 }
    )
    .toBe(true);
}

export function focusedRowKey(page: Page): Promise<string> {
  return page.evaluate(() => {
    const active = document.activeElement;
    const row = active?.closest("[data-issue-row]");
    if (row != null) return row.getAttribute("data-issue-row") ?? "";
    if (active == null) return "no element";
    const name = active.getAttribute("aria-label") ?? active.textContent?.trim().slice(0, 60);
    return `${active.tagName.toLowerCase()} ${name ?? ""}`.trim();
  });
}

export async function expectContinued(reads: readonly ListRead[], count: number): Promise<void> {
  expect(reads.map(({ url }) => url.searchParams.get("offset"))).toEqual(
    Array.from({ length: count }, () => null)
  );
  const [first, ...later] = reads;
  expect(first?.url.searchParams.get("continuation")).toBe("true");
  expect(first?.url.searchParams.get("page_token")).toBeNull();
  expect(first?.url.searchParams.get("sort")).toBe("rank");
  expect(first?.url.searchParams.get("open")).toBe("true");
  let previous = first;
  for (const read of later) {
    const next = JSON.parse((await previous?.body) ?? "{}").next;
    expect(typeof next).toBe("string");
    expect(read.url.searchParams.get("page_token")).toBe(
      new URL(next, baseUrl).searchParams.get("page_token")
    );
    previous = read;
  }
  expect(reads).toHaveLength(count);
}

export async function readToTheEnd(page: Page, total: number): Promise<void> {
  const box = page.getByTestId("issues-across-scroll");
  await expect
    .poll(
      async () => {
        await box.evaluate((element) => {
          element.scrollTop = element.scrollHeight;
        });
        return (await summary(page).textContent()) ?? "";
      },
      { timeout: 60_000 }
    )
    .toMatch(new RegExp(`^${total} open issues in board order`));
}

export function everyRow(page: Page): Promise<string[]> {
  return page.getByTestId("issues-across-scroll").evaluate(async (box) => {
    const frame = () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
      return promise;
    };
    const placed = new Map<number, string>();
    box.scrollTop = 0;
    await frame();
    for (;;) {
      for (const row of box.querySelectorAll("tr[data-issue-row]")) {
        placed.set(
          Number(row.getAttribute("data-index")),
          row.getAttribute("data-issue-row") ?? ""
        );
      }
      if (box.scrollTop + box.clientHeight >= box.scrollHeight - 1) break;
      box.scrollTop += Math.max(1, Math.floor(box.clientHeight / 2));
      await frame();
    }
    return [...placed.entries()].sort(([a], [b]) => a - b).map(([, key]) => key);
  });
}

let watches = 0;

export async function watchWords(
  page: Page,
  words: readonly string[]
): Promise<() => Promise<string[]>> {
  const name = `issuesListWatch${watches++}`;
  await page.evaluate(
    ({ name, words }) => {
      const seen = new Set<string>();
      const look = () => {
        const text = document.body.textContent ?? "";
        for (const word of words) if (text.includes(word)) seen.add(word);
        document.documentElement.dataset[name] = [...seen].join("\n");
      };
      look();
      new MutationObserver(look).observe(document.body, {
        characterData: true,
        childList: true,
        subtree: true,
      });
    },
    { name, words }
  );
  return async () => {
    const seen = await page.evaluate((name) => document.documentElement.dataset[name], name);
    if (seen === undefined) throw new Error("The page lost its watch of the words.");
    return seen === "" ? [] : seen.split("\n");
  };
}

export async function reportWords(
  context: BrowserContext,
  words: readonly string[],
  { drawn = false }: { drawn?: boolean } = {}
) {
  const seen: string[] = [];
  let armed = false;
  await context.exposeBinding("issuesListSaw", ({ page }, word: string) => {
    if (armed) seen.push(`${word} at ${page.url()}`);
  });
  await context.addInitScript(
    ({ drawn, forbidden }) => {
      const report = Reflect.get(window, "issuesListSaw");
      let last = "";
      const look = () => {
        const root = document.documentElement;
        const text = (drawn ? root?.innerText : root?.textContent) ?? "";
        const present = forbidden.filter((word) => text.includes(word));
        const now = present.join("\n");
        if (now === last) return;
        last = now;
        if (typeof report === "function") for (const word of present) report(word);
      };
      new MutationObserver(look).observe(document, {
        attributes: drawn,
        characterData: true,
        childList: true,
        subtree: true,
      });
    },
    { drawn, forbidden: words }
  );
  return {
    arm: () => {
      armed = true;
    },
    seen,
  };
}

export async function holdLiveEvents(page: Page) {
  let held: (() => void)[] | undefined;
  await page.routeWebSocket(isLiveSocketUrl, (socket) => {
    const server = socket.connectToServer();
    server.onMessage((message) => {
      const send = () => {
        try {
          socket.send(message);
        } catch {}
      };
      if (held === undefined) send();
      else held.push(send);
    });
  });
  return {
    hold: () => {
      held ??= [];
    },
    release: () => {
      const queued = held ?? [];
      held = undefined;
      for (const send of queued) send();
    },
  };
}
