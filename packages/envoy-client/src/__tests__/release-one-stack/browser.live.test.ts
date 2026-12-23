import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdir, readFile } from "node:fs/promises";
import * as path from "node:path";
import {
  answerOf,
  BROWSER_ROW,
  createStackHarness,
  running,
  SHELL_PATH,
  stackEnabled,
  TEST_TMPDIR,
} from "./stack-harness";

const harness = createStackHarness("browser");
describe.skipIf(!stackEnabled)("release 1 browser Send on a local stack", () => {
  const {
    answerOfAttempt,
    attemptsOf,
    directPost,
    directPosts,
    expectNoMessageRoute,
    postOf,
    recordedSince,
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

  test(BROWSER_ROW, async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const dispatch = running(stack, "the Dispatch stack");
    const before = new Set(await directPosts(s.sid));
    const work = process.env.TEST_UNDECLARED_OUTPUTS_DIR || TEST_TMPDIR || scratch;
    const report = path.join(work, "playwright.json");
    const output = path.join(work, "playwright");
    await mkdir(output, { recursive: true });
    const grep = BROWSER_ROW.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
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
        "--reporter=json",
        "--output",
        output,
      ],
      {
        cwd: path.resolve(import.meta.dir, "../../../../dispatch"),
        env: {
          ...process.env,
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
    const code = await child.exited;
    const child_output = async (): Promise<string> =>
      `${await readFile(path.join(work, "playwright.stdout"), "utf8").catch(() => "")}${await readFile(
        path.join(work, "playwright.stderr"),
        "utf8"
      ).catch(() => "")}`;
    expect(code, `the browser step exited ${code}:\n${await child_output()}`).toBe(0);

    interface ReportSuite {
      readonly specs?: readonly {
        readonly title: string;
        readonly tests: readonly { readonly status: string }[];
      }[];
      readonly suites?: readonly ReportSuite[];
    }
    const flatten = (suite: ReportSuite): { title: string; status: string }[] => [
      ...(suite.specs ?? []).flatMap((spec) =>
        spec.tests.map((each) => ({ title: spec.title, status: each.status }))
      ),
      ...(suite.suites ?? []).flatMap(flatten),
    ];
    const ran = (JSON.parse(await readFile(report, "utf8")) as ReportSuite).suites?.flatMap(
      flatten
    );
    expect(ran, `the browser step's report, which must hold ${BROWSER_ROW} passed alone`).toEqual([
      { title: BROWSER_ROW, status: "expected" },
    ]);

    const sent = (await directPosts(s.sid)).filter((id) => !before.has(id));
    expect(sent).toHaveLength(1);
    const post = sent[0] ?? "";
    const answer = await answerOfAttempt(post, `session:${s.sid}`);
    expect(answer).toMatchObject({ body: answerOf("S"), author: { kind: "session", id: s.sid } });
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
  });

  test("c-direct-post: S still answers a person's direct post after the browser step", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");

    const post = await directPost(s.sid, { body: `Is the release tagged ${randomUUID()}` });

    const answer = await answerOfAttempt(post.id, `session:${s.sid}`);
    expect(answer).toMatchObject({ body: answerOf("S"), author: { kind: "session", id: s.sid } });
    expect(wrote(mark, `/api/v1/comments/${post.id}/direct-replies`)).toHaveLength(1);
    expectNoMessageRoute(mark, "S's answer after the browser step");
  });
});
