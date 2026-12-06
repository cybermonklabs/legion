/** The `test` a stubbed row takes.
 *
 *  A stubbed spec file calls `stubbed<Scene>()`: the page and its assets come from the build
 *  under test over `e2e/stub/static-server.ts`, every `/api/v1/**`, `/api/github/**` and
 *  `/auth/whoami` request (on any origin) is answered from typed builders in `e2e/stub/answers/`
 *  through the matcher (`answers/match.ts`) and read-back guard (`answers/readback.ts`),
 *  `/ws/live` and `/ws/doc/<artifact>` are answered through `answers/sockets.ts`, and
 *  `GET /api/v1/dashboard/builds` is answered from its builder with the entry chunk the page
 *  loaded. There is no Go server, no Postgres, no fake listener, no sign-in and no database reset.
 */
import { basename } from "node:path";
import {
  test as base,
  type PlaywrightTestArgs,
  type PlaywrightTestOptions,
  type PlaywrightWorkerArgs,
  type PlaywrightWorkerOptions,
  type Route,
  type TestInfo,
  type TestType,
} from "@playwright/test";

import { isLiveSocketUrl } from "../live-socket-watch";
import type { StubHttpAnswer } from "./answers/answer";
import { dashboardBuilds } from "./answers/builders/shell";
import { inventoryById } from "./answers/inventory";
import { createRowMatcher, createRowServer, isApiRequest, requestUrl } from "./answers/match";
import { createReadbackGuard } from "./answers/readback";
import { rowByKey } from "./answers/rows";
import { createRowSocketAnswerer } from "./answers/sockets";
import { statesById } from "./answers/states";
import type { FixtureServeItem, InventoryEntry, RowSpec, UnansweredRoute } from "./answers/types";

/** Controls exposed to a stubbed row as the `answers` fixture. */
export interface StubAnswers {
  /** Leaves a request unanswered on purpose: aborted, fails nothing, records nothing for the
   *  read-back guard. */
  unanswered(route: UnansweredRoute): void;
  /** Releases a held entry: answers every waiting request for it and every later one at once. */
  release(entryId: string): Promise<void>;
}

type StubTest<Scene> = TestType<
  PlaywrightTestArgs & PlaywrightTestOptions & { answers: StubAnswers; scene: Scene },
  PlaywrightWorkerArgs & PlaywrightWorkerOptions
>;

function resolveRunningRow(testInfo: TestInfo): {
  readonly file: string;
  readonly title: string;
  readonly row: RowSpec | undefined;
} {
  const file = testInfo.titlePath[0] ?? basename(testInfo.file);
  const direct = rowByKey(file, testInfo.title);
  if (direct !== undefined) return { file, title: direct.title, row: direct };
  const fullTitle = testInfo.titlePath.slice(1).join(" › ");
  if (fullTitle !== "" && fullTitle !== testInfo.title) {
    const nested = rowByKey(file, fullTitle);
    if (nested !== undefined) return { file, title: nested.title, row: nested };
  }
  return { file, title: testInfo.title, row: undefined };
}

function resolveRowServeItems(row: RowSpec | undefined): FixtureServeItem[] {
  if (row === undefined) return [];
  const items: FixtureServeItem[] = [];
  for (const item of row.entries) {
    const ids =
      typeof item === "string" ? [item] : "sequence" in item ? item.sequence : [item.hold];
    const entries: InventoryEntry[] = [];
    for (const id of ids) {
      const entry = inventoryById.get(id);
      if (entry !== undefined) entries.push(entry);
    }
    const [first, ...rest] = entries;
    if (first === undefined) continue;
    if (typeof item === "string") items.push(first);
    else if ("sequence" in item) items.push({ sequence: [first, ...rest] });
    else items.push({ hold: first });
  }
  return items;
}

function hasDocEntries(items: readonly FixtureServeItem[]): boolean {
  for (const item of items) {
    const entries = "sequence" in item ? item.sequence : "hold" in item ? [item.hold] : [item];
    if (entries.some((entry) => entry.kind === "doc")) return true;
  }
  return false;
}

function parseRequestBody(route: Route): unknown {
  const request = route.request();
  if (request.postData() === null) return undefined;
  try {
    return request.postDataJSON();
  } catch {
    return undefined;
  }
}

async function fulfilStubAnswer(route: Route, answer: StubHttpAnswer): Promise<void> {
  if (answer.format === "bytes") {
    await route
      .fulfill({
        status: answer.status,
        contentType: answer.contentType,
        body: Buffer.from(answer.bytes),
      })
      .catch(() => undefined);
    return;
  }
  if (answer.format === "empty") {
    await route.fulfill({ status: answer.status }).catch(() => undefined);
    return;
  }
  await route
    .fulfill({
      status: answer.status,
      contentType: "application/json",
      body: JSON.stringify(answer.body),
    })
    .catch(() => undefined);
}

