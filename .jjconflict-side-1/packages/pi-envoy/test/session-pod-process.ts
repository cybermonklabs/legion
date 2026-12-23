#!/usr/bin/env bun
import { roleTopic } from "@legion/contracts";
import { exitProcess } from "@legion/envoy-client/process-exit";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { logger } from "@oh-my-pi/pi-utils";
import envoyExtension, { setNatsConnectForTests } from "../extensions/envoy";
import { REPORT_MARKER, type Report, runSessionPod } from "./session-pod-report";
import {
  createStandInHost,
  type EventHandler,
  processSessionContext,
  standInListenerFetch,
} from "./stand-in-host";

const [sessionID = "", mode] = process.argv.slice(2);
if (sessionID === "")
  throw new Error("session-pod-process.ts needs the id of the session it opens");

const lines: string[] = [];
logger.registerLogSink((entry) => {
  if (entry.message.startsWith("envoy: ENVOY_SESSION_ROLE ")) lines.push(entry.message);
});

function quietConnection() {
  let closed = false;
  const shut = Promise.withResolvers<void>();
  const waiting: (() => void)[] = [];
  const wake = () => {
    if (closed) shut.resolve();
    for (const resolve of waiting.splice(0)) resolve();
  };
  const silentUntil = (done: () => boolean) => ({
    [Symbol.asyncIterator]: () => ({
      next: async (): Promise<IteratorResult<never>> => {
        while (!done()) {
          const { promise, resolve } = Promise.withResolvers<void>();
          waiting.push(resolve);
          await promise;
        }
        return { done: true, value: undefined };
      },
    }),
  });
  return {
    isClosed: () => closed,
    closed: () => shut.promise,
    close: async () => {
      closed = true;
      wake();
    },
    drain: async () => {
      closed = true;
      wake();
    },
    status: () => silentUntil(() => closed),
    flush: async () => undefined,
    publish: () => undefined,
    subscribe: () => {
      let active = true;
      return {
        unsubscribe: () => {
          active = false;
          wake();
        },
        ...silentUntil(() => !active || closed),
      };
    },
  };
}

setNatsConnectForTests((async () => quietConnection()) as unknown as Parameters<
  typeof setNatsConnectForTests
>[0]);

const claims: { role: string; session_id: string }[] = [];
globalThis.fetch = standInListenerFetch((pathname, body) => {
  if (pathname !== "/v1/roles/set") return undefined;
  claims.push({ role: String(body.role), session_id: String(body.session_id) });
  return Response.json({
    session_id: body.session_id,
    machine_id: "test",
    dir: "/tmp/session-pod-process",
    topics: [roleTopic(String(body.role))],
  });
});

const { entries, handlers, pi } = createStandInHost();
const context = processSessionContext({ sessionID, cwd: "/tmp/session-pod-process", entries });

await envoyExtension(pi as unknown as PiApi);
const start: EventHandler | undefined = handlers.get("session_start");
if (start === undefined) throw new Error("the extension registered no session_start handler");
await start({}, context);

async function child(
  spawn: "no env" | "process.env",
  session: string
): Promise<Report & { readonly spawn: string }> {
  const report = await runSessionPod({
    session,
    ...(spawn === "process.env" ? { env: process.env } : {}),
  });
  return { spawn, ...report };
}

const children =
  mode === "spawn"
    ? await Promise.all([
        child("no env", `${sessionID}_no_env`),
        child("process.env", `${sessionID}_process_env`),
      ])
    : undefined;
const report: Report = {
  session: sessionID,
  claims,
  lines,
  ...(children === undefined ? {} : { children }),
};
console.log(`${REPORT_MARKER}${JSON.stringify(report)}`);
await exitProcess(0);
