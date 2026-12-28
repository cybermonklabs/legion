import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { join } from "node:path";
import type { CommentRead } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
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

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "a comment's mention, posted by the real CLI against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;

    const { asPerson, createIssue } = dispatchCliLive({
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

    beforeAll(async () => {
      useRowGuard(600_000);
      stack = await startDispatchStack({ work: directories.stack });
      await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: `${PROJECT} project` });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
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
  }
);
