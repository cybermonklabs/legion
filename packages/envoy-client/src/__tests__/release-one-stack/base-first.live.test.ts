import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { testCall } from "@legion/test-fixtures/test-call";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { startDispatchStack } from "../../../test/dispatch-stack";
import { startClaudeSession, startRecordingProxy } from "../../../test/release-one-stack";
import {
  BASE_ANSWER_LIMIT_MS,
  BASE_FIRST_ROW_BUDGET_MS,
  createStackHarness,
  DISPATCH_RELEASE_ONE_WEB_DIST,
  LEGION_TEST_CLAUDE,
  PERSON,
  running,
  stackEnabled,
} from "./stack-harness";

const harness = createStackHarness("base-first");
describe.skipIf(!stackEnabled)("release 1 beside the base on a local stack", () => {
  const {
    baseBinary,
    baseDirectory,
    baseKeyFillEnded,
    cleanup,
    dispatchServer,
    limitRow,
    phase,
    row,
    sessionStackAt,
  } = harness;
  let { envoy, identity, plugin } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ envoy, identity, plugin } = harness);
  });
  afterAll(() => harness.stop(), 5_000);

  row(
    "c-one-frame-family: S3 (Claude Code) answers a direct message a base process sent as a message frame at the head's message reply route",
    async () => {
      const listener = running(envoy, "the Envoy stack");
      const head = await phase("S3 declared Dispatch binary", dispatchServer);
      const base = await phase("S3 base Dispatch stack", () =>
        startDispatchStack({
          work: baseDirectory,
          binary: baseBinary(),
          ...(DISPATCH_RELEASE_ONE_WEB_DIST === undefined || DISPATCH_RELEASE_ONE_WEB_DIST === ""
            ? {}
            : { webDist: DISPATCH_RELEASE_ONE_WEB_DIST }),
          env: {
            ENVOY_URL: listener.envoyUrl,
            ENVOY_ACCOUNT_TOKEN_FILE: running(identity, "the listener identity").tokenFile,
            DISPATCH_SIGNING_KEY: fixtureSecret("sig"),
          },
        })
      );
      try {
        await phase("S3 base publisher hold", () =>
          until("the base to take the outbox's publisher hold", () =>
            readFileSync(base.log, "utf8").includes("dispatch outbox: took the publisher hold")
          )
        );
        await phase("S3 base key fill", () => baseKeyFillEnded(base));
        const headProcess = await phase("S3 head Dispatch process", () =>
          base.startProcess({ binary: head })
        );
        const headProxy = await phase("S3 head recording proxy", () =>
          startRecordingProxy(() => headProcess.url)
        );
        try {
          const s3 = await phase("Claude Code S3", () =>
            startClaudeSession(
              running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
              plugin,
              "S3",
              randomUUID(),
              sessionStackAt(headProxy.url, base.token),
              cleanup
            )
          );
          const sent = await fetch(`${base.url}/api/v1/agents/${s3.sid}/messages`, {
            method: "POST",
            headers: { "Content-Type": "application/json", "X-Dispatch-User": PERSON, ...testCall },
            body: JSON.stringify({
              body: `Which region is primary ${randomUUID()}`,
              delivery: "btw",
            }),
          });
          const text = await sent.text();
          expect(sent.status, text).toBe(201);
          const message = z.object({ id: z.string() }).parse(JSON.parse(text)).id;

          const limit = limitRow(BASE_ANSWER_LIMIT_MS);
          const answer = await until(
            `S3's answer to ${message} at the head's message reply route (no answer came within ${limit} ms)`,
            () =>
              headProxy.requests.find(
                (request) =>
                  request.method === "POST" &&
                  (request.path === `/api/v1/messages/${message}/reply` ||
                    request.path === `/api/v2/messages/${message}/replies`) &&
                  request.status < 300
              )
          );
          console.log(`S3 answered at ${answer.status} ${answer.method} ${answer.path}`);
          const reply = await until("the answer stored as the attempt's reply", async () => {
            const rows = await base.readDatabase(
              (db) => db<{ reply_id: string | null }[]>`
              select reply_id::text from comment_deliveries
              where comment_id = ${message} and target = ${`session:${s3.sid}`} and attempt = 1`
            );
            return rows[0]?.reply_id ?? undefined;
          });
          const author = await base.readDatabase(
            (db) => db<{ author: { kind: string; id: string } }[]>`
            select author from comments where id = ${reply}`
          );
          expect(author[0]?.author).toMatchObject({ kind: "session", id: s3.sid });
        } finally {
          await headProxy.stop();
        }
      } finally {
        await base.stop();
      }
    },
    BASE_FIRST_ROW_BUDGET_MS
  );
});
