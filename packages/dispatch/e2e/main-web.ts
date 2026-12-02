/**
 * The `main` side of the rows that read this part's pages against `main`'s in one run, on one
 * seed and against one database (dispatch://INFRA-6758, c-fixes rows 29 and 31).
 *
 * A row calls `startMainWeb()`, opens a page at the origin it answers, and reads that page as it
 * reads its own: the pages come from a web build of `main`, everything else is the run's own
 * server (`e2e/main-web-proxy.ts`). The run's sign-in carries there untouched, since a cookie of
 * 127.0.0.1 is held for every port of it.
 *
 * The build is the run's input, under `DISPATCH_E2E_WEB_DIST_MAIN`: a path, absolute or read from
 * packages/dispatch, of a `web/dist` built from `main`'s tip. A run that names none is refused
 * with the step that makes one (`MAIN_WEB_STEP`), because a row that compared with a constant
 * instead would no longer be reading `main`.
 */
import { existsSync } from "node:fs";
import { isAbsolute, resolve } from "node:path";
import type { Readable } from "node:stream";
import { fileURLToPath } from "node:url";

import { baseUrl } from "./api";
import { Supervisor } from "./local-instance-support";

/** The run's input: where `main`'s web build stands. */
export const MAIN_WEB_DIST_VARIABLE = "DISPATCH_E2E_WEB_DIST_MAIN";

/** The step a run takes before it can run these rows, named in every refusal below so the one
 *  who meets it needs nothing else. */
export const MAIN_WEB_STEP = [
  `${MAIN_WEB_DIST_VARIABLE} must name a web build of \`main\`'s tip (a \`web/dist\` directory),`,
  "absolute or read from packages/dispatch. Build it beside this one, from a worktree of",
  "`main`: `git worktree add --detach <dir> <main sha> && cd <dir> && bun install",
  "--frozen-lockfile && (cd packages/contracts && bun run build:dispatch) && (cd",
  "packages/dispatch && bun run build:web)`, then point the variable at",
  "`<dir>/packages/dispatch/web/dist`.",
].join(" ");

const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));
const script = (name: string) => fileURLToPath(new URL(`./${name}`, import.meta.url));

/** How many of the proxy's last lines a refusal quotes. */
const tailLines = 20;

/** `main`'s web build for this run, refusing a run that names none or names a directory that
 *  holds no page. */
export function mainWebDist(): string {
  const named = process.env[MAIN_WEB_DIST_VARIABLE];
  if (named === undefined || named === "") {
    throw new Error(`${MAIN_WEB_DIST_VARIABLE} is unset. ${MAIN_WEB_STEP}`);
  }
  const dist = isAbsolute(named) ? named : resolve(dispatchPackage, named);
  if (!existsSync(resolve(dist, "index.html"))) {
    throw new Error(
      `${MAIN_WEB_DIST_VARIABLE} names ${dist}, which holds no index.html. ${MAIN_WEB_STEP}`
    );
  }
  return dist;
}

/** One running `main` origin: where to open its pages, and how to end it. */
export interface MainWeb {
  /** The origin a page of `main`'s build is opened at. */
  readonly origin: string;
  /** Ends the proxy; a row calls it however it ends. */
  stop(): Promise<void>;
}

/** Starts the proxy and answers once it serves, naming how it exited and its last lines where it
 *  never did. */
export async function startMainWeb(): Promise<MainWeb> {
  const dist = mainWebDist();
  const supervisor = new Supervisor();
  const running = supervisor.startPiped(
    "the main-web proxy",
    ["bun", script("main-web-proxy.ts"), dist, baseUrl],
    dispatchPackage,
    process.env
  );
  const tail: string[] = [];
  const found = Promise.withResolvers<string>();
  let port: string | undefined;
  const see = (line: string) => {
    tail.push(line);
    if (tail.length > tailLines) tail.shift();
    if (port !== undefined) return;
    port = /^main-web proxy listening port=(\d+) /.exec(line)?.[1];
    if (port !== undefined) found.resolve(port);
  };
  const read = async (stream: Readable) => {
    const decoder = new TextDecoder();
    let partial = "";
    for await (const chunk of stream as AsyncIterable<Uint8Array>) {
      const lines = (partial + decoder.decode(chunk, { stream: true })).split("\n");
      partial = lines.pop() ?? "";
      for (const line of lines) see(line);
    }
    partial += decoder.decode();
    if (partial !== "") see(partial);
  };
  void Promise.allSettled([read(running.child.stdout), read(running.child.stderr)]).then(
    async () => {
      if (port !== undefined) return;
      const code = await running.exited.catch((error: unknown) => String(error));
      found.reject(
        new Error(
          `the main-web proxy exited ${code ?? running.child.signalCode} before it served:\n${tail.join("\n")}`
        )
      );
    }
  );
  try {
    const served = await found.promise;
    return {
      origin: `http://127.0.0.1:${served}`,
      stop: async () => {
        await supervisor.stop();
      },
    };
  } catch (error) {
    await supervisor.stop();
    throw error;
  }
}
