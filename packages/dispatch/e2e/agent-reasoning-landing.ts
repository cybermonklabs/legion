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

/**
 * What `agent-reasoning-open.e2e.ts` and `agent-held-turns.e2e.ts` publish to the agent live view
 * and read of it: a session and its turns' frames, answers with reasoning in the runtimes' form,
 * answers dense with references to records made through Dispatch's own routes, and each landing
 * of a page of earlier turns as the page records it, frame by frame.
 */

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

/** A word no other part holds: letters only, so a formatted body keeps it whole. */
export function partWord(index: number): string {
  return `quillon${String.fromCharCode(97 + (index % 26))}${String.fromCharCode(97 + Math.floor(index / 26))}zeta`;
}

/** About 1,900 characters of reasoning in the runtimes' form, holding the part's own word, and a
 *  fenced block where `fenced`. */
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

/** `count` answers from the `from`th on, each with reasoning in the runtimes' form just under the
 *  parse worker's threshold, every tenth with a fenced block, and the answer's own line. */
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

/** The records a page of turns dense with references names, made through Dispatch's own routes so
 *  the live view's reads of them answer: issues, a comment on each, issues' documents and a
 *  project document, each by its address, and the origin a Dispatch-origin link is written at. */
export interface DenseTargets {
  readonly origin: string;
  readonly issues: readonly string[];
  readonly comments: readonly string[];
  readonly documents: readonly string[];
  readonly projectDocument: { readonly address: string; readonly name: string };
}

/** Eight issues of project CORE, a comment of two paragraphs (two blocks) on each, a document on
 *  every other one, and a project document: what `denseAnswers` writes references to. */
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

/** `count` answers from the `from`th on, dense with references as a Legion session writes them:
 *  reasoning just under the parse worker's threshold holding the part's own word, an issue, its
 *  spec, a comment, a block of it, an issue's document and the project document; and an answer
 *  with a Dispatch-origin link, a dashboard address and more addresses. `refs` lists each
 *  reference as written, so a check can set apart the words a name stands in place of. */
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

/** What the page records of a page of earlier turns as it lands. */
interface Landing {
  /** The turn at the top of the thread's screen before the press, and its offset from the
   *  screen's top then. */
  readonly top: string;
  readonly before: number;
  /** One line of that turn's text. */
  readonly line: number;
  /** How far that turn stood from its offset at each frame since, while `sampling`. */
  readonly moves: number[];
  sampling: boolean;
  /** Whether the first change that put a turn of the page in the page put all of them there. */
  allAtOnce?: boolean;
  /** When the frame after that change began. */
  frameAt?: number;
  /** Each turn of the page's words as it landed, in the page's order. */
  texts?: string[];
}

declare global {
  interface Window {
    /** The landing of a page of earlier turns, as the page records it. */
    landing?: Landing;
  }
}

/** How many times the row lands the page, as c-reasoning-kept's other timed steps load theirs. */
export const LOADS = 10;

/** One landing of a page of earlier turns: what the page recorded, the ms from the history
 *  read's `responseEnd` to the frame after the page landed, and the farthest the turn at the top
 *  of the screen stood from its place. */
export type Landed = Landing & { readonly farthest: number; readonly landedIn: number };

/**
 * Loads the live view of session `id` afresh on its replay, takes the reader up to "Load earlier
 * turns" once the turns near them are drawn in full and `ready` answers, presses it, and reads the
 * page of `earlier` turns, before `cursor`, landing: each frame until the turns near the reader
 * are drawn in full. `newest` is the replay's newest turn, which the view draws first.
 */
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
      // The page's own reads before the press would leave no room for the history read's entry.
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
  // Formatting reaches the turns near the reader within 2.5 s; soft, so the page's reading is
  // kept where it does not.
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
