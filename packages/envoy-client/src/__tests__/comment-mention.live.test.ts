import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { join } from "node:path";
import type { CommentRead } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import type { Server, SQL } from "bun";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

// A comment's --mention, --delivery and --session, a bare --reply-to, `read --comment` and the
// closing reason of `issue-update` over the whole path each travels: the real `dispatch` CLI of
// this checkout, run as a child process against a real Dispatch server of this checkout, on a
// database of its own. The unit rows (dispatch-execute.test.ts) prove the request the command
// builds from the flag, and the server's own Go rows prove what Dispatch does with a mention it is
// handed; neither proves that the field the command fills is the field the server records an
// attempt for, which is what the rows below post real comments to find out.

const { PATH: SHELL_PATH } = process.env;

/** The CLI entry the row runs, as an agent's shell reaches it: this checkout's own `dispatch`. */
const ENTRY = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");

/** The person who owns the project and the issue, as the server's header identity names them. */
const PERSON = "alice";
/** The session the CLI acts as, and so the comment's author. */
const SESSION = "session-comment-mention-live";
/** The project the row makes its issue in. */
const PROJECT = "MENTION";
/** The role the comment mentions. */
const TARGET = "role:legion-infra-infra-1-architect";
/** A session outside every direct conversation the rows below make. */
const OUTSIDER = "session-comment-mention-live-outsider";
/** The session a person's own token runs under, whose posts are the person's. */
const DESK = "session-comment-mention-live-desk";

