import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdir, readFile } from "node:fs/promises";
import * as path from "node:path";
import { settled, timeLeft } from "@legion/test-fixtures/wait";
import {
  answerOf,
  BROWSER_ROW,
  createStackHarness,
  running,
  SHELL_PATH,
  stackEnabled,
  TEST_TMPDIR,
} from "./stack-harness";

/** The host's settings the browser step's toolchain reads: the test's own directories (Bazel's
 *  `TEST_*` and `RUNFILES_*`), Bun's and Playwright's settings, the browser the target declares and
 *  the e2e harness's own `DISPATCH_E2E_*`. No credential of the host is among them, so the step
 *  trades at no secrets broker of the host's. */
const BROWSER_HOST_SETTING =
  /^(?:HOME|TMPDIR|LANG|TZ|CI|NO_COLOR|DO_NOT_TRACK|PWTEST_CACHE_DIR|BUN_INSTALL_CACHE_DIR|(?:TEST|RUNFILES|PLAYWRIGHT|DISPATCH_E2E|LC|FONTCONFIG)_\w+)$/;

/** The browser step's row takes the lane's time against the short row after it by this weight:
 *  Playwright, Chromium and the e2e harness start inside it. */
const BROWSER_ROW_WEIGHT = 30;

/** What the browser row takes after Playwright's run: its exit, and the reads of S's take and
 *  answer. */
const BROWSER_STEP_END_MS = 2_500;

interface ReportStep {
  readonly title: string;
  readonly duration: number;
}
interface ReportSuite {
  readonly specs?: readonly {
    readonly title: string;
    readonly tests: readonly {
      readonly status: string;
      readonly results?: readonly {
        readonly duration: number;
        readonly steps?: readonly ReportStep[];
      }[];
    }[];
  }[];
  readonly suites?: readonly ReportSuite[];
}
interface Report {
  readonly stats?: { readonly duration?: number };
  readonly suites?: readonly ReportSuite[];
}
interface ReportRow {
  readonly title: string;
  readonly status: string;
  readonly durations: readonly string[];
}

function reportRows(suite: ReportSuite): ReportRow[] {
  return [
    ...(suite.specs ?? []).flatMap((spec) =>
      spec.tests.map((each) => ({
        title: spec.title,
        status: each.status,
        durations: (each.results ?? []).map(
          (result) =>
            `${result.duration} ms${(result.steps ?? [])
              .map((step) => `; ${step.title}: ${step.duration} ms`)
              .join("")}`
        ),
      }))
    ),
    ...(suite.suites ?? []).flatMap(reportRows),
  ];
}