/** Reads the built SPA's entry chunk from the page that issued `GET /api/v1/dashboard/builds`.
 *
 *  `web/src/features/shell/DeploymentResilience.tsx` polls that route and compares the entry
 *  chunk every live server process serves with the one this page loaded: where they differ it
 *  offers the reader a reload. Answering from `dashboardBuilds` with the entry chunk the page
 *  itself loaded keeps the comparison equal on every rebuild of `web/src`, so no reload notice is
 *  offered. */
async function readLoadedEntryChunk(route: Route): Promise<string> {
  try {
    const page = route.request().frame().page();
    return await page.evaluate(() => {
      const script = document.querySelector<HTMLScriptElement>('script[src^="/assets/"]');
      return script === null ? "" : new URL(script.src).pathname;
    });
  } catch {
    return "";
  }
}

/** The `test` of one stubbed spec file, backed by typed builders in `e2e/stub/answers/`. */
export function stubbed<Scene = unknown>(): StubTest<Scene> {
  return base.extend<{ answers: StubAnswers; scene: Scene }>({
    answers: [
      async ({ context }, use, testInfo) => {
        const { file, title, row } = resolveRunningRow(testInfo);
        const matcher = createRowMatcher({ file, title });
        const guard = createReadbackGuard();
        const server = createRowServer(matcher, guard);
        const extraFailures: string[] = [];
        if (row !== undefined && !statesById.has(row.state)) {
          extraFailures.push(
            `row ${server.row} names state ${row.state}, which e2e/stub/answers/states.ts does not hold.`
          );
        }

        const servedItems = resolveRowServeItems(row);
        const sockets = await createRowSocketAnswerer(servedItems);
        const heldRoutes = new Map<number, Route>();

        await context.route(
          (url) => isApiRequest(url.href),
          async (route) => {
            const request = route.request();
            const method = request.method().toUpperCase();
            const url = request.url();
            const pathname = requestUrl(url).pathname;

            if (method === "GET" && pathname === "/api/v1/dashboard/builds") {
              const entry = await readLoadedEntryChunk(route);
              await fulfilStubAnswer(route, dashboardBuilds({ live: [entry], serving: entry }));
              return;
            }

            const decision = server.serve({
              method,
              url,
              body: parseRequestBody(route),
            });
            if (decision.action === "fulfil") {
              await fulfilStubAnswer(route, decision.answer);
              return;
            }
            if (decision.action === "hold") {
              heldRoutes.set(decision.ticket, route);
              return;
            }
            await route.abort("blockedbyclient").catch(() => undefined);
          }
        );

        await context.routeWebSocket(isLiveSocketUrl, (socket) => {
          socket.onMessage((sent) => {
            if (typeof sent !== "string") return;
            for (const reply of sockets.answer({ kind: "live" }, sent)) {
              socket.send(typeof reply === "string" ? reply : Buffer.from(reply));
            }
          });
        });

        if (hasDocEntries(servedItems)) {
          await context.routeWebSocket(
            (url) => url.pathname.startsWith("/ws/doc/"),
            (socket) => {
              const path = new URL(socket.url()).pathname;
              socket.onMessage((sent) => {
                const frame =
                  typeof sent === "string"
                    ? sent
                    : new Uint8Array(sent.buffer, sent.byteOffset, sent.byteLength);
                for (const reply of sockets.answer({ kind: "doc", path }, frame)) {
                  socket.send(typeof reply === "string" ? reply : Buffer.from(reply));
                }
              });
            }
          );
        }

        const controller: StubAnswers = {
          unanswered(route) {
            server.unanswered(route);
          },
          async release(entryId) {
            const released = server.release(entryId);
            for (const { ticket, answer } of released) {
              const route = heldRoutes.get(ticket);
              if (route === undefined) continue;
              heldRoutes.delete(ticket);
              await fulfilStubAnswer(route, answer);
            }
          },
        };

        await use(controller);

        for (const route of heldRoutes.values()) {
          await route.abort("aborted").catch(() => undefined);
        }
        heldRoutes.clear();

        const failures = [...extraFailures, ...server.failures()];
        if (testInfo.status !== "skipped" && failures.length > 0) {
          throw new Error(failures.join("\n"));
        }
      },
      { auto: true },
    ],
    // biome-ignore lint/correctness/noEmptyPattern: scene derives from the row's registered state.
    scene: async ({}, use, testInfo) => {
      const { row } = resolveRunningRow(testInfo);
      const state = row === undefined ? undefined : statesById.get(row.state);
      await use((state === undefined ? {} : state.scene(state.fixed)) as Scene);
    },
  });
}
