import type { AgentStreamFrame, AgentStreamPart } from "@legion/contracts";

import type { FakeSession } from "./agents";
import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  dashboardOrigin,
} from "./api";
import { expectSettledNear, settledNear } from "./held-turns";
import { frontLiveView } from "./live-views";
import { expect, type Page } from "./test";

export type MessageFrame = Extract<AgentStreamFrame, { kind: "message" }>;

export function sessionOf(runtime: string, id: string): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: `/workspaces/${runtime.toLowerCase().replaceAll(" ", "-")}`,
    machine_id: "reasoning-host",
    roles: [],
    session_id: id,
    title: runtime,
  };
}

export function messageFrame(
  seq: number,
  role: "assistant" | "user",
  id: string,
  at: number,
  parts: AgentStreamPart[],
  streaming = false
): MessageFrame {
  return { kind: "message", message: { at, id, parts, role, streaming }, seq, v: 1 };
}

export function partWord(index: number): string {
  return `quillon${String.fromCharCode(97 + (index % 26))}${String.fromCharCode(97 + Math.floor(index / 26))}zeta`;
}

export function findReasoning(index: number, fenced = false): string {
  const lines = [
    `Turn ${index}: the **${partWord(index)}** step is the one that grew, so I read its \`retryBackoffMs\` first.`,
    "",
    "- the query step is flat;",
    "- the packing step is flat.",
    "",
    ...(fenced ? ["```ts", `const backoff = retryBackoffMs * ${index};`, "```", ""] : []),
  ];
  for (let paragraph = 0; lines.join("\n").length < 1_800; paragraph++) {
    lines.push(
      `Run ${index + paragraph} spent ${200 + paragraph * 13} ms in the upload, and the retry counter rose by ${paragraph * 7 + 3}; nothing else changed between the runs.`,
      ""
    );
  }
  return lines.join("\n");
}

export function landingAnswers(
  from: number,
  count: number
): { answer: string; reasoning: string; turn: string }[] {
  return Array.from({ length: count }, (_, offset) => {
    const index = from + offset;
    return {
      answer: `Turn ${index}: raise the client timeout.`,
      reasoning: findReasoning(index, index % 10 === 0),
      turn: `a-land-${index}`,
    };
  });
}

export interface DenseTargets {
  readonly origin: string;
  readonly issues: readonly string[];
  readonly comments: readonly string[];
  readonly documents: readonly string[];
  readonly projectDocument: { readonly address: string; readonly name: string };
}

export async function seedDenseTargets(): Promise<DenseTargets> {
  await createProject({ key: "CORE", name: "Core" });
  const issues: string[] = [];
  const comments: string[] = [];
  const documents: string[] = [];
  for (let index = 1; index <= 8; index++) {
    const { key } = await createIssue({ project: "CORE", title: `Land the dense page, ${index}` });
    issues.push(key);
    const comment = await createComment(key, {
      body: `Batch ${index} goes first.\n\nThe limit is ${index * 64}.`,
    });
    comments.push(`dispatch://${key}/comment/${comment.id}`);
    if (index % 2 === 1) {
      const { artifact } = await createIssueArtifact(key, {
        content: `# Notes ${index}\n`,
        name: `notes-${index}.md`,
      });
      documents.push(`dispatch://${key}/artifact/${artifact.slug}`);
    }
  }
  const name = "Landing notes";
  const { artifact } = await createProjectDocument("CORE", { content: `# ${name}\n`, name });
  return {
    comments,
    documents,
    issues,
    origin: dashboardOrigin,
    projectDocument: { address: `dispatch://CORE/artifact/${artifact.slug}`, name },
  };
}

export function denseAnswers(
  from: number,
  count: number,
  { comments, documents, issues, origin, projectDocument }: DenseTargets
): { answer: string; reasoning: string; refs: string[]; turn: string }[] {
  return Array.from({ length: count }, (_, offset) => {
    const index = from + offset;
    const pick = (list: readonly string[], step: number) => list[(index + step) % list.length];
    const issue = pick(issues, 0);
    const comment = pick(comments, 3);
    const linked = pick(issues, 5);
    const refs = [
      `dispatch://${issue}`,
      `dispatch://${issue}/spec`,
      comment,
      `${comment}#b-b2`,
      pick(documents, 1),
      projectDocument.address,
      `[${linked}](${origin}/issues/${linked})`,
      `${origin}/issues/${pick(issues, 2)}/conversation`,
      pick(comments, 6),
    ];
    const lines = [
      `Turn ${index}: the **${partWord(index)}** step grew, so I read ${refs[0]} and its spec ${refs[1]} first.`,
      "",
      `- the comment ${refs[2]} asks for a smaller batch;`,
      `- its second block ${refs[3]} names the limit;`,
      `- the notes in ${refs[4]} and ${refs[5]} agree.`,
      "",
    ];
    for (let paragraph = 0; lines.join("\n").length < 1_700; paragraph++) {
      lines.push(
        `Run ${index + paragraph} spent ${200 + paragraph * 13} ms in the upload, and the retry counter rose by ${paragraph * 7 + 3}; nothing else changed between the runs.`,
        ""
      );
    }
    return {
      answer: `Turn ${index}: raise the client timeout, as ${refs[6]} and ${refs[5]} say. Follow-ups: ${refs[7]} and ${refs[8]}.`,
      reasoning: lines.join("\n"),
      refs,
      turn: `a-dense-${index}`,
    };
  });
}