const harness = createStackHarness("browser");
describe.skipIf(!stackEnabled)("release 1 browser Send on a local stack", () => {
  const {
    answerOfAttempt,
    attemptsOf,
    directPost,
    directPosts,
    expectNoMessageRoute,
    phase,
    postOf,
    recordedSince,
    row,
    scratch,
    session,
    wrote,
  } = harness;
  let { model, stack } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ model, stack } = harness);
  }, 45_000);
  afterAll(() => harness.stop(), 10_000);

  row(
    BROWSER_ROW,
    async () => {
      const mark = recordedSince(0).length;
      const s = session("S");
      const dispatch = running(stack, "the Dispatch stack");
      const before = new Set(await directPosts(s.sid));
      const work = process.env.TEST_UNDECLARED_OUTPUTS_DIR || TEST_TMPDIR || scratch;
      const report = path.join(work, "playwright.json");
      const output = path.join(work, "playwright");
      await mkdir(output, { recursive: true });
      const grep = BROWSER_ROW.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
      const childOutput = async (): Promise<string> =>
        `${await readFile(path.join(work, "playwright.stdout"), "utf8").catch(() => "")}${await readFile(
          path.join(work, "playwright.stderr"),
          "utf8"
        ).catch(() => "")}`;
      const child = Bun.spawn(
        [
          "bunx",
          "playwright",
          "test",
          "--config",
          "e2e/playwright.config.ts",
          "--project=chromium",
          "e2e/agents-direct-post.e2e.ts",
          "--grep",
          grep,
          "--retries=0",
          "--workers=1",
          "--reporter=line,json",
          // Playwright ends its own run before the row's waits do, so its report and its line
          // reporter say which step of the browser row the time went to.
          `--global-timeout=${Math.max(1_000, timeLeft() - BROWSER_STEP_END_MS)}`,
          "--output",
          output,
        ],
        {
          cwd: path.resolve(import.meta.dir, "../../../../dispatch"),
          env: {
            ...Object.fromEntries(
              Object.entries(process.env).filter(([name]) => BROWSER_HOST_SETTING.test(name))
            ),
            PATH: SHELL_PATH,
            PLAYWRIGHT_BASE_URL: dispatch.url,
            PLAYWRIGHT_JSON_OUTPUT_FILE: report,
            DISPATCH_E2E_REUSE_SERVERS: "1",
            DISPATCH_E2E_RELEASE_ONE_STACK: "1",
            DISPATCH_E2E_RELEASE_ONE_SESSION: s.sid,
            E2E_AGENT_TOKEN: dispatch.token,
          },
          stdout: Bun.file(path.join(work, "playwright.stdout")),
          stderr: Bun.file(path.join(work, "playwright.stderr")),
        }
      );
      const code = await phase("the browser step", () =>
        settled("the browser step's exit", child.exited).finally(() => child.kill())
      ).catch(async (error: unknown) => {
        throw new Error(
          `${error instanceof Error ? error.message : String(error)}\n${await childOutput()}`,
          { cause: error }
        );
      });
      const parsed = JSON.parse(await readFile(report, "utf8").catch(() => "{}")) as Report;
      const ran = parsed.suites?.flatMap(reportRows) ?? [];
      console.log(
        `release-one-stack browser: Playwright's run: ${parsed.stats?.duration ?? "unknown"} ms; ${ran
          .map((each) => `${each.title}: ${each.durations.join(", ")}`)
          .join("; ")}`
      );
      expect(code, `the browser step exited ${code}:\n${await childOutput()}`).toBe(0);
      expect(
        ran.map(({ title, status }) => ({ title, status })),
        `the browser step's report, which must hold ${BROWSER_ROW} passed alone`
      ).toEqual([{ title: BROWSER_ROW, status: "expected" }]);

      const sent = (await directPosts(s.sid)).filter((id) => !before.has(id));
      expect(sent).toHaveLength(1);
      const post = sent[0] ?? "";
      const answer = await answerOfAttempt(post, `session:${s.sid}`);
      expect(answer).toMatchObject({
        body: answerOf("S"),
        author: { kind: "session", id: s.sid },
      });
      const [attempt] = await attemptsOf(post);
      expect(attempt?.accepted_at).not.toBeNull();
      const stored = running(await postOf(post), `the post ${post}`).body;
      expect(
        running(model, "the stand-in model").turns.some(
          (turn) =>
            turn.label === "S" &&
            JSON.stringify(turn.request.body.messages ?? null).includes(
              JSON.stringify(stored).slice(1, -1)
            )
        ),
        "a turn of S that holds the body the take returned"
      ).toBe(true);
      expect(wrote(mark, `/api/v1/comments/${post}/deliveries/1/state`, "PUT")).toHaveLength(1);
      expect(wrote(mark, `/api/v1/comments/${post}/direct-replies`)).toHaveLength(1);
      expectNoMessageRoute(mark, "the browser's Send");
    },
    BROWSER_ROW_WEIGHT
  );

  row("c-direct-post: S still answers a person's direct post after the browser step", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");

    const post = await directPost(s.sid, { body: `Is the release tagged ${randomUUID()}` });

    const answer = await answerOfAttempt(post.id, `session:${s.sid}`);
    expect(answer).toMatchObject({ body: answerOf("S"), author: { kind: "session", id: s.sid } });
    expect(wrote(mark, `/api/v1/comments/${post.id}/direct-replies`)).toHaveLength(1);
    expectNoMessageRoute(mark, "S's answer after the browser step");
  });
});
