import { existsSync, readFileSync, writeFileSync, writeSync } from "node:fs";
import { join, relative, resolve } from "node:path";

import { keepTodaysConversation } from "@legion/dispatch-e2e/conversation-option";
import type { Harness as E2eHarness, HarnessProcess } from "@legion/dispatch-e2e/harness-start";
import { keepTodaysIssuePage } from "@legion/dispatch-e2e/issue-page-option";
import { sessionIds } from "@legion/dispatch-e2e/session-ids";
import type { SeededWorkspace } from "@legion/dispatch-e2e/workspace";
import { ownDatabase } from "@legion/test-fixtures/postgres";
import {
  type Browser,
  type BrowserContext,
  expect as baseExpect,
  devices,
  type Page,
} from "@playwright/test";
import { SQL } from "bun";

export const REPO = resolve(import.meta.dir, "../../..");
const WEB_DIST = join(
  process.env.DISPATCH_E2E_WEB_DIST ?? join(REPO, "packages/dispatch/web/dist"),
  "index.html"
);
export const WORK = join(import.meta.dir, ".work");

export const VIEWER = "alice";
export const expect = baseExpect.configure({ timeout: 15_000 });

export const STEP_TIMEOUT_MS = 120_000;

export class HarnessHang extends Error {}

export async function withinStepTimeout<T>(what: () => string, step: Promise<T>): Promise<T> {
  const { promise: timedOut, reject } = Promise.withResolvers<never>();
  const timer = setTimeout(
    () => reject(new HarnessHang(`${what()}: no answer in ${STEP_TIMEOUT_MS / 1000} s`)),
    STEP_TIMEOUT_MS
  );
  try {
    return await Promise.race([step, timedOut]);
  } finally {
    clearTimeout(timer);
  }
}

export interface Harness {
  readonly baseURL: string;
  reset(): Promise<void>;
}

async function dumpGoroutines(dispatch: HarnessProcess): Promise<void> {
  if (dispatch.log === undefined) return;
  const tail = readFileSync(dispatch.log, "utf8").split("\n").slice(-40).join("\n");
  console.error(`--- dispatch's last lines when the run stopped:\n${tail}`);
  const { child } = dispatch;
  if (child.pid === undefined || child.exitCode !== null || child.signalCode !== null) return;
  process.kill(child.pid, "SIGQUIT");
  await Promise.race([dispatch.drained, Bun.sleep(10_000)]);
  console.error(`--- dispatch's goroutines at that moment end ${relative(REPO, dispatch.log)}`);
}

async function reportPostgresExtensions(url: string): Promise<void> {
  const outputs = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
  if (!outputs) return;

  const sql = new SQL(url);
  try {
    const extensions = await sql`
      select current_database() as database, inet_server_port() as port,
        current_setting('server_version') as postgres,
        current_setting('shared_preload_libraries') as shared_preload_libraries,
        extname, extversion
      from pg_catalog.pg_extension
      where extname in ('vector', 'pg_textsearch')
      order by extname
    `;
    if (extensions.length !== 2) {
      throw new Error(
        `Screenshot database must have vector and pg_textsearch installed: ${JSON.stringify(extensions)}`
      );
    }
    writeFileSync(join(outputs, "postgres-docs-extensions.log"), `${JSON.stringify(extensions)}\n`);
  } finally {
    await sql.close();
  }
}

export async function withHarness<T>(body: (harness: Harness) => Promise<T>): Promise<T> {
  if (!existsSync(WEB_DIST)) {
    throw new Error(
      `${WEB_DIST} is missing: build the dashboard first (cd packages/dispatch && bun run build:web).`
    );
  }
  const database = await ownDatabase("docs_media");
  try {
    return await runHarness(database.url, database.drop, body);
  } finally {
    await database.drop();
  }
}

async function runHarness<T>(
  url: string,
  drop: () => Promise<void>,
  body: (harness: Harness) => Promise<T>
): Promise<T> {
  process.env.DATABASE_URL = url;
  delete process.env.DISPATCH_E2E_AGENT_SECRETS_URL;
  // No docs capture runs the browser suite's real-broker approval cases.
  process.env.DISPATCH_E2E_REAL_BROKER = "0";
  const { startHarness } = await import("@legion/dispatch-e2e/harness-start");
  const interrupted = new AbortController();
  const starting = startHarness({ logDir: join(WORK, "harness"), signal: interrupted.signal });
  const onSignal = () => {
    interrupted.abort();
    void starting
      .then(
        (started) => started.stop(),
        (error: unknown) => {
          try {
            writeSync(
              2,
              `docs/site/media/harness.ts: the harness start ended: ${error instanceof Error ? error.message : String(error)}\n`
            );
          } catch {}
        }
      )
      .finally(drop)
      .finally(() => process.exit(130));
  };
  process.once("SIGINT", onSignal);
  process.once("SIGTERM", onSignal);
  let started: E2eHarness | undefined;
  try {
    started = await starting;
    Object.assign(process.env, started.env);
    await reportPostgresExtensions(url);
    const { resetDatabase } = await import("@legion/dispatch-e2e/reset");
    return await body({
      baseURL: `http://127.0.0.1:${started.env.DISPATCH_E2E_PORT}`,
      reset: resetDatabase,
    });
  } catch (error) {
    const processes = started?.processes ?? [];
    const dispatch = processes.find((entry) => entry.listener.id === "dispatch");
    const hung = error instanceof HarnessHang;
    if (hung && dispatch !== undefined) await dumpGoroutines(dispatch);
    for (const entry of processes) {
      if ((hung && entry === dispatch) || entry.log === undefined) continue;
      if (entry.child.exitCode !== null && entry.child.exitCode !== 0) {
        const tail = readFileSync(entry.log, "utf8").split("\n").slice(-20).join("\n");
        console.error(
          `--- ${entry.listener.id} exited ${entry.child.exitCode}; last lines:\n${tail}`
        );
      }
    }
    throw error;
  } finally {
    process.off("SIGINT", onSignal);
    process.off("SIGTERM", onSignal);
    await started?.stop();
  }
}

