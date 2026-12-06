/** @stack real An ordinary server rebuilds a stored history that does not load from the version row its
 *  database holds, and the real dashboard draws and edits the room that rebuild seeds; a recording
 *  can hold neither. */
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expect, test } from "@playwright/test";
import { z } from "zod";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import {
  baseUrl,
  createIssue,
  createIssueArtifact,
  createProject,
  dashboardOrigin,
  e2eAgentToken,
  getArtifactText,
} from "./api";
import { runDispatch } from "./dispatch-cli";
import { connectedDot, documentEditor, selectTextIn } from "./editor";
import { sql } from "./psql";
import { asUser } from "./users";

// No e2e/test reset: it calls test-only routes, which this server has none of. The driver runs
// this file on this change's own database after e2e/math-unchanged.e2e.ts, so its project is its
// own.
test.skip(
  process.env.DISPATCH_E2E_TEST_HOOKS !== "0",
  "requires an ordinary server without test hooks"
);

/** The renderer version of this build (`pmdoc.RendererVersion`), which the server stamps on each
 *  version it writes; pmdoc's renderer_version_test.go holds the file to that constant. */
const rendererVersion = z
  .object({ renderer_version: z.number() })
  .parse(
    JSON.parse(
      readFileSync(
        new URL(
          "../../envoy/internal/dispatch/pmdoc/testdata/renderer-version.json",
          import.meta.url
        ),
        "utf8"
      )
    )
  ).renderer_version;

/** The latest version a renderer past this build's writes, holding an inline and a display
 *  formula, as the Go route test of the same step stores it. These stay strings: every corpus
 *  document holding both formulas also holds a fenced `math` block, which a creating build writes
 *  as a display formula, or text dollars it escapes, so none is a creating build's own writing. */
const newer = "Before $x_1$ after.\n\n$$\n\\sum_{i=1}^{n} a_i\n$$\n\nBeside the sum.\n";
const edited = "Earlier $x_1$ after.\n\n$$\n\\sum_{i=1}^{n} a_i\n$$\n\nUnder the sum.\n";
/** The corpus document whose `$x$` pairs a creating build reads as formulas and the base reads as
 *  text; the version this build writes of it is its `/markdown/round-trip` answer. */
const dollars = fixture("math-marks").markdown;

