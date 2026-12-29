import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PERSON = "alice";
const SESSION = "session-conversation-nodes-live";
const PROJECT = "TREE";

const directories = useDispatchCliDirectories();

function written(stdout: string): { address: string; state: string; revision: string } {
  const [address = "", state = "", revision = ""] = stdout.trimEnd().split("\n");
  return { address, state, revision: revision.replace("Revision: ", "") };
}

describe.skipIf(!dispatchStackEnabled)(
  "dispatch requirement and dispatch check against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;

    const { asPerson, createIssue, runAs } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: "The spec.\n",
      directories,
    });

    beforeAll(async () => {
      useRowGuard(600_000);
      stack = await startDispatchStack({ work: directories.stack });
      await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: `${PROJECT} project` });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    test("writes, edits and refuses nodes under a person's comment", async () => {
      const issue = await createIssue(PROJECT, "Write the tree");
      const comment = await asPerson<{ id: string }>(
        "POST",
        `/api/v1/issues/${issue.key}/comments`,
        { body: "Every saved row must survive a reload." }
      );
      const source = `dispatch://${issue.key}/comment/${comment.id}`;

      const requirement = await runAs(SESSION, "requirement", [
        "--issue",
        issue.key,
        "--under",
        source,
        "--text",
        "A reload keeps every saved row.",
      ]);
      expect(requirement.code, requirement.stderr + requirement.stdout).toBe(0);
      const made = written(requirement.stdout);
      expect(made.address).toMatch(/^dispatch:\/\/requirement\/[0-9a-f-]{36}$/);
      expect(made.state).toBe(
        `State: proposed. It waits for a person to accept it in the Conversation tab of ${issue.key}.`
      );

      const check = await runAs(SESSION, "check", [
        "--issue",
        issue.key,
        "--serves",
        made.address,
        "--text",
        "Reload the page and count the rows.",
        "--negative-control",
        "Drop the last row on save: the count must fail.",
      ]);
      expect(check.code, check.stderr + check.stdout).toBe(0);
      const proof = written(check.stdout);
      expect(proof.address).toMatch(/^dispatch:\/\/check\/[0-9a-f-]{36}$/);

      const edited = await runAs(SESSION, "requirement", [
        "--issue",
        issue.key,
        "--node",
        made.address,
        "--revision",
        made.revision,
        "--text",
        "A reload keeps each saved row.",
      ]);
      expect(edited.code, edited.stderr + edited.stdout).toBe(0);

      const stale = await runAs(SESSION, "requirement", [
        "--issue",
        issue.key,
        "--node",
        made.address,
        "--revision",
        made.revision,
        "--text",
        "A reload keeps the rows.",
      ]);
      expect(stale.code).not.toBe(0);
      expect(stale.stderr + stale.stdout).toContain("NODE_CHANGED");
      expect(stale.stderr + stale.stdout).toContain(
        `read it again with \`dispatch read --issue ${issue.key} --view conversation\` and name its revision`
      );

      const unproven = await runAs(SESSION, "check", [
        "--issue",
        issue.key,
        "--node",
        proof.address,
        "--delete",
      ]);
      expect(unproven.code).not.toBe(0);
      expect(unproven.stderr + unproven.stdout).toContain("DELETE_NOT_PERMITTED");
      expect(unproven.stderr + unproven.stdout).toContain("ask a person to reject this one");
    }, 120_000);
  }
);
