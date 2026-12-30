import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";
import { test as base, type BrowserContext, type Page, type Route } from "@playwright/test";

import { keepTodaysConversation } from "../conversation-option";
import { isLiveSocketUrl } from "../live-socket-watch";
import {
  type KnownMisses,
  knownMisses,
  requestKey,
  type SentRequest,
  unknownMisses,
} from "./known-misses";
import { answerTo, type LiveClientFrame } from "./live-frames";
import {
  captureReads,
  type Har,
  normalise,
  READS_ROUTE,
  REPLAYED_ROUTES,
  type ReplayedAnswer,
  readAloneFromItsBatch,
  readsBatchedAnotherWay,
  recordable,
  recordedWrite,
  retargeted,
  written,
} from "./recording";
import { recordingPath } from "./recordings";
import { stubRecording } from "./selection";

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

function fulfil(route: Route, { body, headers, status }: ReplayedAnswer): Promise<void> {
  return route.fulfill({
    body,
    headers: Object.fromEntries(headers.map(({ name, value }) => [name, value])),
    status,
  });
}

export function stubbed<Scene>(seed: () => Promise<Scene>) {
  const scened = new Set<string>();
  // How `scene` answers a page of its context: the replay's routes, or the recorder's capture.
  const answerers = new WeakMap<BrowserContext, (page: Page) => Promise<void>>();
  return base.extend<{
    abortsUnanswered: KnownMisses;
    scene: Scene;
    deadRecordingGuard: undefined;
    /** Opens another page in the row's context, answered as `page` is: from the row's recording,
     *  or, while recording, captured into it. A row that waits on time in one page can do that
     *  waiting in several pages at once. */
    stubPage: () => Promise<Page>;
  }>({
    abortsUnanswered: [knownMisses(), { option: true }],
    deadRecordingGuard: [
      // biome-ignore lint/correctness/noEmptyPattern: this fixture takes no other fixture.
      async ({}, use, test) => {
        await use(undefined);
        if (stubRecording()) return;
        const har = recordingPath(test, ".har");
        if (!existsSync(har)) return;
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
    scene: async ({ page, context, baseURL, abortsUnanswered }, use, test) => {
      scened.add(test.testId);
      if (!stubRecording()) {
        const har = recordingPath(test, ".har");
        if (!existsSync(har)) {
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
        await keepTodaysConversation(context, "alice");
        const replayed = JSON.parse(readFileSync(retargetedHar, "utf8")) as Har;
        const unanswered: SentRequest[] = [];
        const refuse = (route: Route) => {
          const request = route.request();
          unanswered.push({
            body: request.postDataBuffer(),
            method: request.method(),
            url: request.url(),
          });
          return route.abort();
        };
        const replayOn = async (target: Page) => {
          await answerTheLiveSocket(target);
          await target.route(REPLAYED_ROUTES, (route) => {
            const request = route.request();
            if (!recordable(request.method(), request.url())) return route.continue();
            const alone = readAloneFromItsBatch(replayed, request.method(), request.url());
            if (alone !== undefined) return fulfil(route, alone);
            return refuse(route);
          });
          await target.routeFromHAR(retargetedHar, {
            notFound: "fallback",
            update: false,
            url: REPLAYED_ROUTES,
          });
          await answerTheBuildPoll(target);
          await target.route(
            (url) => url.pathname === READS_ROUTE,
            (route) => {
              const answer = readsBatchedAnotherWay(
                replayed,
                route.request().method(),
                route.request().url()
              );
              return answer === undefined ? route.fallback() : fulfil(route, answer);
            }
          );
          await target.route(REPLAYED_ROUTES, (route) => {
            const request = route.request();
            const method = request.method();
            if (method === "GET" || method === "POST" || !recordable(method, request.url())) {
              return route.fallback();
            }
            const answer = recordedWrite(replayed, method, request.url(), request.postDataBuffer());
            if (answer === undefined) return refuse(route);
            return route.fulfill({
              body: answer.body,
              headers: Object.fromEntries(answer.headers.map(({ name, value }) => [name, value])),
              status: answer.status,
            });
          });
        };
        await replayOn(page);
        answerers.set(context, replayOn);
        await use(JSON.parse(readFileSync(recordingPath(test, ".scene.json"), "utf8")) as Scene);
        const row = test.titlePath.slice(1).join(" › ");
        const missed = unknownMisses(unanswered, abortsUnanswered, test.project.name, row);
        if (missed.length > 0 && test.status !== "skipped") {
          throw new Error(
            `${har} answers none of these requests, which ${test.project.name} made and the ` +
              `replay aborted: record the row again in this project with \`bun run e2e:stub:record\`. ` +
              "A request whose URL changes from run to run, or that the page sends only at some " +
              "speeds, has no recording that answers it: make that request the same in every run, " +
              "or name it in this file's `test.use({ abortsUnanswered })` (e2e/stub/known-misses.ts) " +
              `under the row ${JSON.stringify(row)}.\n  ` +
              missed.map(({ method, url, body }) => requestKey(method, url, body)).join("\n  ")
          );
        }
        return;
      }

      const { resetDatabase } = await import("../reset");
      const { signIn } = await import("../users");
      await resetDatabase();
      await signIn(context, "alice");
      const value = await seed();
      const scene = recordingPath(test, ".scene.json");
      mkdirSync(dirname(scene), { recursive: true });
      writeFileSync(scene, `${JSON.stringify(value, null, 2)}\n`);
      await answerTheLiveSocket(page);
      const recorded = await captureReads(page);
      answerers.set(context, async (target) => {
        await answerTheLiveSocket(target);
        await captureReads(target, recorded);
      });
      await use(value);
      await context.close();
      if (test.status === "skipped") {
        rmSync(scene, { force: true });
        rmSync(recordingPath(test, ".har"), { force: true });
        return;
      }
      writeFileSync(
        recordingPath(test, ".har"),
        written(normalise(recorded, new URL(baseURL ?? "").origin))
      );
    },
    stubPage: async ({ context, scene }, use) => {
      void scene;
      await use(async () => {
        const answer = answerers.get(context);
        if (answer === undefined) throw new Error("`stubPage` needs the row's `scene` to answer it");
        const opened = await context.newPage();
        await answer(opened);
        return opened;
      });
    },
  });
}
