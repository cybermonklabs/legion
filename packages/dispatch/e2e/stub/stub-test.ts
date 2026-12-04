/** The `test` a stubbed row takes.
 *
 *  A moved stubbed spec file calls `stubbed<Scene>()` with no arguments: the page and its assets
 *  come from the build under test over `e2e/stub/static-server.ts`, every `/api/v1/**`,
 *  `/api/github/**` and `/auth/whoami` request (on any origin) is answered from typed builders in
 *  `e2e/stub/answers/` through the matcher (`answers/match.ts`) and read-back guard
 *  (`answers/readback.ts`), `/ws/live` and `/ws/doc/<artifact>` are answered through
 *  `answers/sockets.ts`, and `GET /api/v1/dashboard/builds` is answered from its builder with the
 *  entry chunk the page loaded. There is no Go server, no Postgres, no fake listener, no sign-in
 *  and no database reset.
 *
 *  Spec files not yet moved onto builders still call `stubbed(seed)`, which replays committed HAR
 *  recordings and supports record mode. The two implementations stay separate below so step 6 can
 *  delete the legacy HAR fixture without touching the builder fixture.
 */
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { basename, dirname } from "node:path";
import {
  test as base,
  type Page,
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
import { answerTo, type LiveClientFrame } from "./live-frames";
import { type Har, normalise, retargeted, written } from "./recording";
import { recordingPath } from "./recordings";
import { stubRecording } from "./selection";

// -----------------------------------------------------------------------------------------------
// Builder-backed stub fixture (plan D4, D6, D8, D10)
// -----------------------------------------------------------------------------------------------

/** Controls exposed to a stubbed row as the `answers` fixture. */
export interface StubAnswers {
  /** Leaves a request unanswered on purpose: aborted, fails nothing, records nothing for the
   *  read-back guard. */
  unanswered(route: UnansweredRoute): void;
  /** Releases a held entry: answers every waiting request for it and every later one at once. */
  release(entryId: string): Promise<void>;
}

type BuilderStubTest<Scene> = TestType<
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

function builderStubbed<Scene>(): BuilderStubTest<Scene> {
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

// -----------------------------------------------------------------------------------------------
// Legacy HAR-replay / record-mode stub fixture (removed in step 6 once every spec moves)
// -----------------------------------------------------------------------------------------------

type LegacyStubTest<Scene> = TestType<
  PlaywrightTestArgs & PlaywrightTestOptions & { scene: Scene; deadRecordingGuard: undefined },
  PlaywrightWorkerArgs & PlaywrightWorkerOptions
>;

/** Everything a recording answers and nothing else. The document and its assets are the static
 *  server's, so that a pull request's own front-end change is the one under test. The GitHub
 *  proxy (`/api/github/rest/...`, `web/src/api/client.ts`'s `githubRest`) is the server's answer
 *  too: an issue's pull requests draw their titles, states and checks from it. */
const replayedRoutes = /\/(api\/v1\/|api\/github\/|auth\/whoami)/;

/** Answers `GET /api/v1/dashboard/builds` from the build under test rather than from the
 *  recording.
 *
 *  `web/src/features/shell/DeploymentResilience.tsx` polls that route and compares the entry
 *  chunk every live server process serves with the one this page loaded: where they differ it
 *  offers the reader a reload. A recorded answer names the entry chunk of the build it was
 *  recorded from, so every stubbed row would be told to reload the moment the SPA is rebuilt -
 *  which is every pull request that touches `web/src`. The entry this answers with is the one
 *  the page itself loaded, so the comparison finds no change and no notice is offered. */
async function answerTheBuildPoll(page: Page): Promise<void> {
  await page.route("**/api/v1/dashboard/builds", async (route) => {
    const entry = await page.evaluate(() => {
      const script = document.querySelector<HTMLScriptElement>('script[src^="/assets/"]');
      return script === null ? "" : new URL(script.src).pathname;
    });
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({ live: [entry], serving: entry }),
    });
  });
}

/** Answers `/ws/live` from the committed contract fixtures (e2e/stub/live-frames.ts). The socket
 *  is accepted rather than refused: a page whose live socket keeps failing shows its reconnecting
 *  state, which is a state no stubbed row means to assert. */
async function answerTheLiveSocket(page: Page): Promise<void> {
  await page.routeWebSocket(isLiveSocketUrl, (socket) => {
    socket.onMessage((sent) => {
      if (typeof sent !== "string") return;
      let frame: LiveClientFrame;
      try {
        frame = JSON.parse(sent) as LiveClientFrame;
      } catch {
        return;
      }
      const answer = answerTo(frame);
      if (answer !== undefined) socket.send(JSON.stringify(answer));
    });
  });
}

