import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";
import { type ProjectDaemons, projectDaemons } from "../../test/project-daemons";

const PERSON = "alice";
const SESSION = "session-design-gate-live";
const PROJECT = "DGATE";
const FIRST_TREE = "GATEA";
const SECOND_TREE = "GATEB";

const NEXT_STEP =
  "Meant to change the approved design? Request approval with `dispatch request-approval`. Meant a correction beside it? Tell the issue's architect, and keep the next one in a comment or in the plan.";

function planNextStep(issue: string, version: number): string {
  return `A plan is approved by its plan review, and Dispatch refuses a request for a person's approval of a plan. Once a plan review approves version ${version}, record it with \`dispatch plan-approve --issue ${issue} --version ${version}\`.`;
}

function storedSentence(version: number, approvedBy: string): string {
  return `Stored version ${version}, superseding version ${version - 1}, which ${approvedBy} approved. That approval is stale until someone approves version ${version} or a later write stores the text of version ${version - 1} again exactly, with the document still meeting its approval checks. Such a write carries this document's approval alone: another document of the same approval request does not carry with it.`;
}

function gateClause(gates: readonly { readonly issue: string; readonly step: string }[]): string {
  const named = gates.map((gate) => `${gate.issue}, step ${gate.step}`).join("; ");
  return `A Legion design gate records this document, so every READY in ${gates.length === 1 ? "its" : "each"} tree is refused until that approval comes back: ${named}.`;
}

function beforeRecipients(printed: string): string {
  const cut = printed.lastIndexOf("\n");
  expect(printed.slice(cut + 1)).toMatch(/^Recipients: .+\.$/);
  return printed.slice(0, cut);
}

interface PublishedGate {
  readonly step: string;
  readonly artifact_id: string;
}

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "the design-gate clause the real CLI prints against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;
    let daemons: ProjectDaemons | undefined;

    const { asPerson, asMachine, createIssue, upload, docEdit, read } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: "# Design\n\nThe design, as approved.\n",
      directories,
    });

    async function approve(artifactId: string): Promise<number> {
      const review = await asPerson<{ version: number }>(
        "POST",
        `/api/v1/artifacts/${artifactId}/reviews`,
        { state: "approved" }
      );
      return review.version;
    }

    const publishGates = async (issue: string, gates: readonly PublishedGate[]): Promise<void> => {
      if (stack === undefined || daemons === undefined) throw new Error("no stack is running");
      const project = issue.slice(0, issue.indexOf("-"));
      const route = `/api/v1/issues/${issue}/design-gates`;
      await daemons.request(stack.url, project, "PUT", route, { gates });
    };

    beforeAll(async () => {
      useRowGuard(600_000);
      daemons = await projectDaemons(directories.stack);
      stack = await startDispatchStack({ work: directories.stack, env: daemons.env });
      for (const key of [PROJECT, FIRST_TREE, SECOND_TREE]) {
        await asPerson("POST", "/api/v2/projects", { key, name: `${key} project` });
        await asMachine("PUT", `/api/v1/projects/${key}/gated-steps`, {
          steps: ["criteria", "spec"],
          actor: { kind: "session", id: SESSION },
        });
      }
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
      await daemons?.stop();
    }, 60_000);

    test("a plan a plan review approved names no gate", async () => {
      const issue = await createIssue(PROJECT, "Approved plan");
      const plan = await upload(issue.key, "plan.md", "# Plan\n\nOne task.\n");
      await asMachine("POST", `/api/v1/artifacts/${plan.artifact.id}/plan-reviews`, {
        actor: { kind: "session", id: SESSION },
        version: plan.version.number,
      });

      const printed = await docEdit(issue.key, plan.artifact.id, "One more task.");

      const stored = plan.version.number + 1;
      expect(beforeRecipients(printed)).toEndWith(
        `${storedSentence(stored, SESSION)} ${planNextStep(issue.key, stored)}`
      );
      expect(printed).not.toContain("design gate");
    }, 120_000);

    // If this test fails because it is brittle, delete it.
    test("a plan a person approved names dispatch plan-approve, in the write and on its Approval line", async () => {
      const issue = await createIssue(PROJECT, "Plan a person approved");
      const plan = await upload(issue.key, "plan.md", "# Plan\n\nOne task.\n");
      const approved = await approve(plan.artifact.id);

      const printed = await docEdit(issue.key, plan.artifact.id, "One more task.");

      const stored = approved + 1;
      expect(beforeRecipients(printed)).toEndWith(
        `${storedSentence(stored, PERSON)} ${planNextStep(issue.key, stored)}`
      );
      expect(printed).not.toContain("request-approval");

      const summary = await read(issue.key, "plan.md");
      const line = summary.split("\n").find((row) => row.startsWith("Approval:"));
      expect(line).toStartWith(
        `Approval: approved v${approved} by ${PERSON}, changed since (now v${stored}) - a plan review of this version records a new approval with dispatch plan-approve, content sha256:`
      );
      expect(line).toMatch(/, content sha256:[0-9a-f]{64}$/);
    }, 120_000);

    // If this test fails because it is brittle, delete it.
    test("a live issue's gate names that issue and its step", async () => {
      const issue = await createIssue(PROJECT, "Gated spec");
      await publishGates(issue.key, [{ step: "spec", artifact_id: issue.primary_artifact_id }]);
      const approved = await approve(issue.primary_artifact_id);

      const printed = await docEdit(
        issue.key,
        issue.primary_artifact_id,
        "A sentence the gate had not seen."
      );

      expect(beforeRecipients(printed)).toEndWith(
        `${storedSentence(approved + 1, PERSON)} ${gateClause([{ issue: issue.key, step: "spec" }])} ${NEXT_STEP}`
      );
    }, 120_000);

    // If this test fails because it is brittle, delete it.
    test("two live issues' gates name both, each with its step", async () => {
      const owner = await createIssue(FIRST_TREE, "The issue the document belongs to");
      const other = await createIssue(SECOND_TREE, "The issue handed that same document");
      await publishGates(owner.key, [{ step: "spec", artifact_id: owner.primary_artifact_id }]);
      await publishGates(other.key, [{ step: "criteria", artifact_id: owner.primary_artifact_id }]);
      const approved = await approve(owner.primary_artifact_id);

      const printed = await docEdit(
        owner.key,
        owner.primary_artifact_id,
        "A sentence neither gate had seen."
      );

      expect(beforeRecipients(printed)).toEndWith(
        `${storedSentence(approved + 1, PERSON)} ${gateClause([
          { issue: owner.key, step: "spec" },
          { issue: other.key, step: "criteria" },
        ])} ${NEXT_STEP}`
      );
    }, 120_000);

    test("a gate only a done issue records names none", async () => {
      const live = await createIssue(PROJECT, "The issue the document belongs to");
      const closed = await createIssue(PROJECT, "The only issue whose gate records it");
      await publishGates(closed.key, [{ step: "spec", artifact_id: live.primary_artifact_id }]);
      await asPerson("PATCH", `/api/v2/issues/${closed.key}`, { status: "done" });
      const approved = await approve(live.primary_artifact_id);

      const printed = await docEdit(
        live.key,
        live.primary_artifact_id,
        "A sentence no open gate waits on."
      );

      expect(beforeRecipients(printed)).toEndWith(
        `${storedSentence(approved + 1, PERSON)} ${NEXT_STEP}`
      );
      expect(printed).not.toContain("design gate");
    }, 120_000);
  }
);