interface Landing {
  readonly top: string;
  readonly before: number;
  readonly line: number;
  readonly moves: number[];
  sampling: boolean;
  allAtOnce?: boolean;
  frameAt?: number;
  texts?: string[];
}

declare global {
  interface Window {
    landing?: Landing;
  }
}

export const LOADS = 10;

export type Landed = Landing & { readonly farthest: number; readonly landedIn: number };

export async function landEarlierPage(
  page: Page,
  id: string,
  cursor: string,
  earlier: readonly { turn: string }[],
  newest: string,
  ready: () => Promise<void> = async () => {}
): Promise<Landed> {
  await page.goto(`/agents/${id}/live`);
  const view = frontLiveView(page);
  const thread = view.getByTestId("agent-thread");
  await expect(view.locator(`[data-message-id="${newest}"]`)).toBeVisible();
  await thread.evaluate((scroller) => {
    scroller.scrollTop = 0;
  });
  const load = view.getByRole("button", { exact: true, name: "Load earlier turns" });
  await expect(load).toBeVisible();
  await expectSettledNear(thread);
  await ready();
  await thread.evaluate(
    (scroller, ids) => {
      performance.clearResourceTimings();
      performance.setResourceTimingBufferSize(1_000);
      const screenTop = () => scroller.getBoundingClientRect().top;
      const first = [...scroller.querySelectorAll("[data-message-id]")].find(
        (turn) => turn.getBoundingClientRect().bottom > screenTop() + 1
      );
      if (first === undefined) throw new Error("no turn is on the thread's screen");
      const top = first.getAttribute("data-message-id") ?? "";
      const offset = () =>
        (scroller.querySelector(`[data-message-id="${top}"]`)?.getBoundingClientRect().top ??
          Number.NaN) - screenTop();
      const landing: Landing = {
        before: offset(),
        line: Number.parseFloat(getComputedStyle(first).lineHeight),
        moves: [],
        sampling: true,
        top,
      };
      const watch = new MutationObserver(() => {
        const drawn = new Map(
          [...scroller.querySelectorAll("[data-message-id]")].map((turn) => [
            turn.getAttribute("data-message-id"),
            turn,
          ])
        );
        const landed = ids.filter((each) => drawn.has(each));
        if (landed.length === 0) return;
        watch.disconnect();
        landing.allAtOnce = landed.length === ids.length;
        landing.texts = ids.map((each) => drawn.get(each)?.textContent ?? "");
        requestAnimationFrame(() => {
          landing.frameAt = performance.now();
        });
      });
      watch.observe(scroller, { childList: true, subtree: true });
      const sample = () => {
        landing.moves.push(offset() - landing.before);
        if (landing.sampling) requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
      window.landing = landing;
    },
    earlier.map(({ turn }) => turn)
  );
  await load.click();
  await expect.poll(() => page.evaluate(() => window.landing?.frameAt !== undefined)).toBe(true);
  await expect
    .configure({ soft: true })
    .poll(() => settledNear(thread), { timeout: 2_500 })
    .toBe(true);
  const reading = await page.evaluate((before) => {
    const landing = window.landing;
    if (landing === undefined) throw new Error("the page records no landing");
    landing.sampling = false;
    const read = performance
      .getEntriesByType("resource")
      .filter((entry) => {
        const url = new URL(entry.name);
        return (
          url.pathname.endsWith("/stream/history") && url.searchParams.get("before") === before
        );
      })
      .at(-1) as PerformanceResourceTiming | undefined;
    return { ...landing, responseEnd: read?.responseEnd };
  }, cursor);
  if (reading.responseEnd === undefined || reading.frameAt === undefined) {
    throw new Error("the history read or the page's landing went unrecorded");
  }
  return {
    ...reading,
    farthest: Math.max(...reading.moves.map((move) => Math.abs(move))),
    landedIn: reading.frameAt - reading.responseEnd,
  };
}
