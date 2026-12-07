/** `bun e2e/tools/upload-line/drive-page.ts --url=<origin> --size=<bytes> --patience-ms=<ms>
 *  [--issue=<key>] [--name=<file>] [--sign-in=<url>] [--proxy=<host>:<port>]`: one upload from the
 *  web app's write path in Chromium, for INFRA-5478's checks `k-forced` and `k-e2e`.
 *
 *  It opens the issue's Artifacts tab (`/issues/<issue>/artifacts`, CORE-1 when absent) of the
 *  web app `--url` serves - the stand-in's, which serves the built web app of the tree under test
 *  (`stand-in.ts --web-dist`), or a real Dispatch's - sets `--size` bytes as `--name`
 *  (`UPLOAD_NAME` when absent) on its `Upload artifact` input and presses Upload, as
 *  `e2e/keyed-writes.e2e.ts` drives an upload. The
 *  page's own write path runs the upload, with its own silence bound (`KEYED_SEND_ATTEMPT_MS`,
 *  15 s), and retries it under its key for as long as it is let: a page gives up on no write of
 *  its own. So the driver waits `--patience-ms` from the press for an attempt Dispatch answers
 *  2xx, and the upload is `unfinished` once that has passed without one. `--sign-in` is a URL the
 *  browser context reads first, as `e2e/users.ts` signs in (`devSignInPath` of `e2e/api.ts`).
 *  `--proxy` is Chromium's HTTP proxy for every request, loopback included
 *  (`--proxy-bypass-list=<-loopback>`): the page then reaches Dispatch at its own origin through
 *  the proxy (`run-e2e.ts` puts `proxy.ts` there), which a plain request passes through as it is
 *  sent; its live socket asks the proxy for a tunnel (`CONNECT`), which `proxy.ts` does not open,
 *  so the page runs with its live socket down, which no upload reads.
 *
 *  It prints one JSON line (`PageUpload`): each attempt the page sent (its key, when it began and
 *  ended, and how: `answered <status>` or `failed: <Chromium's error>`), the asks of how much
 *  Dispatch has read by status, the time from the press to the end and how it ended: `landed`,
 *  `unfinished`, or `driver failed` with the error, for a page that never reached the press. It
 *  exits 0 once it has printed that line, and 2 for a bad command line. Chromium is Playwright's
 *  (`bun run e2e:install` downloads it). `run-matrix.ts` runs it for each Chromium case. */
import { parseArgs } from "node:util";

import { chromium, type Request } from "@playwright/test";

import {
  type DriverAsks,
  type DriverAttempt,
  errorText,
  type Mutable,
  RECEIVED_PATH,
  UPLOAD_NAME,
  wholeArgument,
} from "./kit";

export interface PageUpload {
  readonly client: "Chromium";
  readonly url: string;
  readonly issue: string;
  readonly size: number;
  readonly patienceMs: number;
  readonly startedAt: number;
  readonly endedAt: number;
  readonly ms: number;
  readonly ended: "landed" | "unfinished" | "driver failed";
  readonly error: string | null;
  readonly attempts: readonly DriverAttempt[];
  readonly asks: DriverAsks;
}

export interface PageDrive {
  readonly url: string;
  readonly issue: string;
  readonly size: number;
  readonly patienceMs: number;
  readonly name?: string | undefined;
  readonly signIn?: string | undefined;
  /** Chromium's HTTP proxy, as `<host>:<port>`. */
  readonly proxy?: string | undefined;
}

