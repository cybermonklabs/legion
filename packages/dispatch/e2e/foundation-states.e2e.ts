/** @stack real A held attachment must settle on the correct issue and hand off focus after server readback. */
import { readCallers, verifyCallers } from "../web/scripts/design-app";
import { createIssue, createProject, getArchitecture, getIssue, patchIssue, putArchitectureSource, syncArchitectureSource } from "./api";
import { attachmentBase, checkReceipt, compareReading } from "./design-state-base";
import { type Branch, measure, type Reading, type State } from "./design-state-checks";
import { unassignedBase } from "./design-state-words";
import { seedFakeGithub } from "./fake-github-helpers";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { onBody } from "./keyboard-issue";
import { expect, test } from "./test";
import { asUser } from "./users";

const caller = "UnassignedRow";
const submitted = { ids: ["web"], mode: "explicit" };
const expected = { ids: ["web"], inherited_from: null, mode: "explicit", reason: null, unknown: [] };

async function seed() {
  await createProject({ key: "CORE", name: "Core" });
  const files = { "web.md": "---\ntitle: Web\n---\nThe site.\n", "api.md": "---\ntitle: API\n---\nThe service.\n" };
  await seedFakeGithub({ "legion/arch": { contents: "read", files, installation_id: 101 } });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  expect((await syncArchitectureSource("CORE", "legion/arch")).last_error).toBeNull();
  for (const title of ["One", "Two", "Three"]) await createIssue({ project: "CORE", title });
  const issues = (await getArchitecture("CORE")).unassigned ?? [];
  expect(issues).toHaveLength(3);
  return issues;
}

