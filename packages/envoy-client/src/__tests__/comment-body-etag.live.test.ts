import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

// The real CLI reads a comment body ETag from a real Dispatch and sends that tag back on the
// conditional body PUT. The stale write proves the server, not the command, applies If-Match.

const PERSON = "alice";
const AUTHOR = "session-comment-body-etag-author";
const PROJECT = "ETAG";

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "comment body ETags through the real CLI and Dispatch",
  () => {
    let stack: DispatchStack | undefined;
    const { asPerson, createIssue, runAs } = dispatchCliLive({
      stack: () => stack,
      session: AUTHOR,
      person: PERSON,
      spec: "# Design\n\nComment body edits keep their read precondition.\n",
      directories,
    });

    async function cli(command: string, args: readonly string[]): Promise<string> {
      const { code, stdout, stderr } = await runAs(AUTHOR, command, args);
      if (code !== 0 || stderr !== "") {
        throw new Error(`dispatch ${command} exited ${code}: ${stderr}${stdout}`);
      }
      return stdout.trimEnd();
    }

    async function readBody(comment: string) {
      const printed = await cli("read-comment-body", ["--comment", comment]);
      const separator = printed.lastIndexOf("\nETag: ");
      if (separator === -1) throw new Error(`read-comment-body printed no ETag: ${printed}`);
      return {
        answer: JSON.parse(printed.slice(0, separator)) as { readonly body: string },
        etag: printed.slice(separator + "\nETag: ".length),
      };
    }

    beforeAll(async () => {
      stack = await startDispatchStack({ work: directories.stack });
      await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: `${PROJECT} project` });
    }, 600_000);

    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    test("edit-comment sends the read ETag and Dispatch refuses its stale reuse", async () => {
      const issue = await createIssue(PROJECT, "Edit a comment body conditionally");
      const posted = await cli("comment", ["--issue", issue.key, "--body", "First words."]);
      const comment = /^Posted comment ([0-9a-f-]{36})/.exec(posted)?.[1];
      if (comment === undefined) throw new Error(`dispatch comment printed: ${posted}`);

      const first = await readBody(comment);
      expect(first.answer.body).toBe("First words.");
      const edited = await cli("edit-comment", [
        "--comment",
        comment,
        "--body",
        "Second words.",
        "--etag",
        first.etag,
      ]);
      // Every write prints its recipients last; this stack runs no listener to name them.
      const [saved, recipients] = edited.split("\n");
      expect(saved).toBe(
        `Saved comment ${comment} through conditional PUT with If-Match ${first.etag}.`
      );
      expect(recipients).toMatch(/^Recipients: .+\.$/);

      const stale = await runAs(AUTHOR, "edit-comment", [
        "--comment",
        comment,
        "--body",
        "Third words.",
        "--etag",
        first.etag,
      ]);
      expect(stale.code).not.toBe(0);
      expect(`${stale.stdout}${stale.stderr}`).toContain(
        "If-Match names no ETag of this comment's body"
      );

      const second = await readBody(comment);
      expect(second.answer.body).toBe("Second words.");
      expect(second.etag).not.toBe(first.etag);
    }, 120_000);
  }
);
