import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { test as base, type Route } from "@playwright/test";

import { keepTodaysConversation } from "../conversation-option";
import { answerTheBuildPoll, answerTheLiveSocket } from "./fixtures/browser";
import {
  type KnownMisses,
  knownMisses,
  requestKey,
  type SentRequest,
  unknownMisses,
} from "./known-misses";
import {
  captureReads,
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

const RECORDED_WHEN_QUIET_MS = 1_000;

const RECORDER_WAITS_MS = 15_000;

export { answerTheBuildPoll };

function fulfil(route: Route, { body, headers, status }: ReplayedAnswer): Promise<void> {
  return route.fulfill({
    body,
    headers: Object.fromEntries(headers.map(({ name, value }) => [name, value])),
    status,
  });
}

export function stubbed<Scene>(seed: () => Promise<Scene>) {
  const scened = new Set<string>();
  return base.extend<{
    abortsUnanswered: KnownMisses;
    scene: Scene;
    deadRecordingGuard: undefined;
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
          `${har} is committed and ${why}. Delete it and the matching \`.scene.json\`.`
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
        const origin = new URL(baseURL ?? "").origin;
        const replayed = retargeted(readFileSync(har, "utf8"), origin);
        const retargetedHar = test.outputPath("recording.har");
        writeFileSync(retargetedHar, JSON.stringify(replayed));
        await keepTodaysConversation(context, "alice");
        await answerTheLiveSocket(page);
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
        await page.route(REPLAYED_ROUTES, (route) => {
          const request = route.request();
          if (!recordable(request.method(), request.url())) return route.continue();
          const alone = readAloneFromItsBatch(replayed, request.method(), request.url());
          if (alone !== undefined) return fulfil(route, alone);
          return refuse(route);
        });
        await page.routeFromHAR(retargetedHar, {
          notFound: "fallback",
          update: false,
          url: REPLAYED_ROUTES,
        });
        await answerTheBuildPoll(page, origin);
        await page.route(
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
        await page.route(REPLAYED_ROUTES, (route) => {
          const request = route.request();
          const method = request.method();
          if (!recordable(method, request.url())) return route.continue();
          if (method === "GET" || method === "POST") return route.fallback();
          const answer = recordedWrite(replayed, method, request.url(), request.postDataBuffer());
          if (answer === undefined) return refuse(route);
          return route.fulfill({
            body: answer.body,
            headers: Object.fromEntries(answer.headers.map(({ name, value }) => [name, value])),
            status: answer.status,
          });
        });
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
      const { watchTraffic } = await import("../traffic");
      const traffic = watchTraffic(page);
      const recorded = await captureReads(page);
      await use(value);
      const latest = Date.now() + RECORDER_WAITS_MS;
      while (!page.isClosed() && !traffic.quietFor(RECORDED_WHEN_QUIET_MS) && Date.now() < latest) {
        await sleep(50);
      }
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
  });
}
