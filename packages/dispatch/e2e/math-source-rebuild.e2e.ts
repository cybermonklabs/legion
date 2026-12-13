/** @stack real An ordinary server must accept the editor's change to an existing formula and rebuild
 *  that saved version as math. A recording cannot persist the edit or seed a rebuilt room. */
import { randomUUID } from "node:crypto";
import { mkdirSync } from "node:fs";
import { MATH_RENDERER_VERSION } from "@legion/contracts/dispatch-api-limits";
import { expect, type Locator, test } from "@playwright/test";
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
import { connectedDot, documentEditor, placeCaret } from "./editor";
import { sql } from "./psql";
import { asUser } from "./users";

const seed = fixture("math-source-rebuild").markdown;
const source = seed.split("$")[1] ?? "";
const displaySource = seed.split("\n\n")[1]?.split("\n")[1] ?? "";
const addition = "+z_2";
const editedSource = `${source}${addition}`;
const edited = seed.replace(`$${source}$`, `$${editedSource}$`);
const versionSchema = z.object({ markdown: z.string(), number: z.number(), renderer: z.number() });

// The reset fixture calls test-only routes, so this row owns a unique project and needs no reset.
test.skip(process.env.DISPATCH_TEST_CREATE_STAGED === "1", "requires a non-creating server");

async function expectFormulas(editor: Locator, inlineSource: string): Promise<void> {
  await expect(editor.locator("[data-math]")).toHaveCount(2);
  for (const [kind, expected] of [
    ["inline", inlineSource],
    ["block", displaySource],
  ] as const) {
    const formula = editor.locator(`[data-math="${kind}"]`);
    await expect(formula).toHaveCount(1);
    await expect(formula).toHaveAttribute("data-math-state", "ready");
    await expect(formula.locator("[data-math-source]")).toHaveText(expected);
    await expect(formula.locator("[data-math-source]")).toBeHidden();
    await expect(formula.locator(".katex")).toBeVisible();
    await expect(formula.locator("annotation")).toHaveText(expected);
  }
  await expect(
    editor.locator('[data-math-state="error"], [data-math-error]:not(:empty)')
  ).toHaveCount(0);
}

