import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import * as path from "node:path";
import {
  type Artifact,
  DISPATCH_AS_OF_HEADER,
  DISPATCH_DOCUMENT_RETIRED_HEADER,
  DISPATCH_DOCUMENT_RETIRED_VALUE,
} from "@legion/contracts";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  type CreatedIssue,
  dispatchCliLive,
  useDispatchCliDirectories,
} from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PERSON = "alice";
const SESSION = "session-retired-document-read-live";
const PROJECT = "RETIRE";
const NAME = "premortem.md";
const SLUG = "premortem-md";
const VERDICT = "The read holds once it names the retired document.";
const PREMORTEM = [
  "# Pre-mortem",
  "",
  "## Verdict",
  "",
  VERDICT,
  "",
  "## Risk 0, a reader loses the document",
  "",
  "- **Early warning:** A read of the document by its slug answers that the issue holds none.",
  "- **Prevention:** Read a retired document by the route that reads one document.",
  "",
  "## What a world-class implementation looks like",
  "",
  "Every read of one document says whether it is retired.",
  "",
  "## The smallest first slice that proves the model",
  "",
  "One read of one retired document by its slug.",
  "",
].join("\n");

interface RetiredPremortem {
  readonly issue: CreatedIssue;
  readonly id: string;
  readonly version: number;
  readonly approvedAt: string;
}

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "a retired document the real CLI reads against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;

    const {
      asPerson,
      createIssue,
      upload,
      read: readSummary,
      runAs,
    } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: "# Spec\n\nA read of a retired document.\n",
      directories,
    });

    async function retiredPremortem(title: string): Promise<RetiredPremortem> {
      const issue = await createIssue(PROJECT, title);
      const uploaded = await upload(issue.key, NAME, PREMORTEM);
      const review = await asPerson<{ version: number; created_at: string }>(
        "POST",
        `/api/v1/artifacts/${uploaded.artifact.id}/reviews`,
        { state: "approved" }
      );
      if (stack === undefined) throw new Error("the Dispatch stack did not start");
      const preventedBy = path.join(directories.state, `${issue.key}-prevented-by.tsv`);
      writeFileSync(preventedBy, "0\tnone\tNo check of this issue covers it.\n");
      await stack.runServer([
        "premortem-convert",
        "--issue",
        issue.key,
        "--artifact",
        SLUG,
        "--prevented-by",
        preventedBy,
      ]);
      return {
        issue,
        id: uploaded.artifact.id,
        version: review.version,
        approvedAt: review.created_at,
      };
    }

    async function cli(command: string, args: readonly string[]): Promise<string> {
      const { code, stdout, stderr } = await runAs(SESSION, command, args);
      if (code !== 0 || stderr !== "") {
        throw new Error(`dispatch ${command} ${args.join(" ")} exited ${code}: ${stderr}${stdout}`);
      }
      return stdout.trimEnd();
    }

    async function refused(command: string, args: readonly string[]): Promise<string> {
      const { code, stdout, stderr } = await runAs(SESSION, command, args);
      if (code === 0) {
        throw new Error(`dispatch ${command} ${args.join(" ")} was not refused: ${stdout}`);
      }
      return `${stderr}${stdout}`;
    }

    async function headersOf(route: string): Promise<Headers> {
      if (stack === undefined) throw new Error("the Dispatch stack did not start");
      const response = await fetch(`${stack.url}${route}`, {
        headers: { "X-Dispatch-User": PERSON },
      });
      const body = await response.text();
      if (!response.ok) throw new Error(`GET ${route}: ${response.status} ${body}`);
      return response.headers;
    }

    beforeAll(async () => {
      useRowGuard(600_000);
      stack = await startDispatchStack({ work: directories.stack });
      await asPerson("POST", "/api/v2/projects", { key: PROJECT, name: `${PROJECT} project` });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    test("a retired document reads by its slug, its whole id and a pinned version, and says it is retired", async () => {
      const retired = await retiredPremortem("Read a retired pre-mortem");
      const savedVersion = `dispatch://${retired.issue.key}/artifact/${SLUG}@v${retired.version}`;

      const bySlug = await cli("doc-read", ["--issue", retired.issue.key, "--artifact", SLUG]);
      expect(bySlug).toStartWith("# Pre-mortem");
      expect(bySlug).toContain(VERDICT);

      const byId = await cli("doc-read", ["--issue", retired.issue.key, "--artifact", retired.id]);
      expect(byId).toContain(VERDICT);

      const pinned = await cli("doc-read", ["--ref", savedVersion]);
      expect(pinned).toStartWith("# Pre-mortem");

      const summary = await readSummary(retired.issue.key, SLUG);
      expect(summary).toContain(`Document: ${retired.issue.key} / ${NAME}`);

      for (const output of [bySlug, byId, pinned, summary]) {
        expect(output).toMatch(/^Retired:/m);
        expect(output).toContain(savedVersion);
        const approval = output.split("\n").find((line) => line.startsWith("Approval:")) ?? "";
        expect(approval).toContain(`approved v${retired.version} by ${PERSON}`);
        expect(approval).toContain("superseded");
        expect(output).not.toMatch(/request[ -]approval|plan-approve|doc-edit/);
      }
    }, 120_000);

    test("a retired document stays out of its issue's lists, and a write to it is still refused", async () => {
      const retired = await retiredPremortem("Keep a retired pre-mortem out of the lists");

      const listed = await asPerson<Artifact[]>(
        "GET",
        `/api/v1/issues/${retired.issue.key}/artifacts`
      );
      expect(listed.map((artifact) => artifact.id)).not.toContain(retired.id);
      const read = await asPerson<{ artifacts: Artifact[] }>(
        "GET",
        `/api/v1/issues/${retired.issue.key}`
      );
      expect(read.artifacts.map((artifact) => artifact.id)).not.toContain(retired.id);
      const issueSummary = await cli("read", ["--issue", retired.issue.key]);
      expect(issueSummary).toContain("- spec (spec.md, doc)");
      expect(issueSummary).not.toContain(`- ${SLUG} (`);

      const edit = await refused("doc-edit", [
        "--issue",
        retired.issue.key,
        "--artifact",
        SLUG,
        "--ops-json",
        JSON.stringify([{ op: "insert", markdown: "One more line.", after: "end" }]),
      ]);
      expect(edit).toContain(`document "${SLUG}" not found by slug`);
      const upload = await refused("artifact", [
        "--issue",
        retired.issue.key,
        "--name",
        NAME,
        "--content",
        "# Pre-mortem\n\nWritten again.\n",
      ]);
      expect(upload).toContain("DOCUMENT_RETIRED");
      const stored = await asPerson<Artifact>("GET", `/api/v1/artifacts/${retired.id}`);
      expect((stored.versions ?? []).map((version) => version.number)).toEqual([retired.version]);
    }, 120_000);

    test("a whole id names a retired document under its own issue alone", async () => {
      const retired = await retiredPremortem("A retired pre-mortem of one issue");
      const other = await createIssue(PROJECT, "Another issue of the project");

      const printed = await refused("doc-read", ["--issue", other.key, "--artifact", retired.id]);
      expect(printed).toContain(`document "${retired.id}" not found by slug`);
      expect(printed).not.toContain(VERDICT);
    }, 120_000);

    test("a retired document read at a cut before its retirement reads as it stood then", async () => {
      const retired = await retiredPremortem("Read a pre-mortem before it was retired");
      const route = `/api/v1/issues/${retired.issue.key}/artifacts/${SLUG}`;

      const now = await headersOf(route);
      expect(now.get(DISPATCH_DOCUMENT_RETIRED_HEADER)).toBe(DISPATCH_DOCUMENT_RETIRED_VALUE);
      const then = await headersOf(`${route}?as_of=${encodeURIComponent(retired.approvedAt)}`);
      expect(then.get(DISPATCH_AS_OF_HEADER)).not.toBeNull();
      expect(then.get(DISPATCH_DOCUMENT_RETIRED_HEADER)).toBeNull();
      const spec = await headersOf(`/api/v1/artifacts/${retired.issue.primary_artifact_id}`);
      expect(spec.get(DISPATCH_DOCUMENT_RETIRED_HEADER)).toBeNull();

      const atTheCut = await cli("doc-read", [
        "--issue",
        retired.issue.key,
        "--artifact",
        SLUG,
        "--as-of",
        retired.approvedAt,
      ]);
      expect(atTheCut).toContain(VERDICT);
      expect(atTheCut).toContain(`Approval: approved v${retired.version} by ${PERSON}`);
      expect(atTheCut).not.toContain("Retired:");
      expect(atTheCut).not.toContain("superseded");
    }, 120_000);
  }
);
