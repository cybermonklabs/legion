import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";
import { test as base } from "@playwright/test";

import { keepTodaysConversation } from "../conversation-option";
import { answerTheBuildPoll, answerTheLiveSocket } from "./fixtures/browser";
import { type KnownMisses, knownMisses, requestKey, unknownMisses } from "./known-misses";
import { captureReads, normalise, retargeted, written } from "./recording";
import { recordingPath } from "./recordings";
import { answerFromRecording } from "./replay";
import { stubRecording } from "./selection";

export { answerTheBuildPoll };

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
        const unanswered = await answerFromRecording(page, retargetedHar, replayed);
        await answerTheBuildPoll(page, origin);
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
      await answerTheLiveSocket(page);
      const recorded = await captureReads(page);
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
  });
}
