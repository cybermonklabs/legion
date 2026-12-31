import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { ArtifactBlock } from "@legion/contracts";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PERSON = "alice";
const SESSION = "session-typed-block-insert-live";
const PROJECT = "TYPED";
const INSERTED = "It answers within a second.";

interface Coverage {
  readonly requirements: readonly {
    readonly block_id: string;
    readonly text: string;
    readonly checks: number;
  }[];
  readonly gaps: readonly string[];
}

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "an insert the real CLI anchors inside a requirement, against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;

    const { asPerson, createIssue, upload, docEditOps } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: ":::requirement{#r1}\nThe read succeeds.\n:::\n\nAfter.\n",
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

    test("lands inside the requirement, which its check still serves", async () => {
      const issue = await createIssue(PROJECT, "Insert into a requirement");
      await upload(
        issue.key,
        "verification.md",
        `:::check{#k1 serves="dispatch://${issue.key}/spec#b-r1" surface="cli" run="go test ./..."}\nThe check that proves it.\n:::\n`
      );
      const spec = `/api/v2/artifacts/${issue.primary_artifact_id}`;
      const { markdown, blocks } = await asPerson<{ markdown: string; blocks: ArtifactBlock[] }>(
        "GET",
        `${spec}?include=text,blocks`
      );
      const paragraph = blocks.find(
        (block) =>
          block.type === "paragraph" &&
          markdown.slice(block.from, block.to).trim() === "The read succeeds."
      );
      if (paragraph === undefined)
        throw new Error(`no paragraph of ${markdown} reads the requirement`);

      await docEditOps(issue.key, issue.primary_artifact_id, [
        { op: "insert", after: `block:${paragraph.id}`, markdown: INSERTED },
      ]);

      const after = await asPerson<{ markdown: string }>("GET", `${spec}?include=text`);
      expect(after.markdown).toContain(
        `:::requirement{#r1}\nThe read succeeds.\n\n${INSERTED}\n:::\n\nAfter.\n`
      );
      const coverage = await asPerson<Coverage>("GET", `/api/v1/issues/${issue.key}/coverage`);
      const requirement = coverage.requirements.find((row) => row.block_id === "r1");
      expect(requirement?.text).toContain(INSERTED);
      expect(requirement?.checks).toBe(1);
      expect(coverage.gaps).toEqual([]);
    }, 120_000);
  }
);
