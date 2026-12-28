/** @stack real native keyboard events in a connected editor, followed by a server read. */
import { createIssue, createProject, getArtifactText, uploadIssueFile } from "./api";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { expect, test } from "./test";

function documentAtLimit() {
  let body = "";
  const width = Math.floor(1048576 / 374);
  const fill = "ordinary document text for a repeatable measurement ".repeat(60);
  for (let i = 0; i < 374; i++) {
    const size = i === 373 ? 1048576 - body.length : width;
    const start = `- Row${String(i).padStart(4, "0")} rev0000 `;
    body += start + fill.slice(0, size - start.length - 2) + "z\n";
  }
  return body;
}

// SLOW(>=2s): replace one existing byte on each press so the server can settle every edit at its limit.
test("largest document keypress reaches the next rendered frame within the page target", async ({ page }) => {
  const spec = documentAtLimit();
  expect(Buffer.byteLength(spec)).toBe(1048576);
  await createProject({ key: "KEY", name: "Full document typing" });
  const issue = await createIssue({ project: "KEY", title: "Type into a full document", spec: "Start.\n" });
  const upload = await uploadIssueFile(issue.key, {
    bytes: new TextEncoder().encode(spec),
    contentType: "text/markdown",
    name: "spec.md",
  });
  expect(upload.artifact.id).toBe(issue.primary_artifact_id);
  expect((await getArtifactText(issue.primary_artifact_id)).markdown === spec).toBe(true);
  await openSpec(page, issue.key, "Row0000 rev0000");
  const editor = documentEditor(page);
  const scope = editor.locator("li").first();
  await expect(editor.locator("li")).toHaveCount(374);
  await scope.scrollIntoViewIfNeeded();
  await placeCaret(page, "after", "Row0000 rev0000", scope);
  const samples: number[] = [];
  for (const key of "xabcdefghijklmnopqrst") {
    await page.keyboard.press("Shift+ArrowLeft");
    const clock = await editor.evaluateHandle((el, key) => {
      const done = Promise.withResolvers<number>();
      el.addEventListener("keydown", (evt) => {
        if (!(evt instanceof KeyboardEvent) || !evt.isTrusted || evt.key !== key) {
          done.reject(new Error("the editor did not receive the expected native key"));
          return;
        }
        const start = evt.timeStamp;
        if (key === "x") {
          const until = performance.now() + 240;
          while (performance.now() < until) {}
        }
        const afterUpdate = () => {
          const item = el.querySelector("li");
          const visible = item?.getBoundingClientRect();
          if (!item?.textContent?.includes(`Row0000 rev000${key} `) || !visible || visible.bottom < 0 || visible.top >= innerHeight) {
            requestAnimationFrame(afterUpdate);
            return;
          }
          requestAnimationFrame(() => done.resolve(performance.now() - start));
        };
        requestAnimationFrame(afterUpdate);
      }, { capture: true, once: true });
      return { elapsed: done.promise };
    }, key);
    await page.keyboard.press(key);
    const elapsed = await clock.evaluate(value => value.elapsed);
    await clock.dispose();
    expect(elapsed).toBeGreaterThan(0);
    console.log("full-document-key", JSON.stringify({key, elapsed}));
    if (key === "x") expect(elapsed).toBeGreaterThan(200);
    else samples.push(elapsed);
  }
  expect(samples).toHaveLength(20);
  const p90 = samples.toSorted((a, b) => a - b)[17];
  console.log("full-document-p90", JSON.stringify({p90, samples, bytes: 1048576}));
  const expected = spec.replace("Row0000 rev0000", "Row0000 rev000t");
  await expect.poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown === expected).toBe(true);
  await page.reload();
  await expect(documentEditor(page).locator("li").first()).toContainText("Row0000 rev000t");
  expect(p90).toBeLessThanOrEqual(200);
});
