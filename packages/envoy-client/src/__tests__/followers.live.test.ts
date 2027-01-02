import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import type { Server } from "bun";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PERSON = "alice";
const WRITER = "session-followers-live-writer";
const FOLLOWER = "session-followers-live-follower";
const READER = "session-followers-live-reader";
const SUBSCRIBER = "session-followers-live-subscriber";
const SUBSCRIBER_TITLE = "Watch the followers issue";
const PROJECT = "FOLLOWERS";

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "dispatch followers, run by the real CLI against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;
    let envoy: Server<undefined> | undefined;
    let subscribedIssue: string | undefined;

    const { asPerson, createIssue, runAs } = dispatchCliLive({
      stack: () => stack,
      session: READER,
      person: PERSON,
      spec: "# Design\n\nThe design, as it stands.\n",
      directories,
    });

    async function serveEnvoy(request: Request): Promise<Response> {
      const question = new URL(request.url).pathname.replace("/__envoy/", "");
      const now = Date.now();
      switch (question) {
        case "follows": {
          const { subject } = (await request.json()) as { readonly subject: string };
          const topic = `notifications.dispatch.issue.${PROJECT}.${subscribedIssue}.`;
          return Response.json(
            subscribedIssue !== undefined && subject.startsWith(topic)
              ? [
                  {
                    session_id: SUBSCRIBER,
                    machine_id: "stand-in",
                    dir: "/workspace",
                    topics: [`${topic}>`],
                    updated_at: now,
                    last_seen: now,
                  },
                ]
              : []
          );
        }
        case "every-session":
        case "present":
          return Response.json([
            {
              session_id: SUBSCRIBER,
              stored_at: now,
              record: {
                session_id: SUBSCRIBER,
                client_instance_id: `the-process-of-${SUBSCRIBER}`,
                machine_id: "stand-in",
                host: "stand-in",
                dir: "/workspace",
                title: SUBSCRIBER_TITLE,
                capabilities: [],
              },
            },
          ]);
        default:
          return Response.json(
            {
              error: `the stand-in for Envoy answers no ${question}`,
              reason: "failed",
              retry_after_ms: 0,
            },
            { status: 503 }
          );
      }
    }

    async function cli(session: string, command: string, args: readonly string[]): Promise<string> {
      const { code, stdout, stderr } = await runAs(session, command, args);
      if (code !== 0 || stderr !== "") {
        throw new Error(`dispatch ${command} as ${session} exited ${code}: ${stderr}${stdout}`);
      }
      return stdout.trimEnd();
    }

    beforeAll(async () => {
      useRowGuard(600_000);
      envoy = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: serveEnvoy });
      stack = await startDispatchStack({
        work: directories.stack,
        env: { DISPATCH_TEST_ENVOY_STAND_IN: `http://127.0.0.1:${envoy.port}` },
      });
      await asPerson("POST", "/api/v2/projects", { key: PROJECT, name: `${PROJECT} project` });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
      await envoy?.stop(true);
    }, 60_000);

    // If this test fails because it is brittle, delete it.
    test("--comment prints the thread's writer and explicit follower, and neither once each left", async () => {
      const issue = await createIssue(PROJECT, "List who follows a thread");
      const posted = await cli(WRITER, "comment", [
        "--issue",
        issue.key,
        "--body",
        "Who hears this?",
      ]);
      const id = /^Posted comment ([0-9a-f-]{36})/.exec(posted)?.[1];
      if (id === undefined) throw new Error(`dispatch comment printed: ${posted}`);
      await cli(FOLLOWER, "follow", ["--comment", id]);
      const followers = () => cli(READER, "followers", ["--comment", id]);

      const both = await followers();
      await cli(FOLLOWER, "unfollow", ["--comment", id]);
      const writerAlone = await followers();
      await cli(WRITER, "unfollow", ["--comment", id]);
      const none = await followers();

      console.log(`dispatch followers --comment ${id}:\n${both}\n--\n${writerAlone}\n--\n${none}`);
      expect(both).toBe(
        [
          `Thread of comment ${id}: 2 followers`,
          `${WRITER} writer -`,
          `${FOLLOWER} explicit -`,
        ].join("\n")
      );
      expect(writerAlone).toBe(
        [`Thread of comment ${id}: 1 followers`, `${WRITER} writer -`].join("\n")
      );
      expect(none).toBe(`Thread of comment ${id}: 0 followers`);
    }, 120_000);

    // If this test fails because it is brittle, delete it.
    test("--issue prints the session that Envoy names as subscribed", async () => {
      const issue = await createIssue(PROJECT, "List who subscribes to an issue");
      subscribedIssue = issue.key;

      const printed = await cli(READER, "followers", ["--issue", issue.key]);

      console.log(`dispatch followers --issue ${issue.key}:\n${printed}`);
      expect(printed).toBe(
        [`${issue.key}: 1 subscribers`, `${SUBSCRIBER} live ${SUBSCRIBER_TITLE}`].join("\n")
      );
    }, 120_000);
  }
);