// c-read step 5, on a server with no test setting. Each document's latest version is stored as
// the Go route test of the step stores it, in packages/envoy/internal/dispatch/api/rebuild_test.go:
// TestARebuildKeepsTheFormulasOfAVersionANewerBuildWroteAndReadsTheDollarsOfThisBuildsVersionAsText.
// Each stored update of the document's history becomes the one byte 0xff, the update that test's
// store hands a load, so the history does not decode. That test also holds the step's creating
// build, which then saves the room and writes each formula byte for byte; this file starts no
// second server for it.
// The words beside the formulas change in the dashboard's editor rather than through `dispatch
// doc-edit`: the step changes them in the rebuilt room, which the editor edits, and the route
// test already saves them through the edit route that `dispatch doc-edit` calls.
// SLOW(>=2s): two rebuilds, a document drawn with math, edited and reloaded, a second document
// drawn, and two runs of the actual CLI, each a Bun process of its own.
test("a rebuild keeps the formulas of a newer renderer's version and reads this build's dollars as text", async ({
  browser,
}, testInfo) => {
  const home = mkdtempSync(join(tmpdir(), "math-rebuild-cli-"));
  const transcript: string[] = [];
  const run = async (args: string[]) => {
    const answer = await runDispatch(args, home);
    transcript.push(
      `dispatch ${args.join(" ")}\n${answer.stdout}${answer.stderr}\nexit ${answer.code}\n`
    );
    expect(answer.code, answer.stdout + answer.stderr).toBe(0);
    return answer;
  };
  const alice = await asUser(browser, "alice");
  try {
    const hook = await fetch(`${baseUrl}/api/v1/artifacts/_test/quiesce`, {
      method: "POST",
      headers: { Authorization: `Bearer ${e2eAgentToken}` },
    });
    expect(hook.status).toBe(404);
    await createProject({ key: "REBUILD", name: "Math rebuild" });
    const issue = await createIssue({ project: "REBUILD", title: "Rebuild math" });
    // Creates a document, makes markdown its latest version as the renderer whose version is
    // renderer wrote it, and replaces each stored update of its history with one that does not
    // decode.
    const storeVersion = async (name: string, markdown: string, renderer: number) => {
      const { artifact } = await createIssueArtifact(issue.key, {
        name,
        content: "Placeholder.\n",
      });
      const where = `artifact_id = '${artifact.id}'`;
      expect(await sql(`select renderer_version from artifact_versions where ${where}`)).toBe(
        String(rendererVersion)
      );
      const text = Buffer.from(markdown).toString("base64");
      const stored = await sql(
        `with stored as (update artifact_versions set markdown = convert_from(decode('${text}', 'base64'), 'UTF8'), renderer_version = ${renderer} where ${where} returning 1) select count(*) from stored`
      );
      expect(stored).toBe("1");
      const broken = await sql(
        `with broken as (update doc_updates set update = decode('ff', 'hex') where ${where} returning 1) select count(*) from broken`
      );
      expect(Number(broken)).toBeGreaterThan(0);
      return artifact;
    };
    // The person-scoped route: a history that loads is refused 409 DOCUMENT_LOADS, so a 200 from
    // the latest version is also the server's word that this history did not load.
    const rebuild = async (artifactId: string) => {
      const path = `/api/v1/artifacts/${artifactId}/rebuild`;
      const answer = await alice.request.post(`${baseUrl}${path}`, {
        data: {},
        headers: { Origin: dashboardOrigin },
      });
      const body = await answer.text();
      transcript.push(`POST ${path}\n${answer.status()} ${body}\n`);
      expect(answer.status(), body).toBe(200);
      expect(z.object({ source_version: z.number() }).parse(JSON.parse(body)).source_version).toBe(
        1
      );
    };

    const newerDocument = await storeVersion("newer-math.md", newer, rendererVersion + 1);
    const roundTrip = await alice.request.post(`${baseUrl}/api/v1/markdown/round-trip`, {
      data: { markdown: dollars },
      headers: { Origin: dashboardOrigin },
    });
    const roundTripBody = await roundTrip.text();
    transcript.push(`POST /api/v1/markdown/round-trip\n${roundTrip.status()} ${roundTripBody}\n`);
    expect(roundTrip.status(), roundTripBody).toBe(200);
    const written = z.object({ markdown: z.string() }).parse(JSON.parse(roundTripBody)).markdown;
    expect(written).toContain("[$x$](https://example.com/a)");
    const dollarsDocument = await storeVersion("head-dollars.md", written, rendererVersion);
    await rebuild(newerDocument.id);
    const page = await alice.newPage();
    const editor = documentEditor(page);
    const formulas = async () => {
      await expect(editor.locator('[data-math="inline"] annotation')).toHaveText("x_1");
      await expect(editor.locator('[data-math="block"] annotation')).toHaveText(
        "\\sum_{i=1}^{n} a_i"
      );
    };
    await page.goto(`/issues/${issue.key}/artifact/${newerDocument.slug}`);
    await expect(editor).toContainText("Beside the sum.");
    await expect(connectedDot(page)).toHaveText("connected");
    await formulas();
    await selectTextIn(page, editor, "Before");
    await page.keyboard.type("Earlier");
    await selectTextIn(page, editor, "Beside");
    await page.keyboard.type("Under");
    await expect.poll(async () => (await getArtifactText(newerDocument.id)).markdown).toBe(edited);
    await formulas();
    await page.reload();
    await expect(editor).toContainText("Under the sum.");
    await formulas();
    const read = await run(["doc-read", "--issue", issue.key, "--artifact", newerDocument.slug]);
    expect(read.stdout.startsWith(edited)).toBe(true);

    await rebuild(dollarsDocument.id);
    await page.goto(`/issues/${issue.key}/artifact/${dollarsDocument.slug}`);
    await expect(editor).toContainText("Link $x$ end.");
    await expect(editor.locator("[data-math]")).toHaveCount(0);
    const dollarsRead = await run([
      "doc-read",
      "--issue",
      issue.key,
      "--artifact",
      dollarsDocument.slug,
    ]);
    expect(dollarsRead.stdout.startsWith(written)).toBe(true);
  } finally {
    await testInfo.attach("math-rebuild-cli-and-routes.txt", {
      body: transcript.join("\n"),
      contentType: "text/plain",
    });
    await alice.close();
    rmSync(home, { recursive: true, force: true });
  }
});
