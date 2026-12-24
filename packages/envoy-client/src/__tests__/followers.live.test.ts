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
    let listener: Server<undefined> | undefined;
    let subscribedIssue: string | undefined;

    const { asPerson, createIssue, runAs } = dispatchCliLive({
      stack: () => stack,
      session: READER,
      person: PERSON,
      spec: "# Design\n\nThe design, as it stands.\n",
      directories,
    });

    function serveListener(request: Request): Response {
      const { pathname } = new URL(request.url);
      const now = Date.now();
      if (request.method === "GET" && pathname === "/v1/interests/") {
        return Response.json(
          subscribedIssue === undefined
            ? []
            : [
                {
                  session_id: SUBSCRIBER,
                  machine_id: "stand-in",
                  dir: "/workspace",
                  topics: [`notifications.dispatch.issue.${PROJECT}.${subscribedIssue}.>`],
                  updated_at: now,
                  last_seen: now,
                },
              ]
        );
      }
      if (request.method === "GET" && pathname === "/v1/sessions") {
        return Response.json([
          {
            session_id: SUBSCRIBER,
            state: "live",
            machine_id: "stand-in",
            host: "stand-in",
            dir: "/workspace",
            port: 0,
            title: SUBSCRIBER_TITLE,
            capabilities: [],
            self_subscribed: false,
            topics: [],
            roles: [],
            updated_at: now,
            last_seen: now,
            delivery: "consumer",
          },
        ]);
      }
      return Response.json(
        { error: `the stand-in listener serves no ${request.method} ${pathname}` },
        { status: 404 }
      );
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
      listener = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: serveListener });
      stack = await startDispatchStack({
        work: directories.stack,
        env: { ENVOY_URL: `http://127.0.0.1:${listener.port}` },
      });
      await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: `${PROJECT} project` });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
      await listener?.stop(true);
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
    test("--issue prints the session the Envoy listener names as subscribed", async () => {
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
