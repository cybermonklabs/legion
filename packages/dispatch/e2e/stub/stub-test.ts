import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";
import { test as base, type Page } from "@playwright/test";

import { stubProjects } from "../configurations";
import { isLiveSocketUrl } from "../live-socket-watch";
import { answerTo, type LiveClientFrame } from "./live-frames";
import {
  type Har,
  normalise,
  READS_ROUTE,
  readsBatchedAnotherWay,
  retargeted,
  written,
} from "./recording";
import { recordingPath } from "./recordings";
import { stubRecording } from "./selection";

const replayedRoutes = /\/(api\/v1\/|api\/github\/|auth\/whoami)/;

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

export function stubbed<Scene>(seed: () => Promise<Scene>) {
  const scened = new Set<string>();
  return base.extend<{ scene: Scene; deadRecordingGuard: undefined }>({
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
    scene: async ({ page, context, baseURL }, use, test) => {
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
        await answerTheLiveSocket(page);
        // The last of the chain, so it sees each replayed request the recording holds no entry
        // for (`notFound: "fallback"` below), and aborts it as the HAR router's `abort` did. In a
        // WebKit or Firefox twin such a request is one only that engine makes, so the row fails
        // at teardown naming it rather than at an assertion far from it. The Chromium projects
        // keep the silence they had, since rows there lean on an aborted read (keyboard-palette's
        // search, e2e/stub/moved-row-notes.ts).
        const unanswered: string[] = [];
        await page.route(replayedRoutes, (route) => {
          unanswered.push(`${route.request().method()} ${route.request().url()}`);
          return route.abort();
        });
        await page.routeFromHAR(retargetedHar, {
          notFound: "fallback",
          update: false,
          url: replayedRoutes,
        });
        await answerTheBuildPoll(page);
        const replayed = JSON.parse(readFileSync(retargetedHar, "utf8")) as Har;
        await page.route(
          (url) => url.pathname === READS_ROUTE,
          (route) => {
            const answer = readsBatchedAnotherWay(
              replayed,
              route.request().method(),
              route.request().url()
            );
            if (answer === undefined) return route.fallback();
            return route.fulfill({
              body: answer.body,
              headers: Object.fromEntries(answer.headers.map(({ name, value }) => [name, value])),
              status: answer.status,
            });
          }
        );
        await use(JSON.parse(readFileSync(recordingPath(test, ".scene.json"), "utf8")) as Scene);
        if (
          unanswered.length > 0 &&
          test.status !== "skipped" &&
          stubProjects[test.project.name]?.engine !== "chromium"
        ) {
          throw new Error(
            `${har} answers none of these requests, which ${test.project.name} made and the ` +
              `replay aborted: record the row again in this project with \`bun run e2e:stub:record\`. ` +
              "A request whose URL changes from run to run has no recording that answers it: make " +
              "that read the same in every run, or keep the row out of the WebKit and Firefox " +
              "projects.\n  " +
              unanswered.join("\n  ")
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
      const fresh = test.outputPath("recorded.har");
      await answerTheLiveSocket(page);
      await page.routeFromHAR(fresh, {
        update: true,
        updateContent: "embed",
        updateMode: "full",
        url: replayedRoutes,
      });
      await use(value);
      await context.close();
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