// Reserved here, at the file's module scope: the file's own `afterAll` removes the stack's
// directory and the state directory once the `describe` below has ended.
const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "a comment's mention, posted by the real CLI against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;
    let listener: Server<undefined> | undefined;

    const { asPerson, createIssue, runAs } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: "# Design\n\nThe design, as it stands.\n",
      directories,
    });

    /** The real CLI's `dispatch comment` on the issue, run as an agent's shell runs it, and the
     *  id of the comment it posted. A refusal, or anything on standard error, fails the row. */
    async function comment(issue: string, body: string, mention: string): Promise<string> {
      if (stack === undefined) throw new Error("the Dispatch stack did not start");
      const argv = ["comment", "--issue", issue, "--body", body, "--mention", mention];
      const child = Bun.spawn([process.execPath, ENTRY, ...argv], {
        env: {
          ...bunCacheOff,
          PATH: SHELL_PATH,
          HOME: directories.state,
          DISPATCH_STATE_DIR: directories.state,
          DISPATCH_HOST: "omp",
          DISPATCH_SESSION_ID: SESSION,
          DISPATCH_URL: stack.url,
          DISPATCH_TOKEN: stack.token,
        },
        stdout: "pipe",
        stderr: "pipe",
      });
      const [stdout, stderr, code] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ]);
      if (code !== 0 || stderr !== "") {
        throw new Error(`dispatch comment on ${issue} exited ${code}: ${stderr}${stdout}`);
      }
      const posted = /^Posted comment ([0-9a-f-]{36})/.exec(stdout);
      if (posted?.[1] === undefined) throw new Error(`dispatch comment printed: ${stdout}`);
      return posted[1];
    }

    /** A stand-in of the Envoy listener. Dispatch asks it which sessions replaced the session a
     *  direct post reached before it judges another session's answer, and it names none. Every
     *  other route answers 503, as a listener that is down does, so each send waits as it would
     *  with no listener at all. */
    function serveListener(request: Request): Response {
      const { pathname } = new URL(request.url);
      const replaced = /^\/v1\/sessions\/([^/]+)\/successors$/.exec(pathname)?.[1];
      if (request.method === "GET" && replaced !== undefined) {
        return Response.json({
          session_id: decodeURIComponent(replaced),
          principal: "",
          successors: [],
        });
      }
      return Response.json(
        { error: `the stand-in listener serves no ${request.method} ${pathname}` },
        { status: 503 }
      );
    }

    beforeAll(async () => {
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

    test("--mention records one delivery attempt for its target", async () => {
      const issue = await createIssue(PROJECT, "Hand the design to its architect");

      const id = await comment(issue.key, "Over to you.", TARGET);

      // The mention's first attempt commits with the comment itself (createCommentFor), so the
      // read that follows the command's answer already holds it, whatever its send did since.
      const read = await asPerson<CommentRead>("GET", `/api/v1/comments/${id}`);
      const attempts = (read.comment.deliveries ?? []).filter(
        (attempt) => attempt.target === TARGET
      );
      // The line the run prints is what Dispatch recorded of the attempt.
      console.log(`comment ${id} delivery attempts for ${TARGET}: ${JSON.stringify(attempts)}`);
      expect(read.comment.mentions?.map((mention) => mention.target)).toEqual([TARGET]);
      expect(attempts).toHaveLength(1);
      expect(attempts[0]).toMatchObject({ comment_id: id, target: TARGET, attempt: 1 });
    }, 120_000);

    /** What `read` answers of the stack's database. */
    function database<T>(read: (db: SQL) => Promise<T>): Promise<T> {
      if (stack === undefined) throw new Error("the Dispatch stack did not start");
      return stack.readDatabase(read);
    }

    /** The posts of `session`'s direct conversations, oldest first. */
    const directPosts = (session: string) =>
      database(
        (db) => db<{ id: string; reply_to: string | null; issue_key: string | null }[]>`
          select id::text, reply_to::text, issue_key from comments
          where direct_session_id = ${session} order by created_at, id`
      );

    /** A personal token of the person, holding the person scope, minted once. */
    let personal: Promise<string> | undefined;
    const personsToken = (): Promise<string> => {
      personal ??= asPerson<{ token: string }>("POST", "/api/v1/me/agent-tokens", {
        name: "comment-mention-live",
        scopes: ["person"],
      }).then((minted) => minted.token);
      return personal;
    };

    /** The person's direct post to SESSION through the real CLI, and its id. */
    async function directPost(body: string): Promise<string> {
      const run = await runAs(
        DESK,
        "comment",
        ["--session", SESSION, "--body", body],
        await personsToken()
      );
      if (run.code !== 0 || run.stderr !== "") {
        throw new Error(
          `dispatch comment --session exited ${run.code}: ${run.stderr}${run.stdout}`
        );
      }
      const posted = /^Posted comment ([0-9a-f-]{36})/.exec(run.stdout);
      if (posted?.[1] === undefined) throw new Error(`dispatch comment printed: ${run.stdout}`);
      return posted[1];
    }

    test("--delivery btw records a btw attempt", async () => {
      const issue = await createIssue(PROJECT, "Hand the design over at the next turn");

      const run = await runAs(SESSION, "comment", [
        "--issue",
        issue.key,
        "--body",
        "When you are free.",
        "--mention",
        TARGET,
        "--delivery",
        "btw",
      ]);
      expect(run.code, run.stdout + run.stderr).toBe(0);
      const id = /^Posted comment ([0-9a-f-]{36})/.exec(run.stdout)?.[1] ?? "";

      const read = await asPerson<CommentRead>("GET", `/api/v1/comments/${id}`);
      const attempts = (read.comment.deliveries ?? []).filter(
        (attempt) => attempt.target === TARGET
      );
      console.log(`comment ${id} delivery attempts for ${TARGET}: ${JSON.stringify(attempts)}`);
      expect(attempts).toHaveLength(1);
      expect(attempts[0]).toMatchObject({ attempt: 1, delivery: "btw" });
    }, 120_000);

    test("--session records a direct post no issue shows", async () => {
      const root = await directPost("Is the build green?");

      expect(await directPosts(SESSION)).toContainEqual({
        id: root,
        reply_to: null,
        issue_key: null,
      });
      const comments = await database(
        (db) => db<{ issue_key: string | null; artifact_id: string | null }[]>`
          select issue_key, artifact_id::text from comments where id = ${root}`
      );
      expect(comments).toEqual([{ issue_key: null, artifact_id: null }]);
    }, 120_000);

    test("a bare --reply-to to a direct post is stored as its reply", async () => {
      const root = await directPost("Is the deploy done?");

      const run = await runAs(SESSION, "comment", ["--reply-to", root, "--body", "Done at noon."]);
      expect(run.code, run.stdout + run.stderr).toBe(0);

      const replies = (await directPosts(SESSION)).filter((post) => post.reply_to === root);
      expect(replies).toHaveLength(1);
      const authors = await database(
        (db) => db<{ author: { kind: string; id: string } }[]>`
          select author from comments where id = ${replies[0]?.id ?? ""}`
      );
      expect(authors[0]?.author).toMatchObject({ kind: "session", id: SESSION });
    }, 120_000);

    test("--session without the person scope is refused 403 and stores nothing", async () => {
      const before = await directPosts(SESSION);

      const run = await runAs(OUTSIDER, "comment", ["--session", SESSION, "--body", "Hello."]);

      expect(run.code).toBe(1);
      expect(run.stdout).toContain("OAUTH_SCOPE_REQUIRED");
      expect(await directPosts(SESSION)).toEqual(before);
    }, 120_000);

    test("--session with --mention session:C or --mention-role R is refused 400 and stores nothing", async () => {
      const token = await personsToken();
      const before = await directPosts(SESSION);

      for (const mention of [
        ["--mention", `session:${OUTSIDER}`],
        ["--mention-role", "legion-infra-infra-1-architect"],
      ]) {
        const run = await runAs(
          DESK,
          "comment",
          ["--session", SESSION, "--body", "Ask them too.", ...mention],
          token
        );
        expect(run.code, mention.join(" ")).toBe(1);
        expect(run.stdout, mention.join(" ")).toContain("MENTION_INPUT");
      }
      expect(await directPosts(SESSION)).toEqual(before);
    }, 120_000);

    test("a bare --reply-to from a session outside the direct conversation is refused 403 REPLY_FORBIDDEN and stores nothing", async () => {
      const root = await directPost("Can you look at the dashboard?");
      const before = await directPosts(SESSION);

      const run = await runAs(OUTSIDER, "comment", ["--reply-to", root, "--body", "Me too."]);

      expect(run.code).toBe(1);
      expect(run.stdout).toContain("REPLY_FORBIDDEN");
      expect(await directPosts(SESSION)).toEqual(before);
    }, 120_000);

    test("dispatch read --comment of the root shows the post and the session's answer", async () => {
      const root = await directPost("Which branch ships?");
      const answered = await runAs(SESSION, "comment", ["--reply-to", root, "--body", "main."]);
      expect(answered.code, answered.stdout + answered.stderr).toBe(0);

      const read = await runAs(SESSION, "read", ["--comment", root]);

      expect(read.code, read.stdout + read.stderr).toBe(0);
      expect(read.stdout).toContain("Body: Which branch ships?");
      expect(read.stdout).toContain(`· session ${SESSION}`);
      expect(read.stdout).toContain("Body: main.");
    }, 120_000);

    test("issue-update --reason stores the reason as a comment", async () => {
      const issue = await createIssue(PROJECT, "Close with a reason");

      const run = await runAs(SESSION, "issue-update", [
        "--issue",
        issue.key,
        "--status",
        "done",
        "--reason",
        "Shipped in the release.",
      ]);

      expect(run.code, run.stdout + run.stderr).toBe(0);
      const comments = await database(
        (db) => db<{ id: string }[]>`
          select id::text from comments
          where issue_key = ${issue.key} and body = 'Shipped in the release.'`
      );
      expect(comments).toHaveLength(1);
      expect(run.stdout).toContain(`reason posted as comment ${comments[0]?.id}`);
    }, 120_000);
  }
);
