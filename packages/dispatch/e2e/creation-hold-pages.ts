/** What the creation hold's browser rows on two builds share
 *  (e2e/typed-block-lists.creation.multiprocess.e2e.ts, e2e/creation-hold-rollback.multiprocess.e2e.ts).
 *  Dispatch B runs the previous release's envoy-dispatch (`DISPATCH_E2E_BINARY_B`) and serves this
 *  build's dist (`DISPATCH_E2E_WEB_DIST_B`, a link to A's that e2e/creation-hold-rollback-run.sh
 *  makes), so every page a row opens is this build's page, on whichever process, and never the
 *  previous release's. It also holds what those rows read: the status corner's line, a document's
 *  read floor, a process's schema-admission re-check and the registry rows of the previous
 *  release's processes. */
import { realpathSync } from "node:fs";

import type { CreationHoldShown } from "@legion/contracts/dispatch-api-limits";

import { creationHoldWords, heldEditWords } from "../web/src/features/doc/creation-hold-words";
import { builtSchemaVersion, installedVersion } from "./block-schema";
import { contextOn, routedPage } from "./document-checks";
import {
  connectedDot,
  type DocumentTransport,
  documentEditor,
  mountedEditorHandle,
} from "./editor";
import {
  binaryB,
  type DispatchProcess,
  entryChunkIn,
  entryChunkOf,
  webDistOf,
} from "./harness-processes";
import { processRequest, readTree, yjsStateOn } from "./process-hooks";
import { sql } from "./psql";
import { type Browser, type BrowserContext, expect, type Locator, type Page } from "./test";
import { type Shape, shapesOfTree } from "./typed-block-trees";

/** What a page learns of creation from a process of the previous release, which sends no word,
 *  and from one of this release while such a process is live: creation held by the roll
 *  (`HELD_BY_THE_ROLL`, packages/proof-editor/src/creation-hold.ts). */
export const HELD_BY_THE_ROLL = {
  daemons: [],
  hidden: false,
  roll: true,
  state: "held",
} as const satisfies CreationHoldShown;

/** The status corner's line while the roll holds creation. */
export const ROLL_LINE = creationHoldWords(HELD_BY_THE_ROLL);

/** The words of an edit a refusal kept while the roll held creation. */
export const ROLL_KEPT_WORDS = heldEditWords(HELD_BY_THE_ROLL);

/** What the page's words for a refused edit say where the document does not take the content, and
 *  never where creation is held. */
export const DOES_NOT_TAKE = "does not take";

/** Marks the document `page` has loaded, so a later read tells whether it reloaded since. */
export async function markLoad(page: Page): Promise<void> {
  await page.evaluate(() => {
    Object.assign(window, { creationHoldRowLoad: true });
  });
}

/** Whether `page` still holds the load `markLoad` marked: neither a reload nor a navigation that
 *  loaded another document came since, though an in-app navigation may have. */
export function sameLoad(page: Page): Promise<boolean> {
  return page.evaluate(() => "creationHoldRowLoad" in window);
}

/** Refuses a run whose Dispatch B is not a process of the previous release serving this build's
 *  page: no `DISPATCH_E2E_BINARY_B`, a dist whose real path is not A's, an entry chunk at B's `/`
 *  other than A's, or a schema version at or above this build's. A run that served that release's
 *  own page would test a page no rolling deploy keeps open past the roll. */
export async function previousReleaseServesThisPage(): Promise<void> {
  if (binaryB === undefined) {
    throw new Error(
      "DISPATCH_E2E_BINARY_B names no envoy-dispatch of the previous release; run these rows " +
        "through e2e/creation-hold-rollback-run.sh"
    );
  }
  const ours = realpathSync(webDistOf("a"));
  const served = realpathSync(webDistOf("b"));
  if (served !== ours) {
    throw new Error(
      `Dispatch B serves the dist ${served}, not this build's ${ours}: a row here opens this ` +
        "build's page on both processes, so B's web/ must link to A's dist"
    );
  }
  const index = await processRequest("b", "GET", "/");
  expect(index.status, "Dispatch B serves the dashboard").toBe(200);
  expect(
    entryChunkIn(index.body, "Dispatch B's /"),
    "Dispatch B serves this build's entry chunk"
  ).toBe(entryChunkOf(ours));
  expect(
    await installedVersion("b"),
    "Dispatch B serves a schema below this build's: it is a build of the previous release"
  ).toBeLessThan(builtSchemaVersion);
}

/** The status corner's line of the creation hold (web/src/features/doc/CreationHoldLine.tsx). */
export function creationLine(page: Page): Locator {
  return page.getByTestId("creation-hold-line");
}

/** Waits until `page`'s status corner says `words` in its line, a `status`. */
export async function expectLine(page: Page, words: string, message: string): Promise<void> {
  await expect(creationLine(page), message).toHaveAttribute("role", "status");
  await expect(creationLine(page), message).toHaveText(words);
}

/** Waits until `page`'s line says nothing. */
export async function expectNoLine(page: Page, message: string): Promise<void> {
  await expect(creationLine(page), message).toHaveText("");
}

/** The read floor document `id` holds (`document_read_floors`), null where it holds none. */
export async function readFloorOf(id: string): Promise<number | null> {
  if (!/^[0-9a-f-]{36}$/u.test(id)) throw new Error(`${id} is not a document id`);
  const value = await sql(
    `select read_version from document_read_floors where artifact_id = '${id}'`
  );
  return value === "" ? null : Number(value);
}

