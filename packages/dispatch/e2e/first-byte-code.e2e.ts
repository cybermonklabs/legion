// The code of the page an address draws as it loads, started at the page's first byte
// (dispatch://INFRA-2918, the architect's Option A,
// dispatch://INFRA-2918/comment/3b27ef90-8e40-469b-973c-59af810c339b). The build names in the
// head the entry's chunk and each such page's whole import closure, its own chunk and every chunk
// it imports but the entry (web/vite.config.ts's `firstByteCode`), and the head script, which runs
// as the document is parsed, starts a module preload of the entry and then of each of the page's,
// at low priority (web/src/features/shell/first-byte-code.ts). So on an address that draws the
// Inbox (`/`, `/credentials/<id>`) and on a project's Evals tab, the entry's request starts
// before any of the page's code's, and every chunk of the page's code is asked for before the
// entry has finished evaluating, by a preload that stands in the head before the entry's own
// script, which only the head script can have put there: a chunk the entry itself asked for (its
// `preload()` as it runs, main.tsx, or the shell's later parts) is linked after that script.
import { ENTRY_EVALUATED_MARK } from "../web/src/features/shell/boot-work";
import { codeMetaName, type FirstByteCode } from "../web/src/features/shell/first-byte-code";
import { createProject } from "./api";
import { evalsTabPath, expectEvalsTab } from "./evals-tab";
import { expect, type Page, test } from "./test";

/** One chunk the build named for a page's code: its path, when its request began (its resource
 *  timing's start, null where the page made no request of it), and whether a module preload of
 *  it stands in the head before the entry's own script. */
interface NamedChunk {
  linkedBeforeEntry: boolean;
  path: string;
  requestedAt: number | null;
}

/** What the page holds of `code`: each chunk the build named for it; the entry's own chunk (its
 *  module script's), when its request began, and the path of the head's first module preload;
 *  and when the entry finished evaluating (its last statement's mark, `ENTRY_EVALUATED_MARK`),
 *  each time in milliseconds from the navigation's start. */
function namedChunks(
  page: Page,
  code: FirstByteCode
): Promise<{
  chunks: NamedChunk[];
  entryEvaluatedAt: number | null;
  entryPath: string | null;
  entryRequestedAt: number | null;
  firstPreload: string | null;
}> {
  return page.evaluate(
    ({ mark, meta }) => {
      const entry = document.querySelector('script[type="module"][src]');
      const paths =
        document
          .querySelector(`meta[name="${meta}"]`)
          ?.getAttribute("content")
          ?.split(" ")
          .filter((path) => path !== "") ?? [];
      const requests = performance.getEntriesByType("resource");
      const startOf = (url: string): number | null =>
        requests.find((request) => request.name === url)?.startTime ?? null;
      const entryUrl =
        entry === null ? null : new URL(entry.getAttribute("src") ?? "", window.location.href);
      const first = document.head.querySelector<HTMLLinkElement>('link[rel="modulepreload"]');
      const chunks = paths.map((path) => {
        const url = new URL(path, window.location.href).href;
        const link = document.head.querySelector(`link[rel="modulepreload"][href="${path}"]`);
        return {
          linkedBeforeEntry:
            link !== null &&
            entry !== null &&
            (link.compareDocumentPosition(entry) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
          path,
          requestedAt: startOf(url),
        };
      });
      return {
        chunks,
        entryEvaluatedAt: performance.getEntriesByName(mark, "mark")[0]?.startTime ?? null,
        entryPath: entryUrl?.pathname ?? null,
        entryRequestedAt: entryUrl === null ? null : startOf(entryUrl.href),
        firstPreload: first === null ? null : new URL(first.href).pathname,
      };
    },
    { mark: ENTRY_EVALUATED_MARK, meta: codeMetaName(code) }
  );
}

/** Holds that the page asked for the entry's own chunk first, then for every chunk of `code`, its
 *  own chunk (`own`) among them, before the entry finished evaluating, each through a preload the
 *  head script put ahead of the entry's script. */
async function expectAskedAtFirstByte(page: Page, code: FirstByteCode, own: RegExp): Promise<void> {
  const { chunks, entryEvaluatedAt, entryPath, entryRequestedAt, firstPreload } = await namedChunks(
    page,
    code
  );
  expect(entryEvaluatedAt, "the entry's last statement marked the timeline").not.toBeNull();
  expect(
    chunks.some((chunk) => own.test(chunk.path)),
    `the build names ${code}'s own chunk`
  ).toBe(true);
  const late = chunks.filter(
    (chunk) =>
      !chunk.linkedBeforeEntry ||
      chunk.requestedAt === null ||
      entryEvaluatedAt === null ||
      chunk.requestedAt >= entryEvaluatedAt
  );
  expect(late, `${code}'s chunks asked for after the first byte`).toEqual([]);

  // The entry's request starts before any of the page's code's: the head's first module preload
  // is the entry's, so it was asked for first, and no page chunk's request began before it (a
  // tie is allowed, as the browser coarsens these times).
  expect(entryPath, "the page loads an entry").not.toBeNull();
  expect(firstPreload, "the head's first module preload").toBe(entryPath);
  expect(entryRequestedAt, "the entry's request").not.toBeNull();
  const before = chunks.filter(
    (chunk) =>
      chunk.requestedAt === null ||
      entryRequestedAt === null ||
      chunk.requestedAt < entryRequestedAt
  );
  expect(before, `${code}'s chunks asked for before the entry`).toEqual([]);
}

test("the Inbox's code is asked for at the first byte of every address that draws the Inbox as it loads", async ({
  page,
}) => {
  for (const address of ["/", "/credentials/record-alice"]) {
    await page.goto(address);
    await expect(page.getByText("Nothing needs you"), address).toBeVisible();
    await expectAskedAtFirstByte(page, "inbox", /^\/assets\/Inbox-[\w-]+\.js$/);
  }
});

test("the Evals tab's page code is asked for at its first byte, and the Inbox's is not", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await page.goto(evalsTabPath("", "CORE"));
  await expectEvalsTab(page);
  await expectAskedAtFirstByte(page, "project-page", /^\/assets\/ProjectPage-[\w-]+\.js$/);

  // The control: the tab draws no Inbox, so its head preloads none of the Inbox's own code (the
  // chunks the tab's page does not share), and any of those the shell asks for later, with its
  // later parts, is linked after the entry's script.
  const tab = new Set((await namedChunks(page, "project-page")).chunks.map((chunk) => chunk.path));
  const inboxOnly = (await namedChunks(page, "inbox")).chunks.filter(
    (chunk) => !tab.has(chunk.path)
  );
  expect(inboxOnly.some((chunk) => /^\/assets\/Inbox-[\w-]+\.js$/.test(chunk.path))).toBe(true);
  expect(inboxOnly.filter((chunk) => chunk.linkedBeforeEntry)).toEqual([]);
});
