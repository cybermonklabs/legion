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
import { actionBar, connectedDot, documentEditor, placeCaret, selectTextIn } from "./editor";
import { sql } from "./psql";
import { asUser } from "./users";

// No e2e/test reset: it calls test-only routes, which this server has none of. The driver runs
// this file on this change's own database after e2e/math-unchanged.e2e.ts, so its project is its
// own.
test.skip(
  process.env.DISPATCH_E2E_TEST_HOOKS !== "0",
  "requires an ordinary server without test hooks"
);

/** This build's base-grammar stamp (`pmdoc.RendererVersion`); pmdoc's renderer_version_test.go
 *  holds the file to that constant. A rendering of existing math uses mathRendererVersion. */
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

/** The fixed math-grammar boundary (`pmdoc.MathRendererVersion`): a rebuild reads a latest
 *  version stamped at or above it with its formulas as math nodes, and any other version as text.
 *  This release uses it whenever the writer chooses the math grammar; a future creating build's
 *  actual renderer version is higher. The value stays fixed across deployed readers. */
const mathRendererVersion = 100;

/** A version written in the math grammar, holding an inline and a display formula, as the Go
 *  route test of the same step stores it. These stay strings: every corpus document holding both
 *  formulas also holds a fenced `math` block or text dollars, so none spells this exact tree. */
const newer = "Before $x_1$ after.\n\n$$\n\\sum_{i=1}^{n} a_i\n$$\n\nBeside the sum.\n";
const edited = "Earlier $x_1$ after.\n\n$$\n\\sum_{i=1}^{n} a_i\n$$\n\nUnder the sum.\n";
/** The corpus document whose `$x$` pairs a creating build reads as formulas and the base reads as
 *  text; the version this build writes of it is its `/markdown/round-trip` answer. */
const dollars = fixture("math-marks").markdown;

