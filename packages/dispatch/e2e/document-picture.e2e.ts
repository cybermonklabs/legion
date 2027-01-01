/** @stack real a second page loads a long document with an author mark in each paragraph, which the
 * first page wrote and the server stored
 */

import { createIssue, createProject, getArtifactText } from "./api";
import { documentEditor, openSpec, paste } from "./editor";
import { rewriteScripts } from "./rewrite-scripts";
import { expect, test } from "./test";
import { asUser } from "./users";

interface Handle {
  readonly view: {
    readonly dom: Element;
    readonly isDestroyed: boolean;
    readonly state: {
      readonly doc: { readonly content: { readonly size: number }; readonly childCount: number };
      readonly schema: { readonly marks: Record<string, { create(attrs: object): object }> };
      readonly tr: { addMark(from: number, to: number, mark: object): object };
    };
    dispatch(tr: object): void;
  };
}

declare global {
  interface Window {
    __loadHandle?: Handle;
    __loadTasks?: { at: number; ms: number; blocks: number }[];
  }
}

function capturing(source: string): { code: string; rewritten: number } {
  let rewritten = 0;
  const code = source.replace(
    /(?<![.\w$#])([A-Za-z_$][\w$]*)\.setBlockMarks\(/g,
    (_call, receiver: string) => {
      rewritten += 1;
      return `(globalThis.__loadHandle=${receiver}).setBlockMarks(`;
    }
  );
  return { code, rewritten };
}

test.describe.configure({ mode: "default" });

for (const { count, rate } of [
  { count: 10000, rate: 1 },
  { count: 20000, rate: 1 },
  { count: 5000, rate: 4 },
  { count: 10000, rate: 4 },
  { count: 20000, rate: 2 },
]) {
  // SLOW(>=2s): a long document is pasted, stored and opened again.
  test(`measures how long a page takes to open ${count} pasted paragraphs, ${rate} times slower`, async ({ browser }) => {
    test.setTimeout(860_000);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec: "First.\n", title: "Long" });
    const last = `Paragraph ${count - 1} ends.`;
    const html = Array.from({ length: count }, (_, at) => `<p>Paragraph ${at} ends.</p>`).join("");
    const told: string[] = [];
    const alice = await asUser(browser, "alice");
    const bob = await asUser(browser, "bob");
    try {
      await rewriteScripts(alice, capturing);
      const writer = await alice.newPage();
      await openSpec(writer, issue.key, "First.");
      await documentEditor(writer).click();
      await writer.keyboard.press("Control+End");
      let began = Date.now();
      await paste(writer, { html, text: last });
      told.push(`paste ${Date.now() - began} ms`);
      told.push(
        await documentEditor(writer).evaluate((dom) => {
          const view = window.__loadHandle?.view;
          if (view === undefined || view.dom !== dom) throw new Error("no editor was captured");
          const { doc, schema, tr } = view.state;
          const at = performance.now();
          const mark = schema.marks.proofAuthored?.create({ by: "human:alice" });
          if (mark === undefined) throw new Error("no proofAuthored mark");
          view.dispatch(tr.addMark(0, doc.content.size, mark));
          return `marked ${doc.childCount} blocks in ${Math.round(performance.now() - at)} ms`;
        })
      );
      told.push(`written with ${await documentEditor(writer).locator("span[data-proof='authored']").count()} marks`);
      await writer.keyboard.press("Control+End");
      await writer.keyboard.type(" stored");
      await expect
        .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown.includes(`${last} stored`), {
          timeout: 240_000,
        })
        .toBe(true);
      await alice.close();
      const reader = await bob.newPage();
      await reader.addInitScript(() => {
        const tasks: { at: number; ms: number; blocks: number }[] = [];
        window.__loadTasks = tasks;
        new PerformanceObserver((list) => {
          const blocks = document.querySelector(".ProseMirror")?.childElementCount ?? 0;
          for (const { duration, startTime } of list.getEntries()) {
            tasks.push({ at: Math.round(startTime), blocks, ms: Math.round(duration) });
          }
        }).observe({ buffered: true, type: "longtask" });
      });
      await (await bob.newCDPSession(reader)).send("Emulation.setCPUThrottlingRate", { rate });
      began = Date.now();
      await reader.goto(`/issues/${issue.key}/spec`);
      const whole = await expect(documentEditor(reader))
        .toContainText(last, { timeout: 300_000 })
        .then(() => true)
        .catch(() => false);
      const paragraphs = await documentEditor(reader).locator("p").count();
      told.push(`${whole ? "opened in" : "NOT open after"} ${Date.now() - began} ms, ${paragraphs} paragraphs`);
      told.push(
        `authored ${await documentEditor(reader).locator("span[data-proof='authored']").count()}`
      );
      told.push(
        await reader.evaluate(() => {
          const tasks = window.__loadTasks ?? [];
          const say = ({ at, blocks, ms }: { at: number; ms: number; blocks: number }) =>
            `${blocks}@${at}+${ms}`;
          const loading = tasks.filter(({ blocks }) => blocks > 0 && blocks < 1_000_000);
          const counts = new Set(loading.map(({ blocks }) => blocks));
          const whole = Math.max(...counts);
          const during = loading.filter(({ blocks }) => blocks < whole).map(({ ms }) => ms);
          const longest = [...tasks].sort((left, right) => right.ms - left.ms).slice(0, 8);
          return `${counts.size} different counts of blocks; longest while it loads ${Math.max(0, ...during)} ms; ${tasks.length} long tasks; longest ${longest.map(say).join(" ")}; first ${tasks.slice(0, 14).map(say).join(" ")}; last ${tasks.slice(-8).map(say).join(" ")}`;
        })
      );
      if (whole) {
        await documentEditor(reader).click();
        await reader.keyboard.press("Control+End");
        const keys = await documentEditor(reader).evaluate(() =>
          Array.from({ length: 10 }, () => {
            const at = performance.now();
            document.execCommand("insertText", false, "x");
            return Math.round(performance.now() - at);
          })
        );
        told.push(`ten keys ${keys.join(" ")} ms`);
      }
    } finally {
      await bob.close();
    }
    throw new Error(`PAGELOAD ${count} at 1/${rate}: ${told.join("; ")}`);
  });
}
