/** The `test` a stubbed row takes, and the two modes it runs in.
 *
 *  A stubbed row runs in a real browser against a recording: the page and its assets come from
 *  the build under test over e2e/stub/static-server.ts, every `/api/v1/**`, `/api/github/**` and
 *  `/auth/whoami` answer comes from a committed HAR, `/ws/live` answers from the contract fixtures
 *  (e2e/stub/live-frames.ts), and there is no Go server, no Postgres, no fake listener, no
 *  sign-in and no database reset in the run at all.
 *
 *  A file that holds such rows is named `*.stub.e2e.ts`, which is the `testMatch` of the
 *  stubbed projects `stub` and `stub-phone`, of their twins in WebKit and Firefox
 *  (`stub-webkit`, `stub-webkit-iphone`, `stub-firefox`), and is in the `testIgnore` of every
 *  project but the stubbed ones (e2e/playwright.config.ts). `stub-layout` takes one such file,
 *  `layout-rule.stub.e2e.ts`, as its `testMatch`, and `stub` ignores that file. Each such file
 *  declares its own `test` with `stubbed(seed)`:
 *
 *      const test = stubbed(async () => {
 *        await createProject({ key: "CORE", name: "Core" });
 *        const issue = await createIssue({ project: "CORE", title: "Review at tablet width" });
 *        return { issue: issue.key };
 *      });
 *
 *      test("tablet keeps the Conversation readable", async ({ page, scene }) => {
 *        await page.goto(`/issues/${scene.issue}/conversation`);
 *        ...
 *      });
 *
 *  `seed` runs in **record mode alone**. In replay the row is handed what that seeding produced,
 *  read from the scene file recorded beside the HAR, so an id the server minted never has to be
 *  written into a spec and a re-recording changes no source. Recording:
 *
 *      bun run e2e:stub:record                      # every stub row
 *      bun run e2e:stub:record -- layout.stub       # one file
 *
 *  which runs the same rows against the real harness, writes each row's HAR normalised
 *  (e2e/stub/recording.ts) and each row's scene beside it under `e2e/__recordings__/`.
 *
 *  What a stubbed row may assert, and what it may not, is `packages/dispatch/e2e/stub/README.md`,
 *  "The stubbed layer". The short of it: a row that writes and then reads its own write does not
 *  belong here, because the recording answers the refetch with the state recorded before the
 *  write and the row would pass while proving nothing.
 */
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

/** The `test` of one stubbed spec file, with the `scene` its rows read.
 *
 *  `seed` is the API seeding the rows need, run against the real harness in record mode and never
 *  in replay. What it returns is written beside the recording as JSON and handed back to the row,
 *  so the row names no server-minted id of its own. */
export function stubbed<Scene>(seed: () => Promise<Scene>) {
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
        // After the HAR router, deliberately: Playwright runs the last registered handler
        // first (`page.route` unshifts, playwright-core 1.64.1 coreBundle.js:63255), and the
        // HAR router answers every request its recording holds. Registered before it, this
        // handler would see only a build poll the recording lacks, and the page would be told
        // the recorded build rather than the build under test.
        await answerTheBuildPoll(page);
        // After the HAR router too, for the same reason: a read of several records the page
        // batched another way than the recording did is answered from the recording's members
        // (`readsBatchedAnotherWay`); every other request falls through to the HAR router.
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

      // Record mode alone reaches the harness, so its modules are loaded only here: a replay run
      // has no server, no database and no fakes, and `e2e/reset.ts` would spawn `psql` against a
      // database that does not exist.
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