// SLOW(>=2s): saves a real source edit and waits for ordinary room eviction before rebuilding it.
test("an ordinary build saves a changed formula source, reopens it and rebuilds both formulas again", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  expect(seed.split(`$${source}$`)).toHaveLength(2);
  expect(seed.split(`$$\n${displaySource}\n$$`)).toHaveLength(2);
  const transcript: string[] = [];
  const home = testInfo.outputPath("cli-home");
  mkdirSync(home, { recursive: true });
  const alice = await asUser(browser, "alice");
  try {
    if (process.env.DISPATCH_E2E_TEST_HOOKS === "0") {
      const hook = await fetch(`${baseUrl}/api/v1/artifacts/_test/quiesce`, {
        headers: { Authorization: `Bearer ${e2eAgentToken}` },
        method: "POST",
      });
      expect(hook.status, "the no-settings server exposes no test hook").toBe(404);
    }
    const project = `MS${randomUUID().replaceAll("-", "").slice(0, 8).toUpperCase()}`;
    await createProject({ key: project, name: "Existing formula source" });
    const issue = await createIssue({ project, title: "Save an existing formula source" });
    const { artifact } = await createIssueArtifact(issue.key, {
      content: seed,
      name: "formula-source.md",
    });
    const storedVersion = async () =>
      versionSchema.parse(
        JSON.parse(
          await sql(
            `select json_build_object('number', number, 'markdown', markdown, 'renderer', renderer_version)::text from artifact_versions where artifact_id = '${artifact.id}' order by number desc limit 1`
          )
        )
      );
    const rebuildPath = `/api/v1/artifacts/${artifact.id}/rebuild`;
    const awaitDepartedRoom = async () => {
      await expect
        .poll(
          async () => {
            const response = await alice.request.post(`${baseUrl}${rebuildPath}`, {
              data: {},
              headers: { Origin: dashboardOrigin },
            });
            const body = await response.text();
            transcript.push(`POST ${rebuildPath}\n${response.status()} ${body}\n`);
            expect(response.status(), body).toBe(409);
            const code = z.object({ code: z.string() }).parse(JSON.parse(body)).code;
            expect(["DOCUMENT_LIVE", "DOCUMENT_LOADS"]).toContain(code);
            return code;
          },
          { timeout: 120_000 }
        )
        .toBe("DOCUMENT_LOADS");
    };
    const rebuildStoredVersion = async (number: number) => {
      const broken = await sql(
        `with broken as (update doc_updates set update = decode('ff', 'hex') where artifact_id = '${artifact.id}' returning 1) select count(*) from broken`
      );
      expect(Number(broken)).toBeGreaterThan(0);
      const response = await alice.request.post(`${baseUrl}${rebuildPath}`, {
        data: {},
        headers: { Origin: dashboardOrigin },
      });
      const body = await response.text();
      transcript.push(`POST ${rebuildPath}\n${response.status()} ${body}\n`);
      expect(response.status(), body).toBe(200);
      const rebuilt = z
        .object({ removed_updates: z.number(), source_version: z.number() })
        .parse(JSON.parse(body));
      expect(rebuilt.source_version).toBe(number);
      expect(rebuilt.removed_updates).toBeGreaterThan(0);
    };
    const expectStoredText = async (markdown: string) => {
      await expect.poll(async () => (await getArtifactText(artifact.id)).markdown).toBe(markdown);
      await expect.poll(async () => (await storedVersion()).markdown).toBe(markdown);
      const read = await runDispatch(
        ["doc-read", "--issue", issue.key, "--artifact", artifact.slug],
        home
      );
      transcript.push(`dispatch doc-read\n${read.stdout}${read.stderr}\nexit ${read.code}\n`);
      expect(read.code, read.stdout + read.stderr).toBe(0);
      expect(read.stdout.startsWith(markdown)).toBe(true);
    };

    await awaitDepartedRoom();
    const uploaded = await storedVersion();
    expect(uploaded.number).toBe(1);
    expect(uploaded.renderer, "a non-creating server stores uploaded dollars as text").toBeLessThan(
      MATH_RENDERER_VERSION
    );
    const encoded = Buffer.from(seed).toString("base64");
    expect(
      await sql(
        `with seeded as (update artifact_versions set markdown = convert_from(decode('${encoded}', 'base64'), 'UTF8'), renderer_version = ${MATH_RENDERER_VERSION} where artifact_id = '${artifact.id}' and number = 1 returning 1) select count(*) from seeded`
      )
    ).toBe("1");
    expect(await storedVersion()).toEqual({
      markdown: seed,
      number: 1,
      renderer: MATH_RENDERER_VERSION,
    });
    await rebuildStoredVersion(1);
    const page = await alice.newPage();
    const editor = documentEditor(page);
    const path = `/issues/${issue.key}/artifact/${artifact.slug}`;
    await page.goto(path);
    await expect(editor).toHaveAttribute("contenteditable", "true");
    await expect(connectedDot(page)).toHaveText("connected");
    await expectFormulas(editor, source);
    await expectStoredText(seed);

    const inline = editor.locator('[data-math="inline"]');
    await inline.locator("[data-math-preview]").click();
    await expect(inline.locator("[data-math-source]")).toBeVisible();
    await placeCaret(page, "after", source, inline.locator("[data-math-source]"));
    await page.keyboard.type(addition);
    await placeCaret(page, "after", "first.");
    await expectFormulas(editor, editedSource);
    await expectStoredText(edited);
    const saved = await storedVersion();
    expect(saved.number).toBeGreaterThan(1);
    expect(saved.renderer, "the ordinary save keeps the math grammar's stamp").toBe(
      MATH_RENDERER_VERSION
    );

    await page.reload();
    await expect(connectedDot(page)).toHaveText("connected");
    await expectFormulas(editor, editedSource);
    await expectStoredText(edited);

    await page.goto("about:blank");
    await awaitDepartedRoom();
    expect(await storedVersion()).toEqual(saved);
    await rebuildStoredVersion(saved.number);
    await page.goto(path);
    await expect(connectedDot(page)).toHaveText("connected");
    await expectFormulas(editor, editedSource);
    await expectStoredText(edited);
    expect(await storedVersion()).toEqual(saved);
  } finally {
    await testInfo.attach("ordinary-source-save-and-rebuild.txt", {
      body: transcript.join("\n"),
      contentType: "text/plain",
    });
    await alice.close();
  }
});