for (const width of [1440, 1024, 390]) {
  for (const branch of ["owned", "lost"] as const satisfies readonly Branch[]) {
    test(`${caller} at ${width} keeps its fields through a refused attachment and retry with ${branch} focus`, async ({ browser }, info) => {
      const inventory = await readCallers();
      const entry = inventory.find(item => item.name === caller);
      if (!entry) throw new Error(`Unlisted caller ${caller}`);
      const anchor = attachmentBase(entry,
        { path: "web/src/features/architecture/ArchitecturePage.test.tsx", first: 946, last: 986 },
        { path: "e2e/architecture.e2e.ts", first: 278, last: 328 }
      );
      expect(unassignedBase.widths).toContain(width);
      const issues = await seed();
      const context = await asUser(browser, "alice", { viewport: { width, height: 1000 } });
      const page = await context.newPage();
      const attempts = [Promise.withResolvers<void>(), Promise.withResolvers<void>()];
      const retried = Promise.withResolvers<number>();
      const writes: { method: string; url: string; body: unknown }[] = [];
      try {
        await page.goto("/projects/CORE/architecture?view=unassigned");
        const surface = page.getByTestId(entry.surface);
        const rows = surface.getByRole("listitem");
        await expect(rows).toHaveCount(3);
        const keys = await rows.evaluateAll((nodes) => nodes.map(node => node.getAttribute("data-attachment-key") ?? ""));
        expect([...keys].sort()).toEqual(issues.map(issue => issue.key).sort());
        const [subject, neighbor, last] = keys;
        const issue = issues.find(item => item.key === subject);
        if (!issue) throw new Error(`${caller} missing subject`);
        const path = `/api/v1/issues/${subject}`;
        const label = `${caller} ${subject} ${width} ${branch}`;
        const row = surface.getByTestId(`attachment-${subject}`);
        await expect(row, `${label} original root`).toHaveCount(1);
        await expect(row).toHaveAttribute("data-attachment-key", subject);
        const root = await row.elementHandle();
        const originalSurface = await surface.elementHandle();
        const title = row.getByRole("link", { name: `${subject} · ${issue.title}`, exact: true });
        await expect(title).toHaveAttribute("href", `/issues/${subject}`);
        await expect(title).toHaveAttribute("data-dispatch-ref", `dispatch://${subject}`);
        const attach = row.getByRole("button", { name: `Attach ${subject} to components` });
        const other = surface.getByTestId(`attachment-${neighbor}`);
        await page.evaluate(() => document.fonts.ready.then(() => {}));
        await row.scrollIntoViewIfNeeded();
        const readings = new Map<State, Reading>();
        const observe = async (state: State) => {
          const reading = await measure(root, row, subject, `${label} ${state}`);
          const baseWords = state === "pending" || state === "retry" ? anchor.saving : anchor.ready;
          compareReading(`${label} ${state}`, state, baseWords, readings.get("idle") ?? reading, reading);
          const fields = reading.words.flatMap(({ name }) => name === "title" ? ["key", name] : [name]);
          expect(fields, `${label} ${state} fields`).toEqual(entry.fields);
          if (readings.has(state)) throw new Error(`${label} duplicate ${state}`);
          readings.set(state, reading);
        };
        await observe("idle");
        const reason = "Component membership refused";
        await page.route("**/api/v1/issues/*", async route => {
          const req = route.request();
          if (req.method() !== "PATCH") return route.fallback();
          const attempt = writes.length;
          writes.push({ method: req.method(), url: new URL(req.url()).pathname, body: req.postDataJSON() });
          if (!attempts[attempt]) return route.abort();
          if (attempt === 0) {
            await attempts[0].promise;
            return route.fulfill({ json: { code: "ISSUE_INPUT", error: reason }, status: 422 });
          }
          const response = await route.fetch();
          retried.resolve(response.status());
          await attempts[1].promise;
          return route.fulfill({ response });
        });
        const send = async (state: "pending" | "retry") => {
          await attach.click();
          await page.getByRole("option", { name: "web · Web" }).click();
          await page.getByRole("combobox", { name: "Search components" }).press("Escape");
          const count = state === "pending" ? 1 : 2;
          await expect.poll(() => writes.length, `${label} ${state} write evidence`).toBe(count);
          expect(writes[count - 1], `${label} ${state} write match`).toMatchObject({ method: "PATCH", url: path, body: { components: submitted } });
          await expect(row.getByRole("status")).toHaveText("Saving…");
          await expect(attach).toHaveAttribute("aria-disabled", "true");
          await expect(attach).toBeFocused();
          await observe(state);
        };
        await send("pending");
        attempts[0].resolve();
        await expect(row.getByRole("alert")).toContainText(reason);
        await expect(attach).toBeEnabled();
        await observe("failed");
        expect((await getIssue(subject)).components).not.toMatchObject(submitted);
        await send("retry");
        expect(await retried.promise, `${label} server retry`).toBe(200);
        const offsets = await scrollOffsets(page);
        if (branch === "lost") {
          const move = other.getByRole("button", { name: `Attach ${neighbor} to components` });
          await move.focus();
          await expect(move).toBeFocused();
          await patchIssue(neighbor, { components: { ids: ["api"], mode: "explicit" } });
          await expect(move).toHaveCount(0);
          await expect.poll(() => onBody(page)).toBe(true);
        }
        const before = await offsets();
        expect(await root.evaluate(node => node.isConnected), `${label} premature removal`).toBe(true);
        const result = page.waitForResponse(response => response.request().method() === "PATCH" && new URL(response.url()).pathname === path);
        attempts[1].resolve();
        const response = await result;
        expect(response.status(), `${label} real success`).toBe(200);
        expect(writes).toHaveLength(2);
        const actual = (await getIssue(subject)).components;
        expect(actual, `${label} domain readback`).toEqual(expected);
        await expect.poll(() => root.evaluate(node => node.isConnected), `${label} captured root removal`).toBe(false);
        await expect(surface).toBeVisible();
        expect(await surface.evaluate((node, before) => node === before, originalSurface), `${label} original surface`).toBe(true);
        await expect(surface.locator(`[data-attachment-key="${subject}"], a[href="/issues/${subject}"]`), `${label} replacement card`).toHaveCount(0);
        await expect(surface).not.toContainText(`${subject} ·`);
        await expect(surface.getByTestId(`attachment-${last}`)).toBeVisible();
        if (branch === "lost") await expectStillOnBody(page, offsets, before, label);
        else await expect(other.getByRole("link"), `${label} owned handoff`).toBeFocused();
        const focus = await page.evaluate(() => document.activeElement === document.body ? "body" : document.activeElement?.getAttribute("href"));
        const expectedFocus = anchor.completion[branch] === "next issue link" ? `/issues/${neighbor}` : "body";
        expect(focus, `${label} focus`).toBe(expectedFocus);
        const receipt = { caller, subject, branch, width, state: "done", method: response.request().method(), url: new URL(response.url()).pathname, status: response.status(), expected, actual, removed: true, expectedFocus, focus };
        checkReceipt({ caller, subject, branch, width, expected, expectedFocus }, receipt);
        verifyCallers(inventory, [[caller, [...readings.keys(), receipt.state]]]);
        const report = { label, anchor, writes, readings: Object.fromEntries(readings), receipt };
        console.log("STATE_READING", JSON.stringify(report));
        await info.attach("header-states.json", { contentType: "application/json", body: JSON.stringify(report) });
      } finally {
        for (const gate of attempts) gate.resolve();
        await context.close();
      }
    });
  }
}
