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

function checkOfTheRequirement(issue: string): string {
  return `:::check{#k1 serves="dispatch://${issue}/spec#b-r1" surface="cli" run="go test ./..."}\nThe check that proves it.\n:::\n`;
}

describe.skipIf(!dispatchStackEnabled)(
  "a requirement that the real CLI edits and reads, against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;

    const { asPerson, createIssue, upload, docEditOps, runAs } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: ":::requirement{#r1}\nThe read succeeds.\n:::\n\nAfter.\n",
      directories,
    });

    beforeAll(async () => {
      useRowGuard(600_000);
      stack = await startDispatchStack({ work: directories.stack });
      await asPerson("POST", "/api/v2/projects", { key: PROJECT, name: `${PROJECT} project` });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    test("an insert lands inside the requirement, which its check still serves", async () => {
      const issue = await createIssue(PROJECT, "Insert into a requirement");
      await upload(issue.key, "verification.md", checkOfTheRequirement(issue.key));
      const spec = `/api/v1/artifacts/${issue.primary_artifact_id}`;
      const { markdown } = await asPerson<{ markdown: string }>("GET", `${spec}/text`);
      const blocks = await asPerson<ArtifactBlock[]>("GET", `${spec}/blocks`);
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

      const after = await asPerson<{ markdown: string }>("GET", `${spec}/text`);
      expect(after.markdown).toContain(
        `:::requirement{#r1}\nThe read succeeds.\n\n${INSERTED}\n:::\n\nAfter.\n`
      );
      const { coverage } = await asPerson<{ coverage: Coverage }>(
        "GET",
        `/api/v2/issues/${issue.key}?exclude=artifacts&include=coverage`
      );
      const requirement = coverage.requirements.find((row) => row.block_id === "r1");
      expect(requirement?.text).toContain(INSERTED);
      expect(requirement?.checks).toBe(1);
      expect(coverage.gaps).toEqual([]);
    }, 120_000);

    test("read names the requirement that no check serves, until one does", async () => {
      const issue = await createIssue(PROJECT, "Cover a requirement");
      const coverageLines = async () => {
        const { code, stdout, stderr } = await runAs(SESSION, "read", ["--issue", issue.key]);
        expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
        return stdout.split("\n").filter((line) => line.startsWith("Coverage:"));
      };

      expect(await coverageLines()).toEqual(["Coverage: r1 has no check"]);
      await upload(issue.key, "verification.md", checkOfTheRequirement(issue.key));
      expect(await coverageLines()).toEqual([]);
    }, 120_000);
  }
);
