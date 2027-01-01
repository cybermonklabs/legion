import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";
import { type BrowserContext, test as base, type Page } from "@playwright/test";

import { keepTodaysConversation } from "../conversation-option";
import { answerTheBuildPoll, answerTheLiveSocket } from "./fixtures/browser";
import { holdsInTheReplay } from "./held-writes";
import {
  type KnownMisses,
  knownMisses,
  requestKey,
  type SentRequest,
  unknownMisses,
} from "./known-misses";
import { capturedReads, normalise, retargeted, written } from "./recording";
import { recordingPath } from "./recordings";
import { type Replay, replayByFetch, replayByRoute } from "./replay";
import { stubRecording } from "./selection";

export { answerTheBuildPoll };

interface PagesOfARow {
  answer(page: Page): Promise<void>;
  settled(): Promise<void>;
}

const rows = new WeakMap<BrowserContext, PagesOfARow>();

/**
 * Waits, while a stubbed row records, until the page has sent no read for a while and every read it
 * sent has its answer, so the recording holds the reads of a view the row is about to leave. A
 * replay, and a row on the real stack, go on at once.
 */
export async function settleReads(page: Page): Promise<void> {
  await rows.get(page.context())?.settled();
}

export function stubbed<Scene>(seed: () => Promise<Scene>) {
  const scened = new Set<string>();
  return base.extend<{
    abortsUnanswered: KnownMisses;
    scene: Scene;
    deadRecordingGuard: undefined;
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
          `${har} is committed and ${why}. Delete it and the matching \`.scene.json\`.`
        );
      },
      { auto: true },
    ],
    scene: async ({ page, context, baseURL, abortsUnanswered, browserName }, use, test) => {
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
        await keepTodaysConversation(context, "alice");
        const unanswered: SentRequest[] = [];
        const replay: Replay = {
          har: retargeted(readFileSync(har, "utf8"), origin),
          origin,
          refuse: (sent) => unanswered.push(sent),
        };
        const moves = new Set<() => Promise<void>>();
        let routed = browserName !== "chromium";
        if (!routed) {
          const contextRoute = context.route.bind(context);
          context.route = (async (...args: Parameters<BrowserContext["route"]>) => {
            routed = true;
            for (const move of moves) await move();
            return contextRoute(...args);
          }) as BrowserContext["route"];
        }
        const replayOn = async (target: Page) => {
          await answerTheLiveSocket(target);
          let held = false;
          const holding = () => held;
          holdsInTheReplay(target, () => {
            held = true;
          });
          const route = target.route.bind(target);
          if (routed) return replayByRoute(target, replay, route, holding);
          const stop = await replayByFetch(target, replay, holding);
          let moved: Promise<void> | undefined;
          const move = () => {
            moved ??= replayByRoute(target, replay, route, holding).then(() => stop());
            return moved;
          };
          moves.add(move);
          target.once("close", () => moves.delete(move));
          target.route = (async (...args: Parameters<Page["route"]>) => {
            await move();
            return route(...args);
          }) as Page["route"];
        };
        await replayOn(page);
        rows.set(context, { answer: replayOn, settled: async () => undefined });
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
              `under the row ${JSON.stringify(row)}. No recording holds a write that carries a ` +
              "secret (`capturable` in e2e/stub/recording.ts): keep a row that sends one on the " +
              "real stack.\n  " +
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
      const seeded = `${JSON.stringify(value, null, 2)}\n`;
      const recorded = capturedReads();
      const recordOn = async (target: Page) => {
        await answerTheLiveSocket(target);
        await recorded.capture(target);
      };
      await recordOn(page);
      rows.set(context, { answer: recordOn, settled: recorded.settled });
      await use(value);
      await recorded.settled();
      await context.close();
      const scene = recordingPath(test, ".scene.json");
      const har = recordingPath(test, ".har");
      if (test.status === "skipped") {
        rmSync(scene, { force: true });
        rmSync(har, { force: true });
        return;
      }
      const recording = written(normalise(recorded.har, new URL(baseURL ?? "").origin));
      mkdirSync(dirname(scene), { recursive: true });
      writeFileSync(scene, seeded);
      writeFileSync(har, recording);
    },
    stubPage: async ({ context, scene }, use) => {
      void scene;
      const opened: Page[] = [];
      await use(async () => {
        const row = rows.get(context);
        if (row === undefined) throw new Error("`stubPage` needs the row's `scene` to answer it");
        const another = await context.newPage();
        opened.push(another);
        await row.answer(another);
        return another;
      });
      if (opened.length > 0) await rows.get(context)?.settled();
      for (const another of opened) await another.close();
    },
  });
}
