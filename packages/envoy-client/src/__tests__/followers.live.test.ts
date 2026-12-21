import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import type { Server } from "bun";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

// `dispatch followers` over the whole path it reads through: the real `dispatch` CLI of this
// checkout, run as a child process against a real Dispatch server of this checkout, on a database
// of its own. The unit rows (followers-command.test.ts) prove the lines the command prints from
// an answer, and the server's own Go rows prove what Dispatch lists; neither proves that the
// sessions a real follow, a real comment and a real leave record are the lines the command prints,
// which is what the rows below write and read back. An issue's subscribers are the Envoy
// listener's to know, so the server reads them from a stand-in of the listener this file starts.

/** The person who owns the project and the issues, as the server's header identity names them. */
const PERSON = "alice";
/** The session that writes the thread's first comment, so the thread names it a writer. */
const WRITER = "session-followers-live-writer";
/** The session that follows the thread with `dispatch follow --comment` and wrote nothing in it. */
const FOLLOWER = "session-followers-live-follower";
/** The session that runs `dispatch followers`: it neither writes in the thread nor follows it. */
const READER = "session-followers-live-reader";
/** The session the stand-in listener names as subscribed to an issue, and the title it holds. */
const SUBSCRIBER = "session-followers-live-subscriber";
const SUBSCRIBER_TITLE = "Watch the followers issue";
/** The project the rows make their issues in. */
const PROJECT = "FOLLOWERS";

// Reserved here, at the file's module scope: the file's own `afterAll` removes the stack's
// directory and the state directory once the `describe` below has ended.
const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "dispatch followers, run by the real CLI against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;
    let listener: Server<undefined> | undefined;
    /** The issue whose topics the stand-in listener says SUBSCRIBER follows; none until a row
     *  names one. */
    let subscribedIssue: string | undefined;

    const { asPerson, createIssue, runAs } = dispatchCliLive({
      stack: () => stack,
      session: READER,
      person: PERSON,
      spec: "# Design\n\nThe design, as it stands.\n",
      directories,
    });

    /**
     * The stand-in of the Envoy listener Dispatch reads an issue's subscribers from: the two reads
     * that list make (`ListInterests` and `Sessions` in packages/envoy/internal/dispatch/envoy),
     * answered with SUBSCRIBER's interest in `subscribedIssue`'s topics and its live registration.
     * Any other request is answered 404, which no row here relies on.
     */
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

    /** The real CLI's `dispatch <command>` run as `session`, as an agent's shell runs it, and what
     *  it printed. A refusal, or anything on standard error, fails the row. */
    async function cli(session: string, command: string, args: readonly string[]): Promise<string> {
      const { code, stdout, stderr } = await runAs(session, command, args);
      if (code !== 0 || stderr !== "") {
        throw new Error(`dispatch ${command} as ${session} exited ${code}: ${stderr}${stdout}`);
      }
      return stdout.trimEnd();
    }

    beforeAll(async () => {
      // The deadline of the stack's waits to come up: this hook's own timeout, below.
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

      // The lines each run printed, for a reader of the run's log.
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