export async function drivePage(drive: PageDrive): Promise<PageUpload> {
  const uploadPath = `/api/v1/issues/${drive.issue}/artifacts`;
  const attempts: Mutable<DriverAttempt>[] = [];
  const sent = new Map<Request, Mutable<DriverAttempt>>();
  const asks: DriverAsks = { sent: 0, answered: {}, failed: 0 };
  const { promise: landed, resolve: land } = Promise.withResolvers<"landed">();
  const asked = (request: Request): boolean =>
    request.method() === "GET" && RECEIVED_PATH.test(new URL(request.url()).pathname);

  const browser = await chromium.launch(
    drive.proxy === undefined
      ? {}
      : { args: [`--proxy-server=http://${drive.proxy}`, "--proxy-bypass-list=<-loopback>"] }
  );
  let startedAt = Date.now();
  let endedAt = startedAt;
  let ended: PageUpload["ended"] = "unfinished";
  let error: string | null = null;
  try {
    const context = await browser.newContext({ baseURL: drive.url });
    if (drive.signIn !== undefined) {
      const signedIn = await context.request.get(drive.signIn, { maxRedirects: 0 });
      if (signedIn.status() >= 400) {
        throw new Error(`the sign-in at ${drive.signIn} answered ${signedIn.status()}`);
      }
    }
    const page = await context.newPage();
    page.on("request", (request) => {
      if (asked(request)) {
        asks.sent += 1;
        return;
      }
      if (request.method() !== "POST" || new URL(request.url()).pathname !== uploadPath) return;
      const attempt: Mutable<DriverAttempt> = {
        n: attempts.length + 1,
        key: request.headers()["idempotency-key"] ?? null,
        startedAt: Date.now(),
        endedAt: null,
        ended: null,
      };
      attempts.push(attempt);
      sent.set(request, attempt);
    });
    page.on("response", (response) => {
      const request = response.request();
      if (asked(request)) {
        asks.answered[response.status()] = (asks.answered[response.status()] ?? 0) + 1;
        return;
      }
      const attempt = sent.get(request);
      if (attempt === undefined) return;
      attempt.endedAt = Date.now();
      attempt.ended = `answered ${response.status()}`;
      if (response.ok()) land("landed");
    });
    page.on("requestfailed", (request) => {
      if (asked(request)) {
        asks.failed += 1;
        return;
      }
      const attempt = sent.get(request);
      if (attempt === undefined) return;
      attempt.endedAt = Date.now();
      attempt.ended = `failed: ${request.failure()?.errorText ?? "no reason given"}`;
    });

    await page.goto(`/issues/${encodeURIComponent(drive.issue)}/artifacts`);
    await page.getByLabel("Upload artifact").setInputFiles({
      buffer: Buffer.alloc(drive.size, 97),
      mimeType: "application/octet-stream",
      name: drive.name ?? UPLOAD_NAME,
    });
    startedAt = Date.now();
    await page.getByRole("button", { exact: true, name: "Upload" }).click();
    const { promise: outwaited, resolve: outwait } = Promise.withResolvers<"unfinished">();
    const patience = setTimeout(() => outwait("unfinished"), drive.patienceMs);
    ended = await Promise.race([landed, outwaited]);
    endedAt = Date.now();
    clearTimeout(patience);
  } catch (thrown) {
    endedAt = Date.now();
    ended = "driver failed";
    error = errorText(thrown);
  } finally {
    await browser.close();
  }
  return {
    client: "Chromium",
    url: drive.url,
    issue: drive.issue,
    size: drive.size,
    patienceMs: drive.patienceMs,
    startedAt,
    endedAt,
    ms: endedAt - startedAt,
    ended,
    error,
    attempts,
    asks,
  };
}

const usage =
  "usage: bun e2e/tools/upload-line/drive-page.ts --url=<origin> --size=<bytes> " +
  "--patience-ms=<ms> [--issue=<key>] [--name=<file>] [--sign-in=<url>] [--proxy=<host>:<port>]";

/** The command line's drive, or the usage and exit 2. */
function readArguments(): PageDrive {
  try {
    const { values } = parseArgs({
      options: {
        url: { type: "string" },
        size: { type: "string" },
        "patience-ms": { type: "string" },
        issue: { type: "string" },
        name: { type: "string" },
        "sign-in": { type: "string" },
        proxy: { type: "string" },
      },
      strict: true,
    });
    if (values.url === undefined) throw new Error("--url names the origin that serves the page");
    if (values.proxy !== undefined && !/^[^:/]+:\d+$/.test(values.proxy)) {
      throw new Error(`--proxy takes <host>:<port>, not ${values.proxy}`);
    }
    return {
      url: values.url,
      issue: values.issue ?? "CORE-1",
      size: wholeArgument("size", values.size),
      patienceMs: wholeArgument("patience-ms", values["patience-ms"]),
      name: values.name,
      signIn: values["sign-in"],
      proxy: values.proxy,
    };
  } catch (error) {
    console.error(`${error instanceof Error ? error.message : error}\n${usage}`);
    process.exit(2);
  }
}

if (import.meta.main) {
  console.log(JSON.stringify(await drivePage(readArguments())));
}
