/** The `test` a stubbed row takes, and the two modes it runs in.
 *
 *  A stubbed row runs in a real browser against a recording: the page and its assets come from
 *  the build under test over e2e/stub/static-server.ts, every `/api/v1/**`, `/api/github/**` and
 *  `/auth/whoami` answer comes from a committed HAR, `/ws/live` answers from the contract fixtures
 *  (e2e/stub/live-frames.ts), and there is no Go server, no Postgres, no fake listener, no
 *  sign-in and no database reset in the run at all.
 *
 *  A file that holds such rows is named `*.stub.e2e.ts`, which is the `testMatch` of both
 *  stubbed projects - `stub` and `stub-phone` - and every other project's `testIgnore`
 *  (e2e/playwright.config.ts). It declares its own `test` with `stubbed(seed)`:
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
 *  What a stubbed row may assert, and what it may not, is `packages/dispatch/README.md`, "The
 *  stubbed layer". The short of it: a row that writes and then reads its own write does not
 *  belong here, because the recording answers the refetch with the state recorded before the
 *  write and the row would pass while proving nothing.
 */
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";
import { test as base, type Page } from "@playwright/test";

import { answerTo, type LiveClientFrame } from "./live-frames";
import { type Har, normalise, retargeted, written } from "./recording";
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
  await page.routeWebSocket("**/ws/live", (socket) => {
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

/** Whether `url` is a page's names read: `GET /api/v1/reference-targets?leading_blocks=true`,
 *  which every reference label's name is read through (`referenceNameQuery`). */
function isNamesRead(url: URL): boolean {
  return (
    url.pathname === "/api/v1/reference-targets" &&
    url.searchParams.get("leading_blocks") === "true"
  );
}

/** Answers each names read from the members the recording holds for the addresses it asks,
 *  whichever recorded read answered each one.
 *
 *  The dashboard gathers into one names read every address its labels ask for until 150 ms pass
 *  with none new, and sends it at most 1,000 ms after the first (`referenceNameQuery`,
 *  `web/src/api/queries.ts`). Which addresses share a read therefore depends on when each label
 *  mounts, and a replay, whose every answer comes at once, does not repeat the record run's
 *  timing: it asks the same addresses in other batches, and the HAR router, which matches a
 *  request by its whole URL, aborts each batch the record run did not send. The labels of that
 *  batch then draw their written words in place of their names. A read that asks an address no
 *  recorded names read answered still falls through to the HAR router, which aborts it. */
async function answerTheNamesRead(page: Page, har: Har): Promise<void> {
  const members = new Map<string, unknown>();
  for (const { request, response } of har.log.entries) {
    const text = response.content.text;
    if (request.method !== "GET" || response.status !== 200 || text === undefined) continue;
    if (!isNamesRead(new URL(request.url))) continue;
    const body = response.content.encoding === "base64" ? Buffer.from(text, "base64") : text;
    const answer = JSON.parse(body.toString()) as {
      targets?: readonly { readonly ref: string }[] | null;
    };
    for (const member of answer.targets ?? []) members.set(member.ref, member);
  }
  if (members.size === 0) return;
  await page.route(isNamesRead, async (route) => {
    const refs = new URL(route.request().url()).searchParams.getAll("ref");
    if (route.request().method() !== "GET" || refs.some((ref) => !members.has(ref))) {
      await route.fallback();
      return;
    }
    await route.fulfill({ json: { targets: refs.map((ref) => members.get(ref)) } });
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
        await page.routeFromHAR(retargetedHar, {
          notFound: "abort",
          update: false,
          url: replayedRoutes,
        });
        // After the HAR router, deliberately: Playwright runs the last registered handler
        // first (`page.route` unshifts, playwright-core 1.64.1 coreBundle.js:63255), and the
        // HAR router with `notFound: "abort"` never falls through. Registered before it, these
        // handlers would never run: the build poll would be aborted rather than answered, and a
        // names read batched otherwise than the record run batched it would be aborted too.
        await answerTheBuildPoll(page);
        await answerTheNamesRead(page, JSON.parse(readFileSync(retargetedHar, "utf8")) as Har);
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