function legacyStubbed<Scene>(seed: () => Promise<Scene>): LegacyStubTest<Scene> {
  /** The rows whose `scene` was set up, by Playwright's own id for the row. A row that takes
   *  no `scene` never runs that fixture, which is half of what the guard below reads. */
  const scened = new Set<string>();
  return base.extend<{ scene: Scene; deadRecordingGuard: undefined }>({
    /** Refuses a committed recording that the row it is named for does not write any more.
     *
     *  `e2e/tools/row-map.ts` refuses a recording no listed row owns, and a row the listing
     *  marks skipped owns none. That is the whole of what a listing can see: a row whose body
     *  calls `test.skip` is still listed as one that runs, and so is a row that has stopped
     *  taking `scene`, so each of them keeps owning a recording it never writes. The pull
     *  request stays green and the next re-record run reports the file as written by no row any
     *  more, with the full lane of that night red beside it.
     *
     *  This is the half only the run can see, so it runs on every row of a replay: after the
     *  row, a recording that exists while the row skipped itself, or while the row passed
     *  without setting its scene up, is a file to delete. A row that failed is left to its own
     *  failure: it may have failed before `scene` was reached. A recording run is left alone -
     *  it is the run that rewrites the set, and its own comparison already names what it wrote
     *  nothing for. */
    deadRecordingGuard: [
      // Playwright refuses a first argument that is not a destructuring pattern.
      // biome-ignore lint/correctness/noEmptyPattern: this fixture takes no other fixture.
      async ({}, use, test) => {
        await use(undefined);
        if (stubRecording()) return;
        const har = recordingPath(test, ".har");
        if (!existsSync(har)) return;
        // The no-scene branch reads a row that passed and nothing else: a row whose `page` or
        // `context` failed before `scene` was set up has written no scene either, and telling
        // it to delete a recording it does write would be wrong.
        const why =
          test.status === "skipped"
            ? "this row skipped itself in this project"
            : test.status === "passed" && !scened.has(test.testId)
              ? "this row takes no `scene` and replays nothing"
              : "";
        if (why === "") return;
        throw new Error(
          `${har} is committed and ${why}, so no row writes it any more. Delete it, with the ` +
            "`.scene.json` beside it. A recording nothing writes passes every check of a pull " +
            "request and fails the next re-record run of the nightly."
        );
      },
      { auto: true },
    ],
    scene: async ({ page, context, baseURL }, use, test) => {
      scened.add(test.testId);
      if (!stubRecording()) {
        const har = recordingPath(test, ".har");
        if (!existsSync(har)) {
          // Not a refusal here, because a fixture is set up before the body runs and a row
          // whose own `test.skip` takes it out of this project - a phone row under `stub` -
          // would be refused before it could skip, and would have to be given an empty
          // recording to keep. So the row is let through with nothing routed, and a row that
          // did run is refused at teardown below, where its status is known.
          await use({} as Scene);
          if (test.status !== "skipped") {
            throw new Error(
              `This row has no recording at ${har}. Record it with \`bun run e2e:stub:record\` ` +
                "in packages/dispatch, which runs the stub rows against the real harness and " +
                "writes each row's recording and scene."
            );
          }
          return;
        }
        const retargetedHar = test.outputPath("recording.har");
        writeFileSync(
          retargetedHar,
          retargeted(readFileSync(har, "utf8"), new URL(baseURL ?? "").origin)
        );
        await answerTheLiveSocket(page);
        await page.routeFromHAR(retargetedHar, {
          notFound: "abort",
          update: false,
          url: replayedRoutes,
        });
        // After the HAR router, deliberately: Playwright runs the last registered handler
        // first (`page.route` unshifts, playwright-core 1.64.1 coreBundle.js:63255), and the
        // HAR router with `notFound: "abort"` never falls through. Registered before it, this
        // handler would never run and the build poll would be aborted rather than answered.
        await answerTheBuildPoll(page);
        await use(JSON.parse(readFileSync(recordingPath(test, ".scene.json"), "utf8")) as Scene);
        return;
      }

      // Record mode alone reaches the harness, so its modules are loaded only here: a replay run
      // has no server, no database and no fakes, and `e2e/seed.ts` would spawn `psql` against a
      // database that does not exist.
      const { resetDatabase } = await import("../seed");
      const { signIn } = await import("../users");
      await resetDatabase();
      await signIn(context, "alice");
      const value = await seed();
      const scene = recordingPath(test, ".scene.json");
      mkdirSync(dirname(scene), { recursive: true });
      writeFileSync(scene, `${JSON.stringify(value, null, 2)}\n`);
      const fresh = test.outputPath("recorded.har");
      await answerTheLiveSocket(page);
      await page.routeFromHAR(fresh, {
        update: true,
        updateContent: "embed",
        updateMode: "full",
        url: replayedRoutes,
      });
      await use(value);
      // Playwright writes the HAR when the context closes, and a fixture's teardown runs before
      // the context it depends on is destroyed, so the close is made here rather than waited for.
      await context.close();
      // A row this project's own `test.skip` took out wrote nothing worth keeping: its scene
      // was seeded before the body ran, and its recording would hold the page's first requests
      // or nothing at all. Both go, and so does a `.har` already at that path (the committed one
      // in a local re-record; in the nightly the path is the fresh directory, which holds none),
      // so the set is exactly the rows that run - a `.har` left without its scene would fail the
      // next replay on the scene's own ENOENT, which names neither the row nor the cause.
      if (test.status === "skipped") {
        rmSync(scene, { force: true });
        rmSync(recordingPath(test, ".har"), { force: true });
        return;
      }
      const recorded = JSON.parse(readFileSync(fresh, "utf8")) as Har;
      writeFileSync(
        recordingPath(test, ".har"),
        written(normalise(recorded, new URL(baseURL ?? "").origin))
      );
    },
  });
}

// -----------------------------------------------------------------------------------------------
// Public entry point
// -----------------------------------------------------------------------------------------------

/** The `test` of one stubbed spec file, backed by typed builders in `e2e/stub/answers/` when
 *  called with no arguments, or by the legacy HAR fixture while unmoved specs still pass `seed`. */
export function stubbed<Scene = unknown>(): BuilderStubTest<Scene>;
export function stubbed<Scene>(seed: () => Promise<Scene>): LegacyStubTest<Scene>;
export function stubbed<Scene = unknown>(
  seed?: () => Promise<Scene>
): BuilderStubTest<Scene> | LegacyStubTest<Scene> {
  if (seed !== undefined) return legacyStubbed(seed);
  return builderStubbed<Scene>();
}
