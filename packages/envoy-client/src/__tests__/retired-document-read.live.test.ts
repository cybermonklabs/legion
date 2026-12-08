import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  type Artifact,
  DISPATCH_AS_OF_HEADER,
  DISPATCH_DOCUMENT_RETIRED_HEADER,
  DISPATCH_DOCUMENT_RETIRED_VALUE,
} from "@legion/contracts";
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

// A retired document read by the real CLI against a real Dispatch: the `dispatch` CLI of this
// checkout, run as a child process against a Dispatch server of this checkout, on a database of
// its own. A retired document is in no list of its issue's documents, so a read that resolved a
// reference among the list alone refused it as a document the issue does not hold, by its slug,
// by its whole id and by a pinned version's address alike. Dispatch's read of the one document
// names it retired in its Dispatch-Document-Retired header, read at the read's cut, and the CLI
// prints that it is retired and that its saved versions stay readable.
//
// The document is retired as Dispatch retires one: the pre-mortem conversion
// (POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert), as the person who owns the
// project, retires the pre-mortem document it converts into a lens. Every other write is the
// person's own too, and every read the rows prove is the real CLI's.

/** The person who owns the project and every document below, as the server's header identity
 *  names them, and the person who approves the pre-mortem. */
const PERSON = "alice";
/** The session the CLI acts as. */
const SESSION = "session-retired-document-read-live";
/** The project whose issues each row makes one of its own in. */
const PROJECT = "RETIRE";
/** The pre-mortem's filename, and the slug Dispatch gives it. */
const NAME = "premortem.md";
const SLUG = "premortem-md";
/** The verdict of the pre-mortem, which a read of its text prints. */
const VERDICT = "The read holds once it names the retired document.";
/** The smallest pre-mortem the conversion reads: a verdict, risk 0 with its early warning and its
 *  prevention, and the two closing sections (parsePremortem, packages/envoy). */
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

/** A pre-mortem the conversion retired: its issue, its id, the version it saved, which a person
 *  approved, and when that approval was recorded, a time before the retirement. */
interface RetiredPremortem {
  readonly issue: CreatedIssue;
  readonly id: string;
  readonly version: number;
  readonly approvedAt: string;
}

// Reserved here, at the file's module scope: the file's own `afterAll` removes the state directory
// once the `describe` below has ended, and hands the stack's to a removal it does not wait for.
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

    /** The pre-mortem of a new issue, approved by the person at the version it saved, then
     *  retired by its conversion into a lens. */
    async function retiredPremortem(title: string): Promise<RetiredPremortem> {
      const issue = await createIssue(PROJECT, title);
      const uploaded = await upload(issue.key, NAME, PREMORTEM);
      const review = await asPerson<{ version: number; created_at: string }>(
        "POST",
        `/api/v1/artifacts/${uploaded.artifact.id}/reviews`,
        { state: "approved" }
      );
      await asPerson("POST", `/api/v1/issues/${issue.key}/artifacts/${SLUG}/premortem-convert`, {
        prevented_by: [{ risk: 0, checks: [], reason: "No check of this issue covers it." }],
      });
      return {
        issue,
        id: uploaded.artifact.id,
        version: review.version,
        approvedAt: review.created_at,
      };
    }

    /** `dispatch <command> <args>` in the file's session, and what it printed. A refusal throws,
     *  carrying everything the command printed, so a failing row shows the CLI's own words. */
    async function cli(command: string, args: readonly string[]): Promise<string> {
      const { code, stdout, stderr } = await runAs(SESSION, command, args);
      if (code !== 0 || stderr !== "") {
        throw new Error(`dispatch ${command} ${args.join(" ")} exited ${code}: ${stderr}${stdout}`);
      }
      return stdout.trimEnd();
    }

    /** `dispatch <command> <args>` in the file's session, which must be refused, and everything
     *  it printed. */
    async function refused(command: string, args: readonly string[]): Promise<string> {
      const { code, stdout, stderr } = await runAs(SESSION, command, args);
      if (code === 0) {
        throw new Error(`dispatch ${command} ${args.join(" ")} was not refused: ${stdout}`);
      }
      return `${stderr}${stdout}`;
    }

    /** The headers of the person's GET of `route`, which must answer 2xx. */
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
      stack = await startDispatchStack({ work: directories.stack });
      await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: `${PROJECT} project` });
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

      // An edit resolves its document among the issue's documents alone, as before, so the
      // retired one is no document it can name.
      const edit = await refused("doc-edit", [
        "--issue",
        retired.issue.key,
        "--artifact",
        SLUG,
        "--ops-json",
        JSON.stringify([{ op: "insert", markdown: "One more line.", after: "end" }]),
      ]);
      expect(edit).toContain(`document "${SLUG}" not found by slug`);
      // An upload under its name reaches Dispatch, which refuses new text in a retired document.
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

      // Dispatch's own answer: retired now, and not at a cut before the retirement.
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