export const dispatchApi = () => import("@legion/dispatch-e2e/api");
export const fakeEnvoy = () => import("@legion/dispatch-e2e/agents");

export interface DispatchWorkspace extends SeededWorkspace {
  readonly marginThread: { readonly commentId: string; readonly markId: string };
}

const WORKFLOW_REQUIREMENTS = `## Requirements

:::requirement{#r1}
One command starts Dispatch, the fake Envoy and the fake GitHub together, and opens a browser already signed in.
:::

:::requirement{#r2}
The corpus the seed writes holds a question of every kind a reader meets: an open one, a snoozed one, an answered one and a retracted one.
:::

:::requirement{#r3}
Each run starts from an empty database, so no run reads what the run before it left.
:::
`;

export async function seedDispatchWorkspace(): Promise<DispatchWorkspace> {
  const { seedWorkspace } = await import("@legion/dispatch-e2e/workspace");
  const { createComment, editArtifact, getIssue, getIssueCoverage } = await dispatchApi();
  const seedBoundMs = 15_000;
  const seeded = await seedWorkspace({ boundMs: seedBoundMs });
  const spec = (await getIssue(seeded.issues.workflow)).primary_artifact_id;
  await editArtifact(spec, {
    ops: [
      {
        after: "One command, a seeded corpus, a signed-in browser.",
        markdown: WORKFLOW_REQUIREMENTS,
        op: "insert",
      },
    ],
    summary: "Mark the requirements",
  });
  await expect
    .poll(async () => (await getIssueCoverage(seeded.issues.workflow)).requirements?.length ?? 0)
    .toBe(3);
  const comment = await createComment(
    seeded.issues.workflow,
    {
      anchor: { artifact: "spec", quote: "seeded corpus" },
      body: "Does the seeded corpus cover the snoozed and the retracted asks?",
    },
    {
      actor: { id: sessionIds.reviewer, kind: "session", origin: { session_title: "Reviewer" } },
      as: "agent",
    }
  );
  if (comment.anchor === null) throw new Error("seedDispatchWorkspace: the comment has no anchor");
  await createComment(seeded.issues.workflow, {
    body: "Yes: one of each, plus an ask on the Runbook document.",
    reply_to: comment.id,
  });
  return { ...seeded, marginThread: { commentId: comment.id, markId: comment.anchor.mark_id } };
}

export type Viewport = "desktop" | "phone";
export type Theme = "light" | "dark";

export interface ViewerOptions {
  readonly viewport: Viewport;
  readonly theme: Theme;
  readonly size?: { readonly width: number; readonly height: number };
  readonly deviceScaleFactor?: number;
  readonly recordVideo?: {
    readonly dir: string;
    readonly size: { readonly width: number; readonly height: number };
  };
}

const DESKTOP = { width: 1440, height: 900 };

export async function newViewerContext(
  browser: Browser,
  baseURL: string,
  options: ViewerOptions
): Promise<BrowserContext> {
  const { sessionCookieName, userHeaders } = await dispatchApi();
  const cookie = (await userHeaders(VIEWER)).Cookie;
  if (!cookie.startsWith(`${sessionCookieName}=`)) {
    throw new Error(`the dev sign-in answered an unexpected cookie: ${cookie.split("=")[0]}`);
  }
  const { defaultBrowserType: _engine, ...iphone } = devices["iPhone 13"];
  const device =
    options.viewport === "phone"
      ? iphone
      : { viewport: options.size ?? DESKTOP, deviceScaleFactor: 2 };
  const context = await browser.newContext({
    ...device,
    ...(options.deviceScaleFactor === undefined
      ? {}
      : { deviceScaleFactor: options.deviceScaleFactor }),
    baseURL,
    colorScheme: options.theme,
    reducedMotion: "reduce",
    ...(options.recordVideo === undefined ? {} : { recordVideo: options.recordVideo }),
  });
  await context.addCookies([
    { name: sessionCookieName, url: baseURL, value: cookie.slice(sessionCookieName.length + 1) },
  ]);
  await keepTodaysConversation(context, VIEWER);
  await keepTodaysIssuePage(context, VIEWER);
  return context;
}

export function pageErrors(page: Page): string[] {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  return errors;
}

export async function waitForSettled(page: Page): Promise<void> {
  await page.waitForFunction(() =>
    [...document.querySelectorAll('[aria-busy="true"]')].every(
      (element) => element.getClientRects().length === 0
    )
  );
  await page.waitForFunction(() => [...document.images].every((image) => image.complete));
  await page.evaluate(async () => {
    await document.fonts.ready;
    const painted = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => painted.resolve()));
    await painted.promise;
  });
}

export async function assertScreenClean(
  page: Page,
  errors: readonly string[],
  allowEmpty: readonly string[] = []
): Promise<void> {
  const problems = errors.map((message) => `page error: ${message}`);
  if ((await page.title()).startsWith("Not found"))
    problems.push(`not-found page at ${page.url()}`);
  for (const alert of await page.locator('[role="alert"]:visible').all()) {
    problems.push(`error on screen: ${(await alert.innerText()).trim() || "(no text)"}`);
  }
  for (const empty of await page.locator("section.border-dashed[aria-label]:visible").all()) {
    const label = (await empty.getAttribute("aria-label")) ?? "";
    if (!allowEmpty.includes(label)) problems.push(`empty state on screen: ${label}`);
  }
  if (problems.length > 0) throw new Error(problems.join("; "));
}
