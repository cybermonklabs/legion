import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { join } from "node:path";
import type { CommentRead } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import type { Server, SQL } from "bun";
import {
  dispatchCliLive,
  type UploadedDocument,
  useDispatchCliDirectories,
} from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const { PATH: SHELL_PATH } = process.env;

const ENTRY = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");

const PERSON = "alice";
const SESSION = "session-comment-mention-live";
const PROJECT = "MENTION";
const TARGET = "role:legion-infra-infra-1-architect";
const OUTSIDER = "session-comment-mention-live-outsider";
const DESK = "session-comment-mention-live-desk";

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
      useRowGuard(600_000);
      listener = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: serveListener });
      stack = await startDispatchStack({
        work: directories.stack,
        env: { ENVOY_URL: `http://127.0.0.1:${listener.port}` },
      });
      await asPerson("POST", "/api/v2/projects", { key: PROJECT, name: `${PROJECT} project` });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
      await listener?.stop(true);
    }, 60_000);

    test("--mention records one delivery attempt for its target", async () => {
      const issue = await createIssue(PROJECT, "Hand the design to its architect");

      const id = await comment(issue.key, "Over to you.", TARGET);

      const read = await asPerson<CommentRead>("GET", `/api/v1/comments/${id}`);
      const attempts = (read.comment.deliveries ?? []).filter(
        (attempt) => attempt.target === TARGET
      );
      console.log(`comment ${id} delivery attempts for ${TARGET}: ${JSON.stringify(attempts)}`);
      expect(read.comment.mentions?.map((mention) => mention.target)).toEqual([TARGET]);
      expect(attempts).toHaveLength(1);
      expect(attempts[0]).toMatchObject({ comment_id: id, target: TARGET, attempt: 1 });
    }, 120_000);

    test("a bare --reply-to to an issue's comment is stored as its reply on that issue", async () => {
      const issue = await createIssue(PROJECT, "Choose the branch that ships");
      const root = await comment(issue.key, "Which branch ships?", TARGET);

      const run = await runAs(SESSION, "comment", ["--reply-to", root, "--body", "main."]);

      expect(run.code, run.stdout + run.stderr).toBe(0);
      const { replies } = await asPerson<CommentRead>("GET", `/api/v1/comments/${root}`);
      expect(replies).toMatchObject([
        {
          issue_key: issue.key,
          reply_to: root,
          body: "main.",
          author: { kind: "session", id: SESSION },
        },
      ]);
    });

    test("--reply-to takes a block of a comment on a document whose name holds #", async () => {
      const { artifact } = await asPerson<UploadedDocument>(
        "POST",
        `/api/v1/projects/${PROJECT}/artifacts`,
        { name: "C# notes.md", content: "# Notes\n\nKeep the cache small.\n" }
      );
      const { id: root } = await asPerson<{ id: string }>(
        "POST",
        `/api/v1/artifacts/${artifact.id}/comments`,
        { body: "How small?\n\nAnd for how long?" }
      );
      const reply = (replyTo: string) =>
        runAs(SESSION, "comment", ["--reply-to", replyTo, "--body", "An hour."]);
      const thread = `dispatch://${PROJECT}/artifact/C# notes.md/comment/${root}`;

      const taken = await reply(`${thread}#b-b2`);
      const refused = await Promise.all(
        [
          `dispatch://${PROJECT}/artifact/F# notes.md/comment/${root}#b-b2`,
          `${thread}#b-b9`,
          `dispatch://${PROJECT}-999/comment/${root}#b-b2`,
        ].map(reply)
      );

      expect(taken.code, taken.stdout + taken.stderr).toBe(0);
      expect(refused.map(({ code, stdout, stderr }) => `${code} ${stdout}${stderr}`)).toEqual([
        expect.stringMatching(/^1 .*"F# notes\.md" not found/),
        expect.stringMatching(/^1 INVALID_COMMENT: .*\bb9\b/),
        expect.stringMatching(/^1 NOT_FOUND: /),
      ]);
      const { replies } = await asPerson<CommentRead>("GET", `/api/v1/comments/${root}`);
      expect(replies).toMatchObject([
        {
          artifact_id: artifact.id,
          reply_to: root,
          reply_block: { block_id: "b2" },
          body: "An hour.",
        },
      ]);
    });

    test("dispatch read --comment prints an issue comment's thread", async () => {
      const issue = await createIssue(PROJECT, "Say when the deploy is done");
      const root = await comment(issue.key, "Is the deploy done?", TARGET);
      const answered = await runAs(SESSION, "comment", [
        "--issue",
        issue.key,
        "--reply-to",
        root,
        "--body",
        "Done at noon.",
      ]);
      expect(answered.code, answered.stdout + answered.stderr).toBe(0);

      const read = await runAs(SESSION, "read", ["--comment", root]);

      expect(read.code, read.stdout + read.stderr).toBe(0);
      expect(read.stdout).toContain("Body: Is the deploy done?");
      expect(read.stdout).toContain(`· session ${SESSION}`);
      expect(read.stdout).toContain("Body: Done at noon.");
    });

    function database<T>(read: (db: SQL) => Promise<T>): Promise<T> {
      if (stack === undefined) throw new Error("the Dispatch stack did not start");
      return stack.readDatabase(read);
    }

    const directPosts = (session: string) =>
      database(
        (db) => db<{ id: string; reply_to: string | null; issue_key: string | null }[]>`
          select id::text, reply_to::text, issue_key from comments
          where direct_session_id = ${session} order by created_at, id`
      );

    let personal: Promise<string> | undefined;
    const personsToken = (): Promise<string> => {
      personal ??= asPerson<{ token: string }>("POST", "/api/v1/me/agent-tokens", {
        name: "comment-mention-live",
        scopes: ["person"],
      }).then((minted) => minted.token);
      return personal;
    };

    async function directPost(body: string): Promise<string> {
      const run = await runAs(
        DESK,
        "comment",
        ["--session", SESSION, "--body", body],
        undefined,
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
    });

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
    });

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
    });

    test("--session without the person scope is refused 403 and stores nothing", async () => {
      const before = await directPosts(SESSION);

      const run = await runAs(OUTSIDER, "comment", ["--session", SESSION, "--body", "Hello."]);

      expect(run.code).toBe(1);
      expect(run.stdout).toContain("OAUTH_SCOPE_REQUIRED");
      expect(await directPosts(SESSION)).toEqual(before);
    });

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
          undefined,
          token
        );
        expect(run.code, mention.join(" ")).toBe(1);
        expect(run.stdout, mention.join(" ")).toContain("MENTION_INPUT");
      }
      expect(await directPosts(SESSION)).toEqual(before);
    });

    test("a bare --reply-to from a session outside the direct conversation is refused 403 REPLY_FORBIDDEN and stores nothing", async () => {
      const root = await directPost("Can you look at the dashboard?");
      const before = await directPosts(SESSION);

      const run = await runAs(OUTSIDER, "comment", ["--reply-to", root, "--body", "Me too."]);

      expect(run.code).toBe(1);
      expect(run.stdout).toContain("REPLY_FORBIDDEN");
      expect(await directPosts(SESSION)).toEqual(before);
    });

    test("dispatch read --comment of the root shows the post and the session's answer", async () => {
      const root = await directPost("Which branch ships?");
      const answered = await runAs(SESSION, "comment", ["--reply-to", root, "--body", "main."]);
      expect(answered.code, answered.stdout + answered.stderr).toBe(0);

      const read = await runAs(SESSION, "read", ["--comment", root]);

      expect(read.code, read.stdout + read.stderr).toBe(0);
      expect(read.stdout).toContain("Body: Which branch ships?");
      expect(read.stdout).toContain(`· session ${SESSION}`);
      expect(read.stdout).toContain("Body: main.");
    });

    async function threadsOf(issue: string, person: "in" | "none"): Promise<string> {
      return JSON.stringify(
        await asPerson("GET", `/api/v2/issues/${issue}/comment-threads?person=${person}`)
      );
    }

    const reasonsOf = (issue: string, reason: string) =>
      database(
        (db) => db<{ id: string }[]>`
          select id::text from comments where issue_key = ${issue} and body = ${reason}`
      );

    const closeCall = (issue: string, reason: string, ...more: readonly string[]) => [
      "--issue",
      issue,
      "--status",
      "done",
      "--reason",
      reason,
      ...more,
    ];

    test("the reason of issue-update stands with the threads of the issue's people, as the comment that the answer names", async () => {
      const issue = await createIssue(PROJECT, "Close with a reason");
      const reason = "Shipped in the release.";

      const run = await runAs(SESSION, "issue-update", closeCall(issue.key, reason));

      console.log(`close: exit ${run.code}\n${run.stdout}${run.stderr}`);
      expect(run.code, run.stdout + run.stderr).toBe(0);
      const comments = await reasonsOf(issue.key, reason);
      expect(comments).toHaveLength(1);
      const id = comments[0]?.id ?? "";
      expect(run.stdout).toContain(
        `reason posted as comment ${id} (dispatch://${issue.key}/comment/${id}); status in_progress -> done`
      );
      expect(await threadsOf(issue.key, "in")).toContain(id);
      expect(await threadsOf(issue.key, "none")).not.toContain(id);
    });

    test("a close with the issues under it names its reason and not Dispatch's own comment", async () => {
      const parent = await createIssue(PROJECT, "Close with a child");
      const child = await createIssue(PROJECT, "Closed with its parent", parent.key);
      const reason = "Shipped with its child.";

      const run = await runAs(
        SESSION,
        "issue-update",
        closeCall(parent.key, reason, "--include-children"),
        undefined,
        await personsToken()
      );

      console.log(`close with a child: exit ${run.code}\n${run.stdout}${run.stderr}`);
      expect(run.code, run.stdout + run.stderr).toBe(0);
      const comments = await reasonsOf(parent.key, reason);
      expect(comments).toHaveLength(1);
      expect(run.stdout).toContain(`reason posted as comment ${comments[0]?.id} `);
      expect(run.stdout).toContain(`${child.key}: status in_progress -> done`);
    });

    test("a close that Dispatch refuses stores no reason, and names the change that it wrote before", async () => {
      const issue = await createIssue(PROJECT, "Close with an ask in the reason");
      const reason = ":::ask\nShip it?\n:::";
      const before = await threadsOf(issue.key, "in");

      const run = await runAs(
        SESSION,
        "issue-update",
        closeCall(issue.key, reason, "--title", "Renamed before the close")
      );

      console.log(`refused close: exit ${run.code}\n${run.stdout}${run.stderr}`);
      expect(run.code).toBe(1);
      expect(run.stdout).toContain('already written (title "Renamed before the close")');
      expect(run.stdout).toContain("the close did not take effect and this call stored no reason");
      expect(await asPerson<object>("GET", `/api/v1/issues/${issue.key}`)).toMatchObject({
        status: "in_progress",
        title: "Renamed before the close",
      });
      expect(await reasonsOf(issue.key, reason)).toEqual([]);
      expect(await threadsOf(issue.key, "in")).toBe(before);
    });
  }
);