/** What `GET /api/v1/artifacts/_test/schema-rechecks` answers of one process. */
export interface RecheckCounts {
  readonly passes: number;
  readonly closed: number;
  readonly skipped: number;
  readonly live_window_ms: number;
}

/** The counts of Dispatch `target`'s schema-admission re-check. */
export async function recheckCounts(target: DispatchProcess): Promise<RecheckCounts> {
  const answer = await processRequest(target, "GET", "/api/v1/artifacts/_test/schema-rechecks");
  if (answer.status !== 200) {
    throw new Error(
      `GET .../_test/schema-rechecks on Dispatch ${target.toUpperCase()} answered ${answer.status}: ${answer.body}`
    );
  }
  return JSON.parse(answer.body) as RecheckCounts;
}

/** Holds or releases Dispatch `target`'s re-check (`POST /api/v1/_test/schema-recheck/{hold,release}`):
 *  while held it runs no pass and counts each tick it lets go by as skipped. A hold waits for a
 *  skipped tick, so no pass that began before it is still running. */
export async function setRecheck(
  target: DispatchProcess,
  action: "hold" | "release"
): Promise<void> {
  const answer = await processRequest(target, "POST", `/api/v1/_test/schema-recheck/${action}`);
  if (answer.status !== 200) {
    throw new Error(
      `POST /api/v1/_test/schema-recheck/${action} on Dispatch ${target.toUpperCase()} answered ${answer.status}: ${answer.body}`
    );
  }
  if (action === "hold") {
    const { skipped, live_window_ms } = JSON.parse(answer.body) as RecheckCounts;
    await expect
      .poll(async () => (await recheckCounts(target)).skipped, {
        message: `Dispatch ${target.toUpperCase()}'s held re-check lets a tick go by`,
        timeout: 3 * live_window_ms + 15_000,
      })
      .toBeGreaterThan(skipped);
  }
}

/** Waits until a pass of Dispatch `target`'s re-check that began after this call has run: two
 *  passes past the count read now, since the first may have begun before it. */
export async function afterARecheck(target: DispatchProcess): Promise<void> {
  const { passes, live_window_ms } = await recheckCounts(target);
  await expect
    .poll(async () => (await recheckCounts(target)).passes, {
      message: `a re-check pass of Dispatch ${target.toUpperCase()} began after the change and ran`,
      timeout: 4 * live_window_ms + 15_000,
    })
    .toBeGreaterThanOrEqual(passes + 2);
}

/** How many registry rows of a build below this one's schema version there are, and how many of
 *  them beat inside Dispatch A's live window. */
async function previousReleaseRows(): Promise<{ readonly rows: number; readonly live: number }> {
  const { live_window_ms } = await recheckCounts("a");
  const [rows, live] = (
    await sql(
      `select count(*), count(*) filter (where heartbeat_at > now() - make_interval(secs => ${live_window_ms / 1000}))
       from server_processes where schema_version < ${builtSchemaVersion}`
    )
  )
    .split("|")
    .map(Number);
  return { live: live ?? 0, rows: rows ?? 0 };
}

/** Waits until a process of the previous release beats inside Dispatch A's live window. */
export async function previousReleaseLive(): Promise<void> {
  await expect
    .poll(async () => (await previousReleaseRows()).live, {
      message: "a process of the previous release is registered and live",
      timeout: 60_000,
    })
    .toBeGreaterThan(0);
}

/** Waits until no process of the previous release beats inside Dispatch A's live window, and
 *  requires its registry row to stay: a killed process never deregisters. */
export async function previousReleaseLeftTheWindow(): Promise<void> {
  const { live_window_ms } = await recheckCounts("a");
  await expect
    .poll(async () => (await previousReleaseRows()).live, {
      message: "the killed process's heartbeat left the live window",
      timeout: 3 * live_window_ms + 30_000,
    })
    .toBe(0);
  expect(
    (await previousReleaseRows()).rows,
    "the killed process's registry row stays until the registry prunes it"
  ).toBeGreaterThan(0);
}

/** A page of this build's opened on one process, with its document sockets routed. */
export interface OpenPage {
  readonly context: BrowserContext;
  readonly page: Page;
  readonly transport: DocumentTransport;
}

/** Opens issue `issueKey`'s spec as alice in a context pinned to Dispatch `target`, with its
 *  document sockets routed, and waits until the editor shows `shows`, is connected, mounted and,
 *  unless `writable` is false, admitted writable. */
export async function openSpecOn(
  browser: Browser,
  target: DispatchProcess,
  issueKey: string,
  shows: string,
  { writable = true }: { writable?: boolean } = {}
): Promise<OpenPage> {
  const context = await contextOn(browser, target);
  const { page, transport } = await routedPage(context);
  await page.goto(`/issues/${issueKey}/spec`);
  await expect(documentEditor(page)).toContainText(shows);
  await expect(connectedDot(page)).toHaveText("connected");
  if (writable) {
    await expect(
      documentEditor(page),
      `the page on Dispatch ${target.toUpperCase()} is admitted writable`
    ).toHaveAttribute("contenteditable", "true");
  }
  await mountedEditorHandle(page);
  return { context, page, transport };
}

/** Document `id` as a fresh load of its stored history decodes it on Dispatch A, read as shapes. */
export async function storedShapes(id: string): Promise<Shape[]> {
  const { stored } = await yjsStateOn("a", id);
  if (stored === null) throw new Error(`Dispatch A loads no history of ${id}`);
  return shapesOfTree(readTree(stored).tree);
}
