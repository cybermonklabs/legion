import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PERSON = "alice";
const SESSION = "session-moved-approval-live";
const PROJECT = "MOVED";

interface OpenedApprovalRequest {
  readonly ask: { readonly id: string } | null;
  readonly version: number;
}

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "the moved-approval-request line the real CLI prints against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;

    const { asPerson, asMachine, createIssue, upload, docEdit } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: "# Design\n\nThe design, as it stands.\n",
      directories,
    });

    async function requestApproval(specArtifactID: string): Promise<string> {
      const opened = await asMachine<OpenedApprovalRequest>(
        "POST",
        `/api/v1/artifacts/${specArtifactID}/approval-requests`,
        { actor: { kind: "session", id: SESSION }, include_verification: true }
      );
      if (opened.ask === null) throw new Error("the approval request opened no ask");
      return opened.ask.id;
    }

    beforeAll(async () => {
      useRowGuard(600_000);
      stack = await startDispatchStack({ work: directories.stack });
      await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: `${PROJECT} project` });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    test("a write of a document the open request names prints the ask and the hand-back call", async () => {
      const issue = await createIssue(PROJECT, "Approve the design and its checks");
      const verification = await upload(
        issue.key,
        "verification.md",
        "# Verification\n\nOne check.\n"
      );
      const ask = await requestApproval(issue.primary_artifact_id);

      const printed = await docEdit(
        issue.key,
        verification.artifact.id,
        "One more check the person has not seen."
      );

      const clause = "verification.md asked about version 1 and is now version 2";
      const handBack =
        `dispatch request-approval --issue ${issue.key} --include-verification ` +
        "--summary '<what changed since version 1, why, what it improves and what it costs>'";
      expect(printed).toContain(
        `This write moved the open approval request (ask ${ask}): it waits on an agent now, not ` +
          `on the person, and nothing tells the person. ${clause}. Once the human has agreed to ` +
          `every point in it, hand the same request back: ${handBack}. Not yours to hand back? ` +
          "Tell the issue's architect."
      );
    }, 120_000);

    test("a write of a document no open request names prints no such line", async () => {
      const issue = await createIssue(PROJECT, "Approve the design, and keep notes beside it");
      await upload(issue.key, "verification.md", "# Verification\n\nOne check.\n");
      await requestApproval(issue.primary_artifact_id);
      const notes = await upload(issue.key, "notes.md", "# Notes\n\nOne note.\n");

      const printed = await docEdit(issue.key, notes.artifact.id, "One more note.");

      expect(printed).not.toContain("moved the open approval request");
    }, 120_000);
  }
);