// Each stored version is read by its own stamp: 4/5/99 keep dollars as text, while 100 and a future
// math renderer preserve formulas. The ordinary head saves words beside existing formulas, then
// rebuilds its own real saved version. A second document replaces its last formula with literal
// dollars and must store a new version whose rebuild holds no formula.
// SLOW(>=2s): real browser edits, durable version saves, room departures and stored-history rebuilds,
// plus real CLI reads; a room's ordinary idle sweep can take up to two minutes after departure.
test("a rebuild keeps the formulas of a math renderer's version and reads the dollars of this build's and a newer ordinary renderer's versions as text", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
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
    const storedVersion = async (artifactId: string) =>
      z
        .object({ number: z.number(), markdown: z.string(), renderer: z.number() })
        .parse(
          JSON.parse(
            await sql(
              `select json_build_object('number', number, 'markdown', markdown, 'renderer', renderer_version)::text from artifact_versions where artifact_id = '${artifactId}' order by number desc limit 1`
            )
          )
        );
    // The person-scoped route: a history that loads is refused 409 DOCUMENT_LOADS, so a 200 from
    // the latest version is also the server's word that this history did not load.
    const rebuild = async (artifactId: string, sourceVersion = 1) => {
      const path = `/api/v1/artifacts/${artifactId}/rebuild`;
      const answer = await alice.request.post(`${baseUrl}${path}`, {
        data: {},
        headers: { Origin: dashboardOrigin },
      });
      const body = await answer.text();
      transcript.push(`POST ${path}\n${answer.status()} ${body}\n`);
      expect(answer.status(), body).toBe(200);
      expect(z.object({ source_version: z.number() }).parse(JSON.parse(body)).source_version).toBe(
        sourceVersion
      );
    };

    const newerDocument = await storeVersion("newer-math.md", newer, mathRendererVersion);
    const roundTrip = await alice.request.post(`${baseUrl}/api/v1/markdown/round-trip`, {
      data: { markdown: dollars },
      headers: { Origin: dashboardOrigin },
    });
    const roundTripBody = await roundTrip.text();
    transcript.push(`POST /api/v1/markdown/round-trip\n${roundTrip.status()} ${roundTripBody}\n`);
    expect(roundTrip.status(), roundTripBody).toBe(200);
    const written = z.object({ markdown: z.string() }).parse(JSON.parse(roundTripBody)).markdown;
    expect(written).toContain("[$x$](https://example.com/a)");
    const dollarsDocuments = [
      await storeVersion("head-dollars.md", written, rendererVersion),
      await storeVersion("newer-dollars.md", written, rendererVersion + 1),
      await storeVersion("last-base-dollars.md", written, mathRendererVersion - 1),
    ];
    const futureDocument = await storeVersion("future-math.md", newer, mathRendererVersion + 1);
    const literalDocument = await storeVersion(
      "formula-to-text.md",
      "Literal \\$x\\$ beside $y$.\n",
      mathRendererVersion
    );
    await rebuild(newerDocument.id);
    const page = await alice.newPage();
    const editor = documentEditor(page);
    const formulas = async () => {
      await expect(editor.locator("[data-math]")).toHaveCount(2);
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

    await expect
      .poll(async () => (await storedVersion(newerDocument.id)).markdown)
      .toBe(edited);
    const savedMath = await storedVersion(newerDocument.id);
    expect(savedMath.number).toBeGreaterThan(1);
    expect(savedMath.renderer).toBe(mathRendererVersion);

    // A rebuild refuses a resident room. Leave its editor and wait for the ordinary server to
    // report a loadable, nonresident history before damaging it; no test-only eviction route runs.
    const rebuildSaved = async (artifactId: string, version: number) => {
      await page.goto("about:blank");
      await expect
        .poll(
          async () => {
            const answer = await alice.request.post(
              `${baseUrl}/api/v1/artifacts/${artifactId}/rebuild`,
              { data: {}, headers: { Origin: dashboardOrigin } }
            );
            const body = await answer.text();
            transcript.push(`waiting for room departure: ${answer.status()} ${body}\n`);
            expect(answer.status(), body).toBe(409);
            const code = z.object({ code: z.string() }).parse(JSON.parse(body)).code;
            expect(["DOCUMENT_LIVE", "DOCUMENT_LOADS"]).toContain(code);
            return code;
          },
          { timeout: 120_000 }
        )
        .toBe("DOCUMENT_LOADS");
      expect((await storedVersion(artifactId)).number).toBe(version);
      const broken = await sql(
        `with broken as (update doc_updates set update = decode('ff', 'hex') where artifact_id = '${artifactId}' returning 1) select count(*) from broken`
      );
      expect(Number(broken)).toBeGreaterThan(0);
      await rebuild(artifactId, version);
    };
    await rebuildSaved(newerDocument.id, savedMath.number);
    await page.goto(`/issues/${issue.key}/artifact/${newerDocument.slug}`);
    await expect(editor).toContainText("Under the sum.");
    await formulas();
    const rebuiltRead = await run([
      "doc-read",
      "--issue",
      issue.key,
      "--artifact",
      newerDocument.slug,
    ]);
    expect(rebuiltRead.stdout.startsWith(edited)).toBe(true);

    await rebuild(futureDocument.id);
    await page.goto(`/issues/${issue.key}/artifact/${futureDocument.slug}`);
    await formulas();

    await rebuild(literalDocument.id);
    await page.goto(`/issues/${issue.key}/artifact/${literalDocument.slug}`);
    await expect(editor.locator('[data-math="inline"] annotation')).toHaveText("y");
    await selectTextIn(page, editor, "Literal");
    await page.keyboard.type("Saved literal");
    const holdingFormula = "Saved literal \\$x\\$ beside $y$.\n";
    await expect
      .poll(async () => (await storedVersion(literalDocument.id)).markdown)
      .toBe(holdingFormula);
    const beforeLiteral = await storedVersion(literalDocument.id);
    expect(beforeLiteral.renderer).toBe(mathRendererVersion);
    await placeCaret(page, "after", "Saved literal $x$ beside ", editor);
    await page.keyboard.press("Shift+End");
    await actionBar(page).waitFor({ state: "visible" });
    await page.keyboard.press("Backspace");
    await page.keyboard.type("$y$.");
    await expect(editor.locator("[data-math]")).toHaveCount(0);
    const literal = "Saved literal $x$ beside $y$.\n";
    await expect.poll(async () => (await getArtifactText(literalDocument.id)).markdown).toBe(literal);
    await expect
      .poll(async () => (await storedVersion(literalDocument.id)).markdown)
      .toBe(literal);
    const savedLiteral = await storedVersion(literalDocument.id);
    expect(savedLiteral.number).toBeGreaterThan(beforeLiteral.number);
    expect(savedLiteral.renderer).toBe(rendererVersion);
    await rebuildSaved(literalDocument.id, savedLiteral.number);
    await page.goto(`/issues/${issue.key}/artifact/${literalDocument.slug}`);
    await expect(editor).toContainText("Saved literal $x$ beside $y$.");
    await expect(editor.locator("[data-math]")).toHaveCount(0);
    const literalRead = await run([
      "doc-read",
      "--issue",
      issue.key,
      "--artifact",
      literalDocument.slug,
    ]);
    expect(literalRead.stdout.startsWith(literal)).toBe(true);

    for (const dollarsDocument of dollarsDocuments) {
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
    }
  } finally {
    await testInfo.attach("math-rebuild-cli-and-routes.txt", {
      body: transcript.join("\n"),
      contentType: "text/plain",
    });
    await alice.close();
    rmSync(home, { recursive: true, force: true });
  }
});
