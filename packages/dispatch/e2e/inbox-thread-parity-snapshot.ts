import { createHash } from "node:crypto";
import { writeFile } from "node:fs/promises";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts/dispatch-api-constants";
import type {
  APIResponse,
  Browser,
  BrowserContext,
  CDPSession,
  Locator,
  Page,
  Request,
  Response,
  Route,
  TestInfo,
} from "@playwright/test";
import { chromium, test as diagTest } from "@playwright/test";
import { appendFileSync, mkdirSync } from "node:fs";
import { join as diagJoin } from "node:path";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { PRESS_LIMIT_MS, TIMING_MARK } from "../web/src/lib/timing-contract";
import type {
  AnchoredOpenGeometry,
  ConversationInteraction,
  ConversationObservation,
  ConversationReadActivity,
  ConversationReadScope,
  ConversationReadSetup,
  ConversationRequest,
  ConversationStage,
  ConversationTurn,
  Json,
  NativePaintEvidence,
  NativePaintFrame,
  PaintedApplication,
  PaintImage,
  PairedPressSetup,
  PairRumState,
  PairSeats,
  ParityRecord,
  ParitySnapshot,
  RegistryDeliveryRead,
  RegistrySideDelivery,
  ReversePinStage,
  Surface,
  Turn,
} from "./acceptance/inbox-thread-parity-compare";
import {
  aliasConversationDrawn,
  browserReceiptFrame,
  browserRequestTiming,
  CONVERSATION_TEXT_BLOCKS,
  conversationNameSelector,
  conversationStageDifferences,
  conversationTreeText,
  cropPaintPNG,
  frozenThreadBase,
  isThreadRegistryRead,
  paintWitnessGreenPrefix,
  refetchIntervalWaitMs,
  reversePinDifferences,
  threadRegistryHasTitle,
  verifyPaintWitnessPNG,
  withPaintDeadline,
} from "./acceptance/inbox-thread-parity-compare";
import type {
  OpenStages,
  StageCapture,
  StagedParityRecord,
} from "./acceptance/inbox-thread-parity-stages";
import { chromiumLaunch } from "./chromium-network";
import { nextFrames } from "./frames";
import { processPinHeader, responseAttributionHeader } from "./harness-processes";
import { inboxList, inboxPane, inboxRow, selectedRow, selectRow } from "./inbox-pane";
import type { PairReceiptReading } from "./inbox-thread-pair-observations";
import type { ParityAliases, ParitySeed, ParityThread } from "./inbox-thread-parity-seed";
import { THREAD_SESSION } from "./inbox-threads";
import { hasReadingPane } from "./reading-pane";
import { settledState, settledValue } from "./settled";
import { expect } from "./test";

/** Which build this run records. A base captures each open once, after its placement settles; a
 *  candidate also captures it at its completed-result mark (`inbox-thread-parity-stage-rules.ts`). */
const build = process.env.DISPATCH_E2E_THREAD_PARITY_BUILD || "candidate";
if (build !== "base" && build !== "candidate")
  throw new Error(`DISPATCH_E2E_THREAD_PARITY_BUILD must be base or candidate, not ${build}`);
export const PARITY_BUILD: "base" | "candidate" = build;

/** The app sends an over-bound mark at the press's bound, so a wait past it learns nothing more;
 *  the second beyond it covers the mark's own delivery. */
const MARK_WAIT_MS = PRESS_LIMIT_MS + 1_000;
/** The instrument's bound on a placement, which no product deadline sets: a placement still
 *  unsettled then is reported with what it was waiting on. */
const PLACEMENT_WAIT_MS = 30_000;
/** How many animation frames a settled result holds unchanged. */
const SETTLED_FRAMES = 5;

interface SnapshotWindow extends Window {
  DD_RUM?: DatadogRum;
  /** The GET reads of `/api/` the page has started and not yet received whole, and how many it
   *  has started since they were first watched. */
  __parityReads?: { out: number; started: number };
  __parityMarks?: true;
  __threadParity?: {
    selector: string;
    /** The row whose press this watch is armed for. */
    row: string | null;
    /** How many reads the page had started when the watch was armed. */
    armedReads: number;
    captured: Surface | null;
    mark: { surface: Surface } | { refused: string } | null;
    placed: Surface | null;
    /** Why the placement has not settled, at the last frame read. */
    waiting: string;
    read: () => Surface;
    onMark: (context: unknown) => void;
    settle: () => void;
  };
}

/**
 * Before a page's first navigation, configures its RUM as production does: without RUM the app
 * times no press and makes no completed-result mark (`rumMark`, `web/src/lib/rum.ts`). The app
 * reads the configuration from the page before its module runs, and the document turns
 * `interactive` before deferred module scripts run. The page's batches are answered here, since
 * the server under test has no RUM intake.
 */
export async function enableOpenMarks(page: Page): Promise<void> {
  await page.route(
    (url) => url.pathname === "/api/v2/rum/forward",
    (route) => route.fulfill({ status: 202 })
  );
  await page.addInitScript(
    (config) => {
      document.addEventListener("readystatechange", () => {
        if (
          document.readyState !== "interactive" ||
          document.getElementById("dispatch-rum-config") !== null
        )
          return;
        const script = document.createElement("script");
        script.id = "dispatch-rum-config";
        script.type = "application/json";
        script.textContent = JSON.stringify(config);
        document.head.append(script);
      });
    },
    {
      applicationId: "inbox-thread-parity",
      clientToken: "inbox-thread-parity",
      env: "inbox-thread-parity",
      proxy: "/api/v2/rum/forward",
      site: "us3.datadoghq.com",
    }
  );
}

/**
 * Before a paired page's first navigation, takes out the RUM configuration its server wrote, at
 * the point `enableOpenMarks` puts one in, so the app loads no RUM SDK. In a two-process run only
 * this tree's Dispatch A writes one (`harness-listeners.ts`), and the SDK works on every read a
 * page makes: a candidate page served by A would carry that work while a base page served by B
 * does not. No row that measures a pair reads a RUM mark.
 */
async function withoutRum(page: Page): Promise<void> {
  await page.addInitScript(() => {
    document.addEventListener("readystatechange", () => {
      if (document.readyState === "interactive")
        document.getElementById("dispatch-rum-config")?.remove();
    });
  });
}

function readRumState(page: Page): Promise<PairRumState> {
  return page.evaluate(() => ({
    config: document.getElementById("dispatch-rum-config") !== null,
    sdk: (window as SnapshotWindow).DD_RUM !== undefined,
  }));
}

/**
 * Watches the result `selector` names. With `stages`, the watch is armed for the press on
 * `stages.row`: `settle` captures the result once its placement settles, and with
 * `stages.marks` the result is captured where the page makes its completed-result mark.
 *
 * The capture at the mark is taken inside the page's own `addAction` call for the mark, in the
 * task that decided the open completed: an observer's callback runs later, by which time the
 * page may have drawn past that stage.
 *
 * Placement settles in the first frame that ends a run of `SETTLED_FRAMES` frames in which the
 * result is drawn whole (visible, every turn with text, no Markdown still parsing), the pane
 * shows no loading state (`aria-busy`) and no early stage before placement
 * (`data-inbox-pane-early`), every read of `/api/` the page started since the watch has
 * answered whole, and the surface did not change.
 *
 * With `stages.pane`, the press may end on an outcome that draws no result, as a failed read's
 * can: the pane settles once the row is selected, the page has read since the watch, no document
 * stands in it whose editor has not drawn it (its room's first sync comes over a socket, which no
 * read of `/api/` counts, and the document's own marks draw before it), and it draws the result,
 * a fall-back, a document or a body of its own words (a read's refusal), and the surface also
 * holds the fall-back's own words, whether a document is drawn, and the words of a body drawn in
 * place of all three.
 */
async function watchThreadSurface(
  page: Page,
  seed: ParityAliases,
  selector: string,
  stages?: { row: string; marks: boolean; document: "thread" | "decision" | null; pane?: true }
): Promise<void> {
  await page.evaluate(
    ({ aliases, mark, selector, settledFrames, stages }) => {
      const host = window as SnapshotWindow;
      const normalize = (value: string): string => {
        let text = value.replace(/\s+/g, " ").trim();
        for (const [id, alias] of Object.entries(aliases)) text = text.replaceAll(id, alias);
        return text;
      };
      const textOf = (element: Element): string => {
        const copy = element.cloneNode(true) as Element;
        for (const time of copy.querySelectorAll("time")) time.remove();
        return normalize(copy.textContent ?? "");
      };
      // What the reader sees of `root`: its text that is drawn, outside `skip` and times. A
      // decision's question is the editor's text in its block at the base and the pane's own text
      // before placement, and the block's source list is drawn only where the block reads as
      // malformed, so only drawn text compares.
      const shownText = (root: Element, skip: string): string => {
        const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
        let text = "";
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const parent = node.parentElement;
          if (parent === null || parent.closest(`time, ${skip}`) !== null) continue;
          if (parent.checkVisibility({ visibilityProperty: true })) text += node.textContent ?? "";
        }
        return normalize(text);
      };
      const read = (): Surface => {
        const pane = document.querySelector('[data-testid="inbox-pane"]');
        if (pane === null) throw new Error("the Inbox pane is absent");
        const bodies = [...pane.querySelectorAll(selector)];
        const owns = (node: Element) => bodies.some((body) => body === node || body.contains(node));
        const turns = [...pane.querySelectorAll("[data-inbox-thread-turn], [data-reply]")]
          .filter(owns)
          .map((node, index) => {
            const id = node.getAttribute("data-inbox-thread-turn");
            return {
              id: id === null ? `ask-reply/${index}` : (aliases[id] ?? id),
              text: textOf(node),
              unread: node.hasAttribute("data-inbox-thread-unread"),
            };
          });
        const question = bodies.find((body) =>
          body.matches("[data-ask-card], [data-ask-record], [data-inbox-approval-question]")
        );
        if (question !== undefined) {
          const root = question.cloneNode(true) as Element;
          for (const replies of root.querySelectorAll("[data-ask-thread]")) replies.remove();
          turns.unshift({ id: "question", text: textOf(root), unread: false });
        }
        // A decision's header, malformed reason, question and footer, as its block or its early
        // form draws them.
        const decision = bodies.find((body) =>
          body.matches("[data-inbox-decision], [data-dispatch-ask-block]")
        );
        if (decision !== undefined)
          turns.unshift({
            id: "block",
            text: shownText(decision, "[data-ask-thread]"),
            unread: false,
          });
        if (stages?.pane === true) {
          const fallback = pane.querySelector("[data-inbox-pane-fallback]");
          const drawn = pane.querySelector('[data-document-drawn="true"]');
          const shown = bodies.some((body) => body.checkVisibility({ visibilityProperty: true }));
          turns.push(
            {
              id: "pane:fallback",
              text:
                fallback === null
                  ? "none"
                  : shownText(fallback, "[data-inbox-thread-turn], [data-reply]") || "empty",
              unread: false,
            },
            {
              id: "pane:document",
              text: drawn === null ? "none" : "drawn",
              unread: false,
            },
            {
              id: "pane:message",
              text:
                shown || fallback !== null || drawn !== null
                  ? "none"
                  : [...pane.querySelectorAll("[data-inbox-pane-body]")]
                      .map((body) => shownText(body, "[data-inbox-thread-turn], [data-reply]"))
                      .join(" ")
                      .trim() || "empty",
              unread: false,
            }
          );
        }
        // A control outside the result counts only in a header of the pane's own, its head, or
        // in the header of the block or item that holds the result: the open's result is the
        // selected item, so another block's or item's header in the drawn document is not.
        const items =
          '[data-dispatch-ask-block], [data-inbox-decision], [data-inbox-thread], [data-ask-card], [data-ask-record], [data-inbox-approval-question], [data-testid^="thread-"]';
        const counted = (node: Element): boolean => {
          if (owns(node)) return true;
          const holder = node.closest("header")?.closest(items);
          if (holder === undefined) return false;
          return holder === null || owns(holder) || bodies.some((body) => holder.contains(body));
        };
        // A decision's answer and reply boxes are part of its footer's census; a box anywhere
        // else is a composer the buttons beside it already name.
        const controls = [
          ...pane.querySelectorAll(
            "button, [role=button], input[type=radio], input[type=checkbox], textarea"
          ),
        ].filter((node) => {
          if (!counted(node)) return false;
          if (
            node instanceof HTMLTextAreaElement &&
            node.closest("[data-inbox-decision], [data-dispatch-ask-block]") === null
          )
            return false;
          return node.checkVisibility({ visibilityProperty: true });
        });
        const name = (node: Element) =>
          node instanceof HTMLTextAreaElement
            ? normalize(
                `textbox ${node.getAttribute("aria-label") ?? node.labels?.[0]?.textContent ?? ""}`
              )
            : normalize(
                node.getAttribute("aria-label") ??
                  node.textContent ??
                  node.getAttribute("value") ??
                  ""
              );
        return {
          turns,
          actions: controls
            .filter((node) => !/^Show (\d+ earlier replies|fewer replies)$/.test(name(node)))
            .map((node) => ({
              name: name(node),
              disabled: node.matches(":disabled, [aria-disabled=true]"),
            })),
          folds: controls
            .filter((node) => /^Show (\d+ earlier replies|fewer replies)$/.test(name(node)))
            .map((node) => ({
              name: name(node),
              expanded: node.getAttribute("aria-expanded") === "true",
            })),
          quotes: [...pane.querySelectorAll("[data-inbox-thread-quote]")].map(textOf),
        };
      };
      const state: NonNullable<SnapshotWindow["__threadParity"]> = {
        armedReads: 0,
        captured: null,
        mark: null,
        placed: null,
        read,
        row: stages?.row ?? null,
        selector,
        waiting: "the placement is not watched",
        onMark: (context) => {
          const diag = window as unknown as { __diagMarks?: object[]; __inboxOpenTrace?: object[] };
          diag.__diagMarks ??= [];
          const pane = document.querySelector('[data-testid="inbox-pane"]');
          diag.__diagMarks.push({
            at: performance.now(),
            bodies: [...(pane?.querySelectorAll("[data-inbox-open-body]") ?? [])].map((body) => ({
              children: body.childElementCount,
              pending: body.hasAttribute("data-markdown-pending"),
              tagged: body.querySelectorAll("[elementtiming]").length,
              text: (body.textContent ?? "").length,
            })),
            context,
            later: pane?.querySelectorAll("[data-inbox-open-later]").length ?? null,
            pendingAnywhere: pane?.querySelectorAll("[data-markdown-pending]").length ?? null,
            row: state.row,
            selected: document.querySelector('[data-inbox-selected="true"]')?.getAttribute("data-inbox-row") ?? null,
            taken: state.mark !== null,
            trace: [...(diag.__inboxOpenTrace ?? [])],
            turns: [...(pane?.querySelectorAll("[data-inbox-thread-turn]") ?? [])].map((turn) => {
              const copy = turn.cloneNode(true) as Element;
              const walker = document.createTreeWalker(copy, NodeFilter.SHOW_TEXT);
              for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
                node.textContent = (node.textContent ?? "").slice(0, 12);
              }
              return copy.outerHTML.replace(/ class="[^"]*"/g, "").slice(0, 2500);
            }),
          });
          if (state.mark !== null) return;
          const selected = document.querySelector('[data-inbox-selected="true"]');
          // Another row's open can still complete after this watch is armed.
          if (selected?.getAttribute("data-inbox-row") !== state.row) return;
          const measured =
            context !== null &&
            typeof context === "object" &&
            "duration_ms" in context &&
            typeof context.duration_ms === "number";
          if (!measured) {
            state.mark = { refused: "the open's mark reports it over the press's bound" };
            return;
          }
          // The capture runs inside the page's own call, which a throw would break.
          try {
            state.mark = { surface: read() };
          } catch (error) {
            state.mark = { refused: `the result could not be read at the mark: ${error}` };
          }
        },
        settle: () => {
          const reads = host.__parityReads;
          if (reads === undefined) throw new Error("the page's reads are not watched");
          state.placed = null;
          let held = 0;
          let last = "";
          const frame = () => {
            if (host.__threadParity !== state || state.placed !== null) return;
            const pane = document.querySelector('[data-testid="inbox-pane"]');
            const results = pane === null ? [] : [...pane.querySelectorAll(selector)];
            const shown = results.some((result) =>
              result.checkVisibility({ visibilityProperty: true })
            );
            const outcome =
              stages?.pane === true
                ? (pane?.querySelector(
                    '[data-inbox-pane-fallback], [data-document-drawn="true"]'
                  ) ??
                  [...(pane?.querySelectorAll("[data-inbox-pane-body]") ?? [])].find(
                    (body) =>
                      body.checkVisibility({ visibilityProperty: true }) &&
                      (body.textContent ?? "").trim() !== ""
                  ))
                : null;
            let surface: Surface | undefined;
            if (pane === null) state.waiting = "the Inbox pane is absent";
            else if (
              stages?.pane === true &&
              document
                .querySelector('[data-inbox-selected="true"]')
                ?.getAttribute("data-inbox-row") !== state.row
            )
              state.waiting = "the pressed row is not selected";
            else if (stages?.pane === true && reads.started <= state.armedReads)
              state.waiting = "the page has read nothing since the press";
            else if (!shown && (outcome === null || outcome === undefined))
              state.waiting =
                stages?.pane === true
                  ? "the pane draws no result, fall-back, document or words of its own"
                  : "the selected result is not drawn";
            else if (
              stages?.pane === true &&
              pane.querySelector(
                "article.dispatch-doc:not([data-document-drawn]):not([hidden])"
              ) !== null
            )
              state.waiting = "the pane's document stands undrawn, its editor not yet built";
            else if (
              (stages?.pane === true ? [pane] : results).some((result) =>
                result.querySelector("[data-markdown-pending]")
              )
            )
              state.waiting = "the result's Markdown is still parsing";
            else if (pane.querySelector('[aria-busy="true"]') !== null)
              state.waiting = "the pane shows a loading state";
            else if (pane.querySelector("[data-inbox-pane-early]") !== null)
              state.waiting = "the result stands in its early stage, before placement";
            else if (
              stages?.document !== null &&
              stages?.document !== undefined &&
              !results.some((result) => {
                const drawn = result.closest('[data-document-drawn="true"]');
                const slot = result.closest(
                  stages.document === "thread" ? "[data-dispatch-thread-slot]" : "[data-block-id]"
                );
                return drawn !== null && slot !== null && drawn.contains(slot);
              })
            )
              state.waiting =
                "the drawn document has not placed the selected result under its block";
            else if (reads.out > 0) state.waiting = `${reads.out} reads have not answered`;
            else {
              surface = read();
              if (
                (stages?.pane !== true && surface.turns.length === 0) ||
                surface.turns.some((turn) => turn.text === "")
              ) {
                state.waiting = "a turn of the result has no text";
                surface = undefined;
              }
            }
            if (surface === undefined) {
              held = 0;
              last = "";
            } else {
              const scroller = pane?.querySelector("[data-inbox-pane-scroller]");
              const json = JSON.stringify({
                surface,
                scroll: scroller?.scrollTop,
                height: scroller?.scrollHeight,
                result: results.map((result) => {
                  const rect = result.getBoundingClientRect();
                  return [rect.top, rect.height];
                }),
              });
              held = json === last ? held + 1 : 1;
              last = json;
              state.waiting = `the result has held for ${held} of ${settledFrames} frames`;
              if (held >= settledFrames) {
                state.placed = surface;
                return;
              }
            }
            requestAnimationFrame(frame);
          };
          requestAnimationFrame(frame);
        },
      };
      host.__threadParity = state;
      if (stages !== undefined && host.__parityReads === undefined) {
        const reads = { out: 0, started: 0 };
        host.__parityReads = reads;
        const fetch = window.fetch.bind(window);
        window.fetch = Object.assign((input: RequestInfo | URL, init?: RequestInit) => {
          const answer = fetch(input, init);
          const method = init?.method ?? (input instanceof Request ? input.method : "GET");
          const url = new URL(input instanceof Request ? input.url : String(input), location.href);
          if (
            method.toUpperCase() !== "GET" ||
            url.origin !== location.origin ||
            !url.pathname.startsWith("/api/")
          )
            return answer;
          reads.out += 1;
          reads.started += 1;
          let open = true;
          const done = () => {
            if (!open) return;
            open = false;
            reads.out -= 1;
          };
          // A read answers whole when its body has arrived, which the page's own reader of the
          // body waits for too; the copy is read before the page can read the original.
          answer.then((response) => response.clone().arrayBuffer().then(done, done), done);
          return answer;
        }, window.fetch);
      }
      state.armedReads = host.__parityReads?.started ?? 0;
      if (stages?.marks === true && host.__parityMarks === undefined) {
        const rum = host.DD_RUM;
        if (rum === undefined) throw new Error("the page's RUM has not loaded");
        host.__parityMarks = true;
        const addAction = rum.addAction.bind(rum);
        rum.addAction = (name, context) => {
          if (name === mark) host.__threadParity?.onMark(context);
          addAction(name, context);
        };
      }
      const scan = () => {
        if (host.__threadParity !== state || state.captured !== null) {
          observer.disconnect();
          return;
        }
        const pane = document.querySelector('[data-testid="inbox-pane"]');
        const result = pane?.querySelector(selector);
        if (
          result === null ||
          result === undefined ||
          !result.checkVisibility({ visibilityProperty: true }) ||
          result.querySelector("[data-markdown-pending]") !== null
        )
          return;
        const surface = read();
        if (surface.turns.length > 0 && surface.turns.every((turn) => turn.text.length > 0))
          state.captured = surface;
      };
      const observer = new MutationObserver(() => requestAnimationFrame(scan));
      observer.observe(document, {
        subtree: true,
        attributes: true,
        childList: true,
        characterData: true,
      });
      requestAnimationFrame(scan);
    },
    {
      aliases: seed.aliases,
      mark: TIMING_MARK.inboxOpen,
      selector,
      settledFrames: SETTLED_FRAMES,
      stages,
    }
  );
}

export function threadSelector(thread: ParityThread, id = thread.id): string {
  return thread.storage === "ask"
    ? `[data-inbox-thread="${id}"], [data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-approval-question="${id}"], [data-testid="thread-${id}"]`
    : `[data-inbox-thread="${id}"]`;
}

async function firstThreadSurface(page: Page): Promise<Surface> {
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (window as SnapshotWindow).__threadParity?.captured !== null &&
          (window as SnapshotWindow).__threadParity?.captured !== undefined
      )
    )
    .toBe(true);
  return page.evaluate(() => {
    const value = (window as SnapshotWindow).__threadParity?.captured;
    if (value === undefined || value === null) throw new Error("no completed thread surface");
    return value;
  });
}

/** The result a parity capture reads: the thread's (`threadSelector`), and for a decision opened
 *  from its own row, the boundary each build draws it in: its block in the document
 *  (`data-dispatch-ask-block`, which the base's node view stamps before the block is put in) and
 *  the candidate's own early form (`data-inbox-decision`), as `pressBlockClause` reads it. */
export function parityResultSelector(thread: ParityThread, id = thread.id): string {
  return thread.block === undefined || id !== thread.id
    ? threadSelector(thread, id)
    : `${threadSelector(thread, id)}, [data-inbox-decision="${id}"], [data-dispatch-ask-block="${thread.block}"]`;
}

/** A press on the row already selected opens nothing, so once the automatic selection has
 *  landed, any other settled listed row takes the selection off `row`. */
async function leaveRow(page: Page, row: string): Promise<void> {
  await expect(selectedRow(page)).toHaveCount(1);
  const selection = await settledState(`the selection before an open of ${row}`, [
    ["on the row", selectedRow(page).and(inboxList(page).locator(`[data-inbox-row="${row}"]`))],
    ["on another row", selectedRow(page)],
  ]);
  if (selection === "on another row") return;
  // Any other listed row takes the selection off `row`, and this selector matches only rows that carry the attribute read.
  const other = await inboxList(page)
    .locator(`[data-inbox-row]:not([data-inbox-row="${row}"])`)
    .first()
    .getAttribute("data-inbox-row");
  if (other === null) throw new Error("the Inbox lists no other row to leave the selection on");
  await selectRow(page, other);
}

/** What a row does in a candidate's open between its press and its placement: before the
 *  completed-result mark, with the press made, and once the mark has been captured. */
export interface StageHooks {
  beforeMark?: () => Promise<void>;
  afterMark?: () => Promise<void>;
}

/**
 * Opens `thread` by a press on its row (`target.row`, a legacy row naming the reply `target.id`
 * where given) and captures its result: at the completed-result mark in a candidate, and after
 * placement settles in both builds. A press on the row already selected opens nothing, so another
 * row is selected first. A candidate that misses either state answers with its failure.
 */
export async function openThreadStages(
  page: Page,
  seed: ParityAliases,
  thread: ParityThread,
  target: { row: string; id: string } = { row: thread.row, id: thread.id },
  hooks: StageHooks = {}
): Promise<OpenStages> {
  const marks = PARITY_BUILD === "candidate";
  if (marks)
    await page.waitForFunction(
      () => (window as SnapshotWindow).DD_RUM?.getInitConfiguration() !== undefined
    );
  await leaveRow(page, target.row);
  await watchThreadSurface(page, seed, parityResultSelector(thread, target.id), {
    row: target.row,
    marks,
    document:
      target.id !== thread.id
        ? null
        : thread.block !== undefined
          ? "decision"
          : thread.kind === "document-comment" || thread.kind === "spec-comment"
            ? "thread"
            : null,
  });
  await selectRow(page, target.row);
  if (!marks) return { placed: await placedThreadSurface(page) };
  await hooks.beforeMark?.();
  // The page itself waits up to MARK_WAIT_MS for the mark, so this is that wait's outcome.
  const mark = await page.evaluate((limit) => {
    const state = (window as SnapshotWindow).__threadParity;
    if (state === undefined) throw new Error("thread observer not installed");
    const { promise, resolve } = Promise.withResolvers<NonNullable<typeof state>["mark"]>();
    const end = performance.now() + limit;
    const check = () => {
      if (state.mark !== null || performance.now() >= end) resolve(state.mark);
      else setTimeout(check, 50);
    };
    check();
    return promise;
  }, MARK_WAIT_MS);
  await hooks.afterMark?.();
  await page.waitForTimeout(400);
  const diagMarks = await page.evaluate(() => {
    const diag = window as unknown as { __diagMarks?: object[]; __inboxOpenTrace?: object[] };
    const taken = { marks: diag.__diagMarks ?? [], trace: diag.__inboxOpenTrace ?? [] };
    diag.__diagMarks = [];
    diag.__inboxOpenTrace = [];
    return taken;
  });
  mkdirSync(diagTest.info().outputDir, { recursive: true });
  appendFileSync(
    diagJoin(diagTest.info().outputDir, "diag-marks.jsonl"),
    `${JSON.stringify({ captured: mark === null ? null : "surface" in mark ? "surface" : mark.refused, kind: thread.kind, row: target.row, ...diagMarks })}\n`
  );
  return {
    mark:
      mark === null
        ? {
            failure: {
              kind: "no-mark",
              detail: `no completed-result mark within ${MARK_WAIT_MS} ms of the press`,
            },
          }
        : "surface" in mark
          ? { surface: mark.surface }
          : { failure: { kind: "no-mark", detail: mark.refused } },
    placed: await placedThreadSurface(page),
  };
}

/**
 * Opens `thread` by a press on its row where a read its open needs fails, or what its row names
 * is missing, and answers what the pane settles on (`watchThreadSurface` with `pane`), by the
 * same rule in both builds: the base's outcome may draw no result at all, and an outcome that
 * stays unresolved never settles, so a candidate's answers with its failure.
 */
export async function openFailureStage(
  page: Page,
  seed: ParityAliases,
  thread: ParityThread
): Promise<StageCapture> {
  await leaveRow(page, thread.row);
  await watchThreadSurface(page, seed, parityResultSelector(thread), {
    row: thread.row,
    marks: false,
    document: null,
    pane: true,
  });
  await selectRow(page, thread.row);
  return placedThreadSurface(page);
}

/** A decision block's readiness read, which only the candidate makes. */
export function isReadinessRead(url: URL): boolean {
  return /^\/api\/v2\/artifacts\/[^/]+\/blocks\/[^/]+\/readiness$/.test(url.pathname);
}

/** Holds each GET `matches` takes until the returned `release`, as a slow server would; `seen`
 *  counts the reads held. */
async function holdReads(
  page: Page,
  matches: (url: URL) => boolean
): Promise<{ release: () => void; seen: () => number }> {
  const gate = Promise.withResolvers<void>();
  let seen = 0;
  await page.route(matches, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    seen += 1;
    await gate.promise;
    return route.fallback();
  });
  return { release: gate.resolve, seen: () => seen };
}

/**
 * Holds, on a candidate's page before its load, a decision's readiness read and its document's
 * read, so its press runs through the three stages one at a time: with readiness held it draws no
 * early form and makes no mark (checked before the mark), with readiness let go and the document
 * held its early form ends the press (captured at the mark, its menu read once the mark is in),
 * and with the document let go it is placed. Answers the hooks and the early form's menu.
 */
export async function holdDecisionStages(
  page: Page,
  thread: ParityThread,
  artifactId: string
): Promise<{ hooks: StageHooks; earlyMenu: () => Json[] }> {
  const readiness = await holdReads(page, isReadinessRead);
  const documentRead = await holdReads(
    page,
    (url) => url.pathname === `/api/v1/artifacts/${artifactId}`
  );
  let menu: Json[] = [];
  return {
    earlyMenu: () => menu,
    hooks: {
      beforeMark: async () => {
        await expect
          .poll(readiness.seen, { message: "the press reads its decision's readiness" })
          .toBeGreaterThan(0);
        await nextFrames(page);
        expect(
          await page.evaluate(
            (id) => ({
              early: document.querySelector(`[data-inbox-decision="${id}"]`) !== null,
              mark: (window as SnapshotWindow).__threadParity?.mark !== null,
            }),
            thread.id
          ),
          "while its readiness is held, a decision draws no early form and makes no mark"
        ).toEqual({ early: false, mark: false });
        readiness.release();
      },
      afterMark: async () => {
        menu = await readDecisionMenu(
          page,
          inboxPane(page).locator(`[data-inbox-decision="${thread.id}"]`)
        );
        documentRead.release();
      },
    },
  };
}

/** The items of the menu the decision `scope` offers, opened and closed again; none where it
 *  offers no menu. */
export async function readDecisionMenu(page: Page, scope: Locator): Promise<Json[]> {
  const trigger = scope.locator("[data-ask-menu-button]");
  if ((await settledValue("whether the decision offers a menu", () => trigger.count())) === 0)
    return [];
  return openedMenuItems(page, trigger.first());
}

/** Before the page's first navigation, raises the schema the page says it can create past the
 *  document's, on the live room's address (both builds) and the readiness read (the candidate's),
 *  so the decision's block reads as read-only on either build. */
export async function raiseDecisionSchema(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const Native = window.WebSocket;
    window.WebSocket = class extends Native {
      constructor(url: string | URL, protocols?: string | string[]) {
        const raised = new URL(String(url), window.location.href);
        if (raised.pathname.startsWith("/ws/doc/")) {
          raised.searchParams.set(
            "schema_creatable",
            String(Number(raised.searchParams.get("schema_version")) + 1)
          );
        }
        super(raised.toString(), protocols);
      }
    };
  });
  await page.route(isReadinessRead, async (route) => {
    const url = new URL(route.request().url());
    url.searchParams.set(
      "schema_creatable",
      String(Number(url.searchParams.get("schema_version")) + 1)
    );
    const response = await route.fetch({ url: url.toString() });
    expect((await response.json()).admission.state).toBe("read_only");
    await route.fulfill({ response });
  });
}

/**
 * The open result once its placement settles (`watchThreadSurface`), the same rule in both
 * builds, read again after each interaction with the result. A candidate whose placement never
 * settles answers with its failure and the last surface the pane drew; a base that never settles
 * has no completed result to hold a candidate to, and fails the row.
 */
export async function placedThreadSurface(page: Page): Promise<StageCapture> {
  // The page itself waits up to PLACEMENT_WAIT_MS for placement, so this is that wait's outcome.
  const settled = await page.evaluate((limit) => {
    const state = (window as SnapshotWindow).__threadParity;
    if (state === undefined) throw new Error("thread observer not installed");
    const { promise, resolve } = Promise.withResolvers<
      { surface: Surface } | { waiting: string; last: Surface | null }
    >();
    state.settle();
    const end = performance.now() + limit;
    const check = () => {
      if (state.placed !== null) resolve({ surface: state.placed });
      else if (performance.now() < end) setTimeout(check, 50);
      else
        resolve({
          waiting: state.waiting,
          last: document.querySelector('[data-testid="inbox-pane"]') === null ? null : state.read(),
        });
    };
    check();
    return promise;
  }, PLACEMENT_WAIT_MS);
  if ("surface" in settled) return { surface: settled.surface };
  if (PARITY_BUILD === "base")
    throw new Error(`the base's result never settled its placement: ${settled.waiting}`);
  const failure = {
    kind: "no-placement" as const,
    detail: `not settled within ${PLACEMENT_WAIT_MS} ms: ${settled.waiting}`,
  };
  return settled.last === null ? { failure } : { failure, surface: settled.last };
}

/**
 * Opens `thread` by a press on its row at the page's width and answers its result once its
 * placement settles (`placedThreadSurface`), with no completed-result mark, so a layout below the
 * column's width, where no row is selected by itself, opens it too. From the column's width the
 * selection is first moved off the row, as `openThreadStages` moves it.
 */
export async function openPlacedThread(
  page: Page,
  seed: ParityAliases,
  thread: ParityThread
): Promise<StageCapture> {
  if (hasReadingPane(page)) await leaveRow(page, thread.row);
  await watchThreadSurface(page, seed, parityResultSelector(thread), {
    row: thread.row,
    marks: false,
    document:
      thread.kind === "document-comment" || thread.kind === "spec-comment" ? "thread" : null,
  });
  await selectRow(page, thread.row);
  return placedThreadSurface(page);
}

/** Measures where an anchored thread's open stands (`AnchoredOpenGeometry`), read in one frame:
 *  the pane's scroller, the comment's mark (the spans the document draws for `markId`), the root
 *  and the first reply drawn unread, each by its rectangle's top and bottom. */
export async function anchoredOpenGeometry(
  page: Page,
  seed: ParitySeed,
  thread: ParityThread,
  markId: string,
  layout: AnchoredOpenGeometry["layout"]
): Promise<AnchoredOpenGeometry> {
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("the page has no viewport to measure in");
  // The open's placement has settled and no action has followed, so one frame is the state measured.
  const measured = await page.evaluate(
    ({ markId, root, selector }) => {
      const edges = (rects: DOMRect[]) =>
        rects.length === 0
          ? null
          : {
              top: Math.round(Math.min(...rects.map((rect) => rect.top)) * 10) / 10,
              bottom: Math.round(Math.max(...rects.map((rect) => rect.bottom)) * 10) / 10,
            };
      const drawn = (element: Element) => {
        const rect = element.getBoundingClientRect();
        return rect.width > 0 && rect.height > 0 ? [rect] : [];
      };
      const pane = document.querySelector('[data-testid="inbox-pane"]');
      const scroller = pane?.querySelector("[data-inbox-pane-scroller]");
      const bodies = [...(pane?.querySelectorAll(selector) ?? [])];
      const turns = [...(pane?.querySelectorAll("[data-inbox-thread-turn]") ?? [])].filter(
        (turn) => bodies.some((body) => body.contains(turn)) && drawn(turn).length > 0
      );
      const rootTurn = turns.find((turn) => turn.getAttribute("data-inbox-thread-turn") === root);
      const unread = turns.find((turn) => turn.hasAttribute("data-inbox-thread-unread"));
      const unreadEdges = unread === undefined ? null : edges(drawn(unread));
      return {
        scroller: scroller === null || scroller === undefined ? null : edges(drawn(scroller)),
        mark: edges(
          [...(pane?.querySelectorAll(`[data-id="${CSS.escape(markId)}"]`) ?? [])].flatMap(drawn)
        ),
        root: rootTurn === undefined ? null : edges(drawn(rootTurn)),
        firstUnread:
          unreadEdges === null || unread === undefined
            ? null
            : { ...unreadEdges, id: unread.getAttribute("data-inbox-thread-turn") ?? "" },
      };
    },
    { markId, root: thread.id, selector: threadSelector(thread) }
  );
  const firstUnread =
    measured.firstUnread === null
      ? null
      : {
          ...measured.firstUnread,
          id: seed.aliases[measured.firstUnread.id] ?? measured.firstUnread.id,
        };
  return { layout, viewport, ...measured, firstUnread };
}

/** Run at the end of a row, so a candidate failure the row recorded also fails the row. */
export function expectNoCandidateFailures(records: StagedParityRecord[]): void {
  expect(
    records.flatMap((record) => (record.failure === undefined ? [] : [record.key])),
    "each open reaches its completed-result mark and settles its placement"
  ).toEqual([]);
}

export async function openParityThread(
  page: Page,
  seed: ParitySeed,
  thread: ParityThread
): Promise<Surface> {
  await watchThreadSurface(page, seed, threadSelector(thread));
  await selectRow(page, thread.row);
  return firstThreadSurface(page);
}

export async function openPairedParityThreads(
  pair: ControlledPaintPair,
  seed: ParitySeed,
  threads: readonly [ParityThread, ParityThread]
): Promise<PairedPressSetup> {
  const targets = await Promise.all(
    pair.pages.map(async (page, side) => {
      const thread = threads[side];
      await watchThreadSurface(page, seed, threadSelector(thread));
      await expect(inboxPane(page)).toBeVisible();
      await expect(selectedRow(page)).toHaveCount(1);
      // The automatic selection has landed; a press on it would open nothing, so it must differ.
      const selectedBefore = await selectedRow(page).getAttribute("data-inbox-row");
      if (selectedBefore === null || selectedBefore === thread.row)
        throw new Error("the paired press must open a different row from the automatic selection");
      const target = inboxRow(page, thread.row).locator("time").first();
      await target.click({ trial: true });
      // The trial click waited for the row to be stable and actionable, so its box holds.
      const rect = await target.boundingBox();
      if (rect === null) throw new Error("the prepared row has no pointer target");
      const x = rect.x + rect.width / 2;
      const y = rect.y + rect.height / 2;
      await page.mouse.move(x, y);
      // The setup is refused, not retried, when the stable row is not what the pointer would press.
      const hit = await page.evaluate(
        ({ x, y }) =>
          document
            .elementFromPoint(x, y)
            ?.closest("[data-inbox-row]")
            ?.getAttribute("data-inbox-row"),
        { x, y }
      );
      if (hit !== thread.row) throw new Error("the prepared pointer does not hit its row");
      return { row: thread.row, selectedBefore, x, y, readyAt: Date.now() };
    })
  );
  const preparedAt = Date.now();
  pair.stages.observe("paired-press/prepared", { preparedAt, targets, reads: pair.readActivity() });
  const dispatchedAt = Date.now();
  await Promise.all(pair.seated(pair.pages).map((page) => page.mouse.down()));
  await Promise.all(pair.seated(pair.pages).map((page) => page.mouse.up()));
  const setup = { preparedAt, dispatchedAt, finishedAt: Date.now(), targets };
  pair.pressSetup = setup;
  pair.stages.observe("paired-press/dispatched", setup);
  await Promise.all(
    pair.pages.map(async (page, side) => {
      await expect(inboxRow(page, threads[side].row)).toHaveAttribute(
        "data-inbox-selected",
        "true"
      );
      await firstThreadSurface(page);
    })
  );
  return setup;
}

export function waitForRegistryTitle(
  page: Page,
  session: string,
  title: string
): Promise<Response> {
  return page.waitForResponse(
    async (response) =>
      response.request().method() === "GET" &&
      response.ok() &&
      isThreadRegistryRead(new URL(response.url()), session) &&
      threadRegistryHasTitle(await response.json(), session, title)
  );
}

/** Opens the earlier-replies fold of the thread drawn as `id`, never that of another thread drawn
 *  in the same pane (a decisions document draws several), and answers what its reply list held. */
export async function expandThread(
  page: Page,
  thread: ParityThread,
  id = thread.id
): Promise<"opened" | "already-open" | "no-fold"> {
  const replies = inboxPane(page).locator(
    thread.storage === "ask"
      ? `[data-inbox-thread="${id}"], [data-testid="thread-${id}"]`
      : `[data-inbox-thread="${id}"]`
  );
  const fold = replies.getByRole("button", { name: /^Show \d+ earlier repl/ });
  const expanded = replies.getByRole("button", { name: "Show fewer replies", exact: true }).first();
  const state = await settledState(`${thread.kind}'s own reply fold`, [
    ["folded", fold],
    ["already-open", expanded],
    ["no-fold", replies.filter({ hasNot: page.locator("button[aria-controls]") }).first()],
  ]);
  if (state !== "folded") return state;
  await fold.click();
  await expect(expanded).toBeVisible();
  return "opened";
}

/** Opens the selected conversation's fold, and answers for a pane that draws no conversation. */
async function expandConversation(page: Page): Promise<void> {
  const pane = inboxPane(page);
  const fold = pane.getByRole("button", { name: /^Show \d+ earlier repl/ });
  const state = await settledState("the selected conversation's fold", [
    ["folded", fold],
    ["expanded", pane.getByRole("button", { name: "Show fewer replies", exact: true })],
    ["no-fold", pane.locator("[data-inbox-thread]:not(:has(button[aria-controls]))").first()],
    ["absent", page.locator("main:not(:has([data-inbox-thread]))")],
  ]);
  if (state === "folded") await fold.click();
}

export async function writeParity(
  info: TestInfo,
  records: ParityRecord[],
  updates: ParitySnapshot["updates"] = []
): Promise<void> {
  const snapshot: ParitySnapshot = {
    schema: 1,
    fixture: "inbox-thread-parity-1",
    records,
    updates,
  };
  const path = info.outputPath("parity.json");
  await writeFile(path, `${JSON.stringify(snapshot, null, 2)}\n`);
  await info.attach("Inbox thread parity", { path, contentType: "application/json" });
}

/** Writes `value` under the test's output directory and attaches that file: the run's artifacts
 *  keep a file attachment, and the run's reporter writes no JSON body attachment anywhere. */
export async function attachJson(info: TestInfo, name: string, value: unknown): Promise<void> {
  const path = info.outputPath(`${name}.json`);
  await writeFile(path, `${JSON.stringify(value, null, 2)}\n`);
  await info.attach(name, { path, contentType: "application/json" });
}

/** Records on `page`, until the returned read, each pane mutation that adds, removes or sets an
 *  element carrying `elementtiming`, and the `elementtiming` elements inside `scope` (the changed
 *  turn or thread) at the read: whether the Inbox-open paint renewal ran on an update long after
 *  the open completed. Neither build's verdict reads it. */
export async function installElementTimingCensus(
  page: Page,
  scope: string
): Promise<() => Promise<Json>> {
  await page.evaluate((scope) => {
    const pane = document.querySelector('[data-testid="inbox-pane"]');
    if (pane === null) throw new Error("the element-timing census found no Inbox pane");
    const timed = (node: Node) =>
      node instanceof Element
        ? Number(node.hasAttribute("elementtiming")) +
          node.querySelectorAll("[elementtiming]").length
        : 0;
    const records: Json[] = [];
    const observer = new MutationObserver((mutations) => {
      const at = performance.timeOrigin + performance.now();
      for (const mutation of mutations) {
        const added = [...mutation.addedNodes].reduce((sum, node) => sum + timed(node), 0);
        const removed = [...mutation.removedNodes].reduce((sum, node) => sum + timed(node), 0);
        if (mutation.type === "childList" && added === 0 && removed === 0) continue;
        const target =
          mutation.target instanceof Element ? mutation.target : mutation.target.parentElement;
        records.push({
          at,
          type: mutation.type,
          added,
          removed,
          value:
            mutation.type === "attributes" && mutation.target instanceof Element
              ? mutation.target.getAttribute("elementtiming")
              : null,
          inScope: target?.closest(scope) != null,
        });
      }
    });
    observer.observe(pane, {
      subtree: true,
      childList: true,
      attributes: true,
      attributeFilter: ["elementtiming"],
    });
    Reflect.set(window, "__elementTimingCensus", () => {
      observer.disconnect();
      const drawn = [...pane.querySelectorAll(scope)];
      return {
        records,
        scope: {
          drawn: drawn.length,
          timed: drawn
            .flatMap((element) => [element, ...element.querySelectorAll("[elementtiming]")])
            .filter((element) => element.hasAttribute("elementtiming"))
            .map((element) => ({
              tag: element.tagName.toLowerCase(),
              value: element.getAttribute("elementtiming"),
            })),
        },
      };
    });
  }, scope);
  return () => page.evaluate(() => (Reflect.get(window, "__elementTimingCensus") as () => Json)());
}

/** The context the app gave an Inbox open's completed-result mark, as `watchOpenMarks` read it. */
export type OpenMarkContext = { [key: string]: Json };

/** Records the context of each Inbox open's completed-result mark (`TIMING_MARK.inboxOpen`)
 *  `page` makes from now on while `row` is selected, read inside the page's own `addAction` call
 *  as `watchThreadSurface` reads its capture. A change of the selected row starts the record
 *  over, so an open of `row` pressed before the watch, whose mark can land after it, is left out
 *  once `row` is selected again. Answers the read of the contexts recorded so far. */
export async function watchOpenMarks(
  page: Page,
  row: string
): Promise<() => Promise<OpenMarkContext[]>> {
  await page.waitForFunction(
    () => (window as SnapshotWindow).DD_RUM?.getInitConfiguration() !== undefined
  );
  await page.evaluate(
    ({ mark, row }) => {
      const rum = (window as SnapshotWindow).DD_RUM;
      if (rum === undefined) throw new Error("the page's RUM has not loaded");
      const selectedRow = () =>
        document.querySelector('[data-inbox-selected="true"]')?.getAttribute("data-inbox-row");
      const marks: OpenMarkContext[] = [];
      let selected = selectedRow();
      new MutationObserver(() => {
        if (selectedRow() === selected) return;
        selected = selectedRow();
        marks.length = 0;
      }).observe(document, {
        subtree: true,
        attributes: true,
        attributeFilter: ["data-inbox-selected"],
      });
      const addAction = rum.addAction.bind(rum);
      rum.addAction = (name, context) => {
        if (name === mark && selectedRow() === row)
          marks.push(JSON.parse(JSON.stringify(context ?? {})));
        addAction(name, context);
      };
      Reflect.set(window, "__openMarks", marks);
    },
    { mark: TIMING_MARK.inboxOpen, row }
  );
  return () => page.evaluate(() => Reflect.get(window, "__openMarks") as OpenMarkContext[]);
}

export async function showReplyBox(page: Page): Promise<Locator> {
  const pane = inboxPane(page);
  const box = pane.getByRole("textbox", { name: /^(Reply|Comment)$/ }).first();
  const write = pane.getByRole("button", { name: /^(Write a reply|Reply)$/ }).first();
  const state = await settledState("the thread's reply composer", [
    ["box", box],
    ["closed", write],
  ]);
  if (state === "closed") await write.click();
  await expect(box).toBeVisible();
  return box;
}

export async function readAskMenu(page: Page): Promise<Json[]> {
  const pane = inboxPane(page);
  const trigger = pane.locator("[data-ask-menu-button]").first();
  const state = await settledState("the selected question's action menu", [
    ["offered", trigger],
    ["settled", pane.locator("[data-ask-record], [data-inbox-approval-question]").first()],
  ]);
  if (state === "settled") return [];
  return openedMenuItems(page, trigger);
}

/** The items of the ask menu `trigger` opens, opened and closed again. */
async function openedMenuItems(page: Page, trigger: Locator): Promise<Json[]> {
  await trigger.click();
  const menu = page.locator("[data-ask-menu]");
  await expect(menu).toBeVisible();
  const items = await menu.locator("[data-ask-menu-item]").evaluateAll((nodes) =>
    nodes.map((node) => ({
      action: node.getAttribute("data-ask-menu-item"),
      name: node.textContent?.replace(/\s+/g, " ").trim() ?? "",
      disabled: node.matches(":disabled, [aria-disabled=true]"),
    }))
  );
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  return items;
}

export function normalizedJson(value: unknown, aliases: Record<string, string>): Json {
  const text = JSON.stringify(value);
  let normalized = text;
  for (const [id, alias] of Object.entries(aliases)) normalized = normalized.replaceAll(id, alias);
  return JSON.parse(normalized) as Json;
}

export function watchReplyView(
  page: Page,
  id: string,
  aliases: Record<string, string>
): { seen: boolean; block: Json; pending: Promise<void>[] } {
  const state = { seen: false, block: null as Json, pending: [] as Promise<void>[] };
  page.on("response", (response) => {
    if (
      response.request().method() !== "GET" ||
      response.status() !== 200 ||
      !/\/api\/v1\/(comments\/|issues\/[^/]+\/comments|artifacts\/[^/]+\/comments)/.test(
        new URL(response.url()).pathname
      )
    )
      return;
    state.pending.push(
      response.json().then((value: unknown) => {
        for (const reply of replyBlocks(value)) {
          if (reply.id !== id) continue;
          state.seen = true;
          state.block = normalizedJson(reply.block, aliases);
        }
      })
    );
  });
  return state;
}

export async function watchUpdate(page: Page, text: string, present = true): Promise<void> {
  await page.evaluate(
    ({ text, present }) => {
      const host = window as Window & { __parityUpdate?: { at: number | null } };
      const state = { at: null as number | null };
      host.__parityUpdate = state;
      const observer = new MutationObserver(() => {
        const found = [
          ...document.querySelectorAll(
            "#inbox-pane [data-inbox-thread-turn], #inbox-pane [data-reply]"
          ),
        ].some((node) => node.textContent?.includes(text));
        if (found !== present) return;
        requestAnimationFrame(() => {
          state.at = Date.now();
          observer.disconnect();
        });
      });
      observer.observe(document, { childList: true, subtree: true, characterData: true });
    },
    { text, present }
  );
}

export async function updateDelay(page: Page, answeredAt: number): Promise<number> {
  await page.waitForFunction(
    () => (window as Window & { __parityUpdate?: { at: number | null } }).__parityUpdate?.at != null
  );
  // The observer stops after storing this timestamp, so the awaited value cannot change.
  const drawnAt = await page.evaluate(
    () => (window as Window & { __parityUpdate?: { at: number | null } }).__parityUpdate?.at
  );
  if (drawnAt === null || drawnAt === undefined) throw new Error("the live change never appeared");
  return Math.max(0, drawnAt - answeredAt);
}

interface OwnSendWindow extends Window {
  __fetchLog?: { method: string; path: string; calledAt: number; answeredAt: number | null }[];
  __bodyShownAt?: number | null;
}

/** Before the page's first navigation, logs each of its fetches: its method, path with query,
 *  when the app called it and when its answer came, on the page's clock. */
export async function logFetches(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const host = window as OwnSendWindow;
    const log: NonNullable<OwnSendWindow["__fetchLog"]> = [];
    host.__fetchLog = log;
    const fetch = window.fetch.bind(window);
    window.fetch = Object.assign((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(input instanceof Request ? input.url : String(input), location.href);
      const entry = {
        method: (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase(),
        path: `${url.pathname}${url.search}`,
        calledAt: performance.now(),
        answeredAt: null as number | null,
      };
      log.push(entry);
      const answer = fetch(input, init);
      const answered = () => {
        entry.answeredAt = performance.now();
      };
      answer.then(answered, answered);
      return answer;
    }, window.fetch);
  });
}

/** From now, notes on the page's clock when a turn of the pane first shows `text`. */
export async function watchBodyShown(page: Page, text: string): Promise<void> {
  await page.evaluate((text) => {
    const host = window as OwnSendWindow;
    host.__bodyShownAt = null;
    const shown = () =>
      [
        ...document.querySelectorAll(
          "#inbox-pane [data-inbox-thread-turn], #inbox-pane [data-reply]"
        ),
      ].some((node) => node.textContent?.includes(text));
    const observer = new MutationObserver(() => {
      if (!shown()) return;
      host.__bodyShownAt = performance.now();
      observer.disconnect();
    });
    observer.observe(document, { childList: true, subtree: true, characterData: true });
  }, text);
}

/** The page's own send of a reply (`POST` of `/comments` or `/messages`), the reads it made after
 *  that send was called, and when the sent body first showed (`watchBodyShown`). */
export async function ownSendReads(page: Page): Promise<{
  send: { path: string; calledAt: number; answeredAt: number | null } | null;
  reads: { path: string; calledAt: number }[];
  shownAt: number | null;
}> {
  return page.evaluate(() => {
    const host = window as OwnSendWindow;
    const log = host.__fetchLog ?? [];
    const send =
      log
        .filter((entry) => entry.method === "POST" && /\/(comments|messages)$/.test(entry.path))
        .at(-1) ?? null;
    return {
      send,
      reads:
        send === null
          ? []
          : log
              .filter((entry) => entry.method === "GET" && entry.calledAt >= send.calledAt)
              .map(({ calledAt, path }) => ({ calledAt, path })),
      shownAt: host.__bodyShownAt ?? null,
    };
  });
}

/** One entry of the page's query cache: its key, its data and when that data was written, on
 *  the wall clock. */
export interface CacheEntry {
  key: Json[];
  data: Json;
  updatedAt: number;
}

interface QueryCacheWindow extends Window {
  __queryCache?: () => CacheEntry[];
}

/** Before the page's first navigation, installs a React DevTools hook
 *  (`__REACT_DEVTOOLS_GLOBAL_HOOK__`, which production React calls at each commit, as the reply
 *  pairs' commit census does) that keeps the page's last committed root, from which the query
 *  client its provider holds (`client`) is read. It only reads: it writes no query and the app
 *  carries no hook of its own for it. */
export async function installQueryCacheReader(page: Page): Promise<void> {
  await page.addInitScript(() => {
    interface Fiber {
      child: Fiber | null;
      sibling: Fiber | null;
      memoizedProps: unknown;
    }
    interface Client {
      getQueryCache: () => {
        getAll: () => {
          queryKey: unknown[];
          state: { data: unknown; dataUpdatedAt: number };
        }[];
      };
    }
    let root: { current: Fiber } | undefined;
    const renderers = new Map<number, unknown>();
    Object.defineProperty(window, "__REACT_DEVTOOLS_GLOBAL_HOOK__", {
      configurable: true,
      value: {
        supportsFiber: true,
        isDisabled: false,
        renderers,
        inject: (internals: unknown) => {
          renderers.set(renderers.size + 1, internals);
          return renderers.size;
        },
        onCommitFiberRoot: (_renderer: number, committed: { current: Fiber }) => {
          root = committed;
        },
        onCommitFiberUnmount: () => undefined,
        onPostCommitFiberRoot: () => undefined,
        setStrictMode: () => undefined,
        checkDCE: () => undefined,
      },
    });
    const clientIn = (top: Fiber | undefined): Client | undefined => {
      const stack = top === undefined ? [] : [top];
      for (let fiber = stack.pop(); fiber !== undefined; fiber = stack.pop()) {
        const props = fiber.memoizedProps;
        const client =
          props !== null && typeof props === "object" ? Reflect.get(props, "client") : undefined;
        if (
          client !== null &&
          typeof client === "object" &&
          typeof Reflect.get(client, "getQueryCache") === "function"
        )
          return client as Client;
        if (fiber.sibling !== null) stack.push(fiber.sibling);
        if (fiber.child !== null) stack.push(fiber.child);
      }
      return undefined;
    };
    Object.defineProperty(window, "__queryCache", {
      value: (): CacheEntry[] => {
        const client = clientIn(root?.current);
        if (client === undefined) throw new Error("the page's query client is not mounted");
        return JSON.parse(
          JSON.stringify(
            client
              .getQueryCache()
              .getAll()
              .map((query) => ({
                key: query.queryKey,
                data: query.state.data ?? null,
                updatedAt: query.state.dataUpdatedAt,
              }))
          )
        );
      },
    });
  });
}

/** The page's cached reads of comments by id (`["comment", id]`), each with its data. */
export function cachedComments(page: Page): Promise<CacheEntry[]> {
  return page.evaluate(() => {
    const read = (window as QueryCacheWindow).__queryCache;
    if (read === undefined) throw new Error("the query cache reader is not installed");
    return read().filter((entry) => entry.key[0] === "comment");
  });
}

/** Each reply `value` holds (a read's answer, as the page received or cached it) with the excerpt
 *  of the block it answers: every object that names an id and carries `reply_block`. */
export function replyBlocks(value: unknown): { id: string; block: Json }[] {
  if (value === null || typeof value !== "object") return [];
  if (Array.isArray(value)) return value.flatMap(replyBlocks);
  const row = value as Record<string, unknown>;
  const own =
    typeof row.id === "string" && "reply_block" in row
      ? [{ id: row.id, block: (row.reply_block ?? null) as Json }]
      : [];
  return [...own, ...Object.values(row).flatMap(replyBlocks)];
}

interface ReadMessage {
  id: string;
  tree: unknown;
  deletedAt: string | null;
  editedAt: string | null;
  deliveries: unknown[];
}

function field(value: unknown, name: string): unknown {
  return value !== null && typeof value === "object" && name in value
    ? Object.getOwnPropertyDescriptor(value, name)?.value
    : undefined;
}

function text(value: unknown): string | null {
  return typeof value === "string" ? value : null;
}

function readMessage(value: unknown): ReadMessage {
  const id = text(field(value, "id"));
  if (id === null) throw new Error("the conversation read answered a message without an id");
  const deliveries = field(value, "deliveries");
  return {
    id,
    tree: field(value, "body_tree"),
    deletedAt: text(field(value, "deleted_at")),
    editedAt: text(field(value, "edited_at")),
    deliveries: Array.isArray(deliveries) ? deliveries : [],
  };
}

/** `withdrawnFromSession`'s rule over the server's attempts: the latest one to the session. */
function withdrawnFor(deliveries: unknown[], session: string): boolean {
  const latest = deliveries.filter((attempt) => field(attempt, "session_id") === session).at(-1);
  return text(field(latest, "withdrawn_at")) !== null;
}

/**
 * What the reader signed into `context` is owed for the conversation now: whether their own Inbox
 * lists its row, and the conversation read Dispatch answers them, each message with its unread
 * mark from that row.
 */
export async function readAuthoritativeConversation(
  context: BrowserContext,
  reader: string,
  thread: ParityThread,
  aliases: Record<string, string>,
  frozenCommit: string
): Promise<ConversationStage["authoritative"]> {
  expect(frozenCommit, "the content oracle must run frozen existing-server code").toBe(
    frozenThreadBase()
  );
  const alias = (id: string) => aliases[id] ?? id;
  const membershipPath = "/api/v1/me/replies?kind=agent&state=inbox";
  const listed = await context.request.get(membershipPath, {
    headers: { [processPinHeader]: "b" },
  });
  expectFrozenResponse(listed);
  expect(listed.status()).toBe(200);
  const rows = field(await listed.json(), "rows");
  const row = (Array.isArray(rows) ? rows : []).find(
    (candidate) => field(candidate, "thread_id") === thread.id
  );
  if (row !== undefined) {
    expect(field(row, "kind")).toBe("agent");
    expect(field(field(row, "session"), "id")).toBe(THREAD_SESSION.session_id);
  }
  const unreadIds = field(row, "unread_reply_ids");
  const unread = new Set(
    Array.isArray(unreadIds) ? unreadIds.filter((id) => text(id) !== null) : []
  );
  const response = await context.request.get(`/api/v1/messages/${thread.id}`, {
    headers: { "Dispatch-Trees": "1", [processPinHeader]: "b" },
  });
  expectFrozenResponse(response);
  const answer: unknown = await response.json();
  const replies = field(answer, "replies");
  const messages =
    response.status() === 200
      ? [field(answer, "message"), ...(Array.isArray(replies) ? replies : [])].map(readMessage)
      : [];
  return {
    reader,
    root: alias(thread.id),
    admitted: row !== undefined,
    status: response.status(),
    code: response.status() === 200 ? null : text(field(answer, "code")),
    source: {
      commit: frozenCommit,
      process: "b",
      path: `/api/v1/messages/${alias(thread.id)}`,
      membershipPath,
    },
    turns: messages.map(
      (message): ConversationTurn => ({
        id: alias(message.id),
        body: message.deletedAt === null ? conversationTreeText(message.tree) : "",
        deleted: message.deletedAt !== null,
        edited: message.editedAt !== null && message.deletedAt === null,
        withdrawn: withdrawnFor(message.deliveries, THREAD_SESSION.session_id),
        unread: unread.has(message.id),
      })
    ),
  };
}

interface ConversationWindow extends Window {
  __selectedConversation?: {
    row: string;
    observations: ConversationObservation[];
    read: () => ConversationObservation;
    stop: () => void;
  };
}

export async function watchConversation(
  page: Page,
  thread: ParityThread,
  aliases: Record<string, string>
): Promise<void> {
  await page.evaluate(
    async ({ row, root, nameSelector, aliases, textBlocks }) => {
      const host = window as ConversationWindow;
      host.__selectedConversation?.stop();
      const whoami: unknown = await (await fetch("/auth/whoami")).json();
      const reader =
        whoami !== null && typeof whoami === "object" && "login" in whoami
          ? String(whoami.login)
          : "";
      const words = (node: Element) => (node.textContent ?? "").replace(/\s+/g, " ").trim();
      const bodyWords = (node: Node): string => {
        if (node.nodeType === Node.TEXT_NODE) return node.textContent ?? "";
        const content = [...node.childNodes].map(bodyWords).join("");
        return textBlocks.includes(node.nodeName.toLowerCase()) ? `${content}\n` : content;
      };
      const alias = (id: string) => aliases[id] ?? id;
      const read = (): ConversationObservation => {
        const pane = document.querySelector('[data-testid="inbox-pane"]');
        const selected =
          document.querySelector(`[data-inbox-row="${row}"][data-inbox-selected="true"]`) !== null;
        const shown = pane?.querySelector("[data-inbox-thread]") ?? null;
        const body = selected || shown?.getAttribute("data-inbox-thread") === root ? shown : null;
        const fold = [...(pane?.querySelectorAll("button") ?? [])].find((button) =>
          /^Show (\d+ earlier replies|fewer replies)$/.test(words(button))
        );
        const turns = [...(body?.querySelectorAll("[data-inbox-thread-turn]") ?? [])].map(
          (node) => {
            const copy = node.cloneNode(true) as Element;
            const byline = copy.firstElementChild;
            const deleted = copy.querySelector("[data-post-deleted]") !== null;
            const withdrawn = copy.querySelector('[data-testid="agent-reply-withdrawn"]') !== null;
            const edited = byline !== null && /(^|\W)edited(\W|$)/.test(words(byline));
            byline?.remove();
            for (const note of copy.querySelectorAll(
              '[data-testid="agent-reply-withdrawn"], [data-testid="agent-reply-accepted"]'
            ))
              note.closest("p")?.remove();
            return {
              id: alias(node.getAttribute("data-inbox-thread-turn") ?? ""),
              body: deleted ? "" : bodyWords(copy).replace(/\s+/g, " ").trim(),
              deleted,
              edited,
              withdrawn,
              unread: node.hasAttribute("data-inbox-thread-unread"),
            };
          }
        );
        const pending = pane?.querySelector('[aria-busy="true"], [data-markdown-pending]') != null;
        const input = pane?.querySelector(
          '[data-inbox-agent-composer] textarea, [data-inbox-agent-composer] [role="textbox"]'
        );
        const focused =
          input !== null &&
          input !== undefined &&
          (input === document.activeElement || input.contains(document.activeElement));
        const selection = getSelection();
        const name = pane?.querySelector(nameSelector);
        return {
          at: Date.now(),
          drawn: {
            reader,
            root: body === null ? null : alias(body.getAttribute("data-inbox-thread") ?? ""),
            selected,
            unavailable: selected && !pending && turns.length === 0,
            pending,
            expanded: fold === undefined || fold.getAttribute("aria-expanded") === "true",
            turns,
          },
          title: name === null || name === undefined ? "" : words(name),
          interaction: {
            draft:
              input instanceof HTMLTextAreaElement || input instanceof HTMLInputElement
                ? input.value
                : (input?.textContent ?? null),
            focused,
            start:
              input instanceof HTMLTextAreaElement || input instanceof HTMLInputElement
                ? input.selectionStart
                : focused
                  ? (selection?.anchorOffset ?? null)
                  : null,
            end:
              input instanceof HTMLTextAreaElement || input instanceof HTMLInputElement
                ? input.selectionEnd
                : focused
                  ? (selection?.focusOffset ?? null)
                  : null,
          },
        };
      };
      const observations: ConversationObservation[] = [];
      let previous = "";
      let frame: number | undefined;
      const sample = (frameObserved = false) => {
        const observation = read();
        const value = JSON.stringify({
          drawn: observation.drawn,
          title: observation.title,
          interaction: observation.interaction,
        });
        if (!frameObserved && value === previous) return;
        previous = value;
        observations.push({ ...observation, frame: frameObserved });
      };
      const schedule = () => {
        if (frame !== undefined) return;
        frame = requestAnimationFrame(() => {
          frame = undefined;
          sample(true);
        });
      };
      const observer = new MutationObserver(() => {
        sample();
        schedule();
      });
      observer.observe(document, {
        attributes: true,
        childList: true,
        characterData: true,
        subtree: true,
      });
      document.addEventListener("focusin", schedule, true);
      document.addEventListener("selectionchange", schedule);
      host.__selectedConversation = {
        row,
        observations,
        read,
        stop: () => {
          observer.disconnect();
          if (frame !== undefined) cancelAnimationFrame(frame);
          document.removeEventListener("focusin", schedule, true);
          document.removeEventListener("selectionchange", schedule);
        },
      };
      sample();
    },
    {
      row: thread.row,
      root: thread.id,
      nameSelector: conversationNameSelector(THREAD_SESSION.session_id),
      aliases,
      textBlocks: CONVERSATION_TEXT_BLOCKS,
    }
  );
}

export async function conversationObservation(page: Page): Promise<ConversationObservation> {
  return page.evaluate(() => {
    const state = (window as ConversationWindow).__selectedConversation;
    if (state === undefined) throw new Error("the selected conversation observer is not installed");
    const observation = state.read();
    state.observations.push(observation);
    return observation;
  });
}

/** The name the page draws for the selected conversation's session, "" where it draws none, with
 *  the paired page's API reads in flight, counted in the same evaluate. It does not add to the
 *  observer's list of observations, which other checks read. */
export async function drawnConversationTitle(
  page: Page
): Promise<{ value: string; inFlight: number }> {
  return page.evaluate(() => {
    const state = (window as ConversationWindow).__selectedConversation;
    if (state === undefined) throw new Error("the selected conversation observer is not installed");
    const reads = Reflect.get(window, "__pairReads") as { inFlight: number } | undefined;
    if (reads === undefined) throw new Error("the paired page observer is not installed");
    return { value: state.read().title ?? "", inFlight: reads.inFlight };
  });
}

export async function conversationObservations(page: Page): Promise<ConversationObservation[]> {
  return page.evaluate(async () => {
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => frame.resolve());
    await frame.promise;
    const state = (window as ConversationWindow).__selectedConversation;
    if (state === undefined) throw new Error("the selected conversation observer is not installed");
    state.observations.push({ ...state.read(), frame: true });
    return state.observations;
  });
}

/** The page's drawn conversation, with the paired page's API reads in flight counted in the same
 *  evaluate (null on a page with no pair observer). */
async function readDrawnConversation(
  page: Page,
  thread: ParityThread,
  aliases: Record<string, string>
): Promise<{ drawn: ConversationStage["drawn"]; inFlight: number | null }> {
  // Whether this page already watches the row is a fact of this instant, not a state that settles.
  const installed = await page.evaluate(
    (row) => (window as ConversationWindow).__selectedConversation?.row === row,
    thread.row
  );
  if (!installed) await watchConversation(page, thread, aliases);
  const read = await page.evaluate(() => {
    const state = (window as ConversationWindow).__selectedConversation;
    if (state === undefined) throw new Error("the selected conversation observer is not installed");
    const observation = state.read();
    state.observations.push(observation);
    const reads = Reflect.get(window, "__pairReads") as { inFlight: number } | undefined;
    return { drawn: observation.drawn, inFlight: reads?.inFlight ?? null };
  });
  return { drawn: aliasConversationDrawn(read.drawn, aliases), inFlight: read.inFlight };
}

/**
 * One stage of the named correction: the reader's authoritative read and the pane, read together
 * until they agree or the bound passes. The last pair is returned either way, with whether it
 * agreed, so the row writes the evidence of a stage that never agreed before it fails.
 */
export async function recordConversationStage(
  key: string,
  page: Page,
  context: BrowserContext,
  reader: string,
  thread: ParityThread,
  aliases: Record<string, string>,
  frozenCommit: string
): Promise<{ stage: ConversationStage; agreed: boolean; inFlight: number | null }> {
  let stage: ConversationStage | undefined;
  let inFlight: number | null = null;
  const read = async () => {
    await expandConversation(page);
    const authoritative = await readAuthoritativeConversation(
      context,
      reader,
      thread,
      aliases,
      frozenCommit
    );
    const drawn = await readDrawnConversation(page, thread, aliases);
    inFlight = drawn.inFlight;
    stage = { key, authoritative, drawn: drawn.drawn };
    return conversationStageDifferences(stage, "alice", aliases[thread.id] ?? thread.id);
  };
  const agreed = await expect
    .poll(read, { timeout: 15_000 })
    .toEqual([])
    .then(
      () => true,
      () => false
    );
  if (stage === undefined) throw new Error(`the ${key} stage was never read`);
  return { stage, agreed, inFlight };
}

/**
 * One check of the candidate's page against the build its API is pinned to: that build's
 * authoritative read, the pane, and whether the pane says a release is in progress, read together
 * until they meet `reversePinDifferences` or the bound passes. The last reading is returned with
 * whether it agreed, so the row writes the evidence before it fails.
 */
export async function recordReversePinStage(
  key: string,
  page: Page,
  context: BrowserContext,
  thread: ParityThread,
  aliases: Record<string, string>,
  upstream: ReversePinStage["upstream"],
  answer: ReversePinStage["answer"],
  frozenCommit: string
): Promise<{ entry: ReversePinStage; agreed: boolean }> {
  let entry: ReversePinStage | undefined;
  const read = async () => {
    await expandConversation(page);
    const authoritative = await readAuthoritativeConversation(
      context,
      "alice",
      thread,
      aliases,
      frozenCommit
    );
    const { drawn } = await readDrawnConversation(page, thread, aliases);
    const release = await inboxPane(page)
      .getByRole("status")
      .filter({ hasText: NO_ROUTE_ROLLING_RELEASE_MESSAGE })
      .isVisible();
    entry = { key, upstream, answer, release, stage: { key, authoritative, drawn } };
    return reversePinDifferences(entry, aliases[thread.id] ?? thread.id);
  };
  const agreed = await expect
    .poll(read, { timeout: 15_000 })
    .toEqual([])
    .then(
      () => true,
      () => false
    );
  if (entry === undefined) throw new Error(`the ${key} check was never read`);
  return { entry, agreed };
}

function expectFrozenResponse(response: APIResponse): void {
  const value = response.headers()[responseAttributionHeader.toLowerCase()];
  if (value === undefined) throw new Error("the frozen oracle response has no proxy attribution");
  const attribution: unknown = JSON.parse(value);
  expect(field(attribution, "process"), "the oracle must not execute candidate helpers").toBe("b");
}

export async function frozenConversationWindow(
  context: BrowserContext,
  aliases: Record<string, string>
): Promise<string[]> {
  const response = await context.request.get(
    `/api/v1/agents/${THREAD_SESSION.session_id}/messages`,
    { headers: { [processPinHeader]: "b" } }
  );
  expectFrozenResponse(response);
  expect(response.status()).toBe(200);
  const value: unknown = await response.json();
  if (!Array.isArray(value)) throw new Error("the frozen window is not a conversation list");
  return value.map((row) => {
    const id = text(field(field(row, "message"), "id"));
    if (id === null) throw new Error("the frozen window has a root without an id");
    return aliases[id] ?? id;
  });
}

export function conversationMembership(value: unknown): { roots: string[]; members: string[] } {
  const rows = Array.isArray(value) ? value : [value];
  const roots: string[] = [];
  const members: string[] = [];
  for (const row of rows) {
    const root = text(field(field(row, "message"), "id"));
    if (root === null) continue;
    roots.push(root);
    members.push(root);
    const replies = field(row, "replies");
    if (Array.isArray(replies))
      for (const reply of replies) {
        const id = text(field(reply, "id"));
        if (id !== null) members.push(id);
      }
  }
  return { roots, members };
}

export function returnedConversation(
  value: unknown,
  root: string,
  before: ConversationStage["authoritative"],
  aliases: Record<string, string>
): ConversationTurn[] {
  const rows = Array.isArray(value) ? value : [value];
  const row = rows.find((row) => field(field(row, "message"), "id") === root);
  if (row === undefined) throw new Error("the computed old response does not contain its root");
  const replies = field(row, "replies");
  const unread = new Set(before.turns.filter((turn) => turn.unread).map((turn) => turn.id));
  return [field(row, "message"), ...(Array.isArray(replies) ? replies : [])].map((value) => {
    const message = readMessage(value);
    const id = aliases[message.id] ?? message.id;
    return {
      id,
      body: message.deletedAt === null ? conversationTreeText(message.tree) : "",
      deleted: message.deletedAt !== null,
      edited: message.editedAt !== null && message.deletedAt === null,
      withdrawn: withdrawnFor(message.deliveries, THREAD_SESSION.session_id),
      unread: unread.has(id),
    };
  });
}

export function watchConversationReads(
  page: Page,
  thread: ParityThread,
  aliases: Record<string, string>
): {
  finish: (members: string[], windows: string[][]) => Promise<ConversationReadScope>;
} {
  const requests: ConversationRequest[] = [];
  const registryRequests: ConversationRequest[] = [];
  const pending: Promise<void>[] = [];
  const normalize = (value: string) => {
    let result = value;
    for (const [id, alias] of Object.entries(aliases)) result = result.replaceAll(id, alias);
    return result;
  };
  const capture = (request: Request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET") return;
    const registry = url.pathname === "/api/v1/agents" || url.pathname === "/api/v1/agents/states";
    const conversation = /^\/api\/v[12]\/(agents\/[^/]+\/messages|messages\/[^/]+)$/.test(
      url.pathname
    );
    if (!registry && !conversation) return;
    const read: ConversationRequest = {
      method: request.method(),
      path: normalize(`${url.pathname}${url.search}`),
      status: 0,
      roots: [],
      members: [],
      timing: browserRequestTiming(request.timing()),
      upstream: null,
    };
    (registry ? registryRequests : requests).push(read);
    pending.push(
      request
        .response()
        .then(async (response) => {
          if (response === null) return;
          read.status = response.status();
          const attribution = response.headers()[responseAttributionHeader.toLowerCase()];
          if (attribution !== undefined)
            read.upstream = text(field(JSON.parse(attribution), "process"));
          const value: unknown = await response.json();
          if (registry) {
            const rows = Array.isArray(value) ? value : field(value, "items");
            const selected = Array.isArray(rows)
              ? rows.find((row) => field(row, "session_id") === THREAD_SESSION.session_id)
              : undefined;
            read.registryTitle = text(field(selected, "title"));
          } else {
            const membership = conversationMembership(value);
            read.roots = membership.roots.map((id) => aliases[id] ?? id);
            read.members = membership.members.map((id) => aliases[id] ?? id);
          }
          await response.finished();
        })
        .catch(() => {
          read.status = 0;
        })
        .finally(() => {
          read.timing = browserRequestTiming(request.timing());
        })
    );
  };
  page.on("request", capture);
  return {
    finish: async (members, windows) => {
      page.off("request", capture);
      await Promise.all(pending);
      return {
        session: THREAD_SESSION.session_id,
        root: aliases[thread.id] ?? thread.id,
        members,
        windows,
        requests,
        registryRequests,
      };
    },
  };
}

export interface ComputedConversationRead {
  arrived: () => Promise<{ value: unknown; computedAt: number }>;
  release: () => Promise<number>;
}

export async function holdComputedConversationRead(
  page: Page,
  matches: (url: URL) => boolean
): Promise<ComputedConversationRead> {
  type Computed = { route: Route; response: APIResponse; value: unknown; computedAt: number };
  const ready = Promise.withResolvers<Computed | Error>();
  let armed = true;
  await page.route(matches, async (route) => {
    if (!armed || route.request().method() !== "GET") return route.fallback();
    armed = false;
    try {
      const response = await route.fetch();
      const value: unknown = await response.json();
      ready.resolve({ route, response, value, computedAt: Date.now() });
    } catch (error) {
      ready.resolve(error instanceof Error ? error : new Error(String(error)));
    }
  });
  const arrived = async () => {
    const result = await ready.promise;
    if (result instanceof Error) throw result;
    return result;
  };
  let released: Promise<number> | undefined;
  return {
    arrived,
    release: () => {
      released ??= (async () => {
        const held = await arrived();
        const delivered = page.waitForResponse(
          (response) => response.request() === held.route.request()
        );
        const [response] = await Promise.all([
          delivered,
          held.route.fulfill({ response: held.response }),
        ]);
        await response.finished();
        return Date.now();
      })();
      return released;
    },
  };
}

export async function holdAgentReadMark(page: Page): Promise<{
  arrived: Promise<unknown>;
  release: () => Promise<number>;
  /** Removes the hold's route. While any route is installed, Playwright pauses every request of
   *  the page until the browser's UI thread hands it over, behind each frame capture. */
  stop: () => Promise<void>;
}> {
  const ready = Promise.withResolvers<Route>();
  const release = Promise.withResolvers<void>();
  let armed = true;
  const state = `**/api/v1/me/agents/${THREAD_SESSION.session_id}/state`;
  const handler = async (route: Route) => {
    if (
      !armed ||
      route.request().method() !== "PUT" ||
      !Array.isArray(route.request().postDataJSON()?.read_replies)
    )
      return route.fallback();
    armed = false;
    ready.resolve(route);
    await release.promise;
    await route.continue();
  };
  await page.route(state, handler);
  return {
    arrived: ready.promise.then((route) => route.request().postDataJSON() as unknown),
    release: async () => {
      const route = await ready.promise;
      const marked = page.waitForResponse((response) => response.request() === route.request());
      release.resolve();
      const response = await marked;
      expect(response.ok()).toBe(true);
      return Date.now();
    },
    stop: () => page.unroute(state, handler),
  };
}

export async function holdConversationEvents(page: Page): Promise<{
  hold: () => void;
  events: () => { id: string; type: string; message: string | null; arrivedAt: number }[];
  release: () => void;
}> {
  type Queued = {
    send: (frame: string | Buffer) => void;
    frame: string | Buffer;
    arrivedAt: number;
  };
  const queued: Queued[] = [];
  let held = false;
  await page.routeWebSocket(
    (url) => url.pathname === "/ws/live",
    (route) => {
      const server = route.connectToServer();
      server.onMessage((frame) => {
        const value: unknown = JSON.parse(frame.toString());
        if (held && field(value, "type") === "event")
          queued.push({ send: (frame) => route.send(frame), frame, arrivedAt: Date.now() });
        else route.send(frame);
      });
    }
  );
  return {
    hold: () => {
      held = true;
    },
    events: () =>
      queued.map(({ frame, arrivedAt }) => {
        const value: unknown = JSON.parse(frame.toString());
        const event = field(value, "event");
        return {
          id: text(field(value, "id")) ?? "",
          arrivedAt,
          type: text(field(event, "type")) ?? "",
          message:
            text(field(field(event, "payload"), "message_id")) ??
            text(field(field(event, "payload"), "id")),
        };
      }),
    release: () => {
      held = false;
      for (const { send, frame } of queued.splice(0)) send(frame);
    },
  };
}

export async function conversationInteraction(page: Page): Promise<ConversationInteraction> {
  // The observer records the interaction in the same read, so this one instant is the answer.
  const interaction = (await conversationObservation(page)).interaction;
  if (interaction === undefined) throw new Error("the conversation interaction was not recorded");
  return interaction;
}

export async function whileObservingResponse(
  page: Page,
  matches: (response: Response) => boolean | Promise<boolean>,
  action: () => Promise<unknown>
): Promise<Response> {
  const [response] = await Promise.all([page.waitForResponse(matches), action()]);
  return response;
}

export async function frozenRegistryTitle(
  context: BrowserContext,
  session: string
): Promise<string> {
  const response = await context.request.get("/api/v1/agents", {
    headers: { [processPinHeader]: "b" },
  });
  expectFrozenResponse(response);
  expect(response.status()).toBe(200);
  const value: unknown = await response.json();
  if (!Array.isArray(value)) throw new Error("the frozen registry did not return its list");
  const row = value.find((row) => field(row, "session_id") === session);
  const title = text(field(row, "title"));
  if (title === null) throw new Error("the frozen registry did not name the selected session");
  return title;
}

export const PAINT_FRAME_INTERVAL_MS = 1_000 / 60;
// HeadlessExperimental.beginFrame needs --run-all-compositor-stages-before-draw. Under it Chromium's
// headless renderer scheduler can hold a frame forever: a background-color or clip-path animation run
// on the compositor (a native paint worklet) asks for an impl-side invalidation tree each commit, and
// when that tree activates in the frame a main-frame commit lands in, the new tree waits for the
// active tree's draw while the draw waits for the new tree. Those animations run on the main thread
// instead, in both browsers alike, so no invalidation tree is made.
export const PAINT_BROWSER_FLAGS = [
  "--run-all-compositor-stages-before-draw",
  "--disable-blink-features=CompositeBGColorAnimation,CompositeClipPathAnimation",
] as const;

/** The pair's two browsers, the first launched first: the first seat's page is created in the
 *  first. */
export async function launchPaintBrowsers(
  stages: PaintStages
): Promise<readonly [Browser, Browser]> {
  // External BeginFrames from different targets overlap in a browser's shared GPU process.
  const first = await stages.run("first-browser/launch", () =>
    chromium.launch(chromiumLaunch({ args: [...PAINT_BROWSER_FLAGS] }))
  );
  try {
    const second = await stages.run("second-browser/launch", () =>
      chromium.launch(chromiumLaunch({ args: [...PAINT_BROWSER_FLAGS] }))
    );
    return [first, second];
  } catch (error) {
    await stages
      .run("first-browser/failed-launch-close", () => first.close(), 5_000, true)
      .catch(() => undefined);
    throw error;
  }
}

export interface PaintStages {
  run: <T>(
    stage: string,
    operation: () => Promise<T>,
    milliseconds?: number,
    cleanup?: boolean,
    persist?: boolean
  ) => Promise<T>;
  observe: (key: string, value: unknown) => void;
  save: () => Promise<void>;
}

export function paintStages(info: TestInfo, name: string, budgetMs: number): PaintStages {
  const deadlineAt = Date.now() + budgetMs;
  const observed: Record<string, unknown> = {};
  const records: {
    stage: string;
    startedAt: number;
    finishedAt: number | null;
    error: string | null;
  }[] = [];
  let writes = Promise.resolve();
  const save = () => {
    const body = JSON.stringify({ deadlineAt, observed, records }, null, 2);
    writes = writes.then(() => writeFile(info.outputPath(`${name}.json`), body));
    return writes;
  };
  return {
    observe: (key, value) => {
      observed[key] = value;
    },
    save,
    run: async (stage, operation, milliseconds = 10_000, cleanup = false, persist = true) => {
      const record = {
        stage,
        startedAt: Date.now(),
        finishedAt: null as number | null,
        error: null as string | null,
      };
      records.push(record);
      if (persist) await save();
      try {
        return await withPaintDeadline(
          stage,
          operation,
          cleanup ? milliseconds : Math.min(milliseconds, deadlineAt - Date.now()),
          () => ({
            observed,
            waiting: records
              .filter((entry) => entry.finishedAt === null)
              .map((entry) => entry.stage),
          })
        );
      } catch (error) {
        record.error = String(error);
        throw error;
      } finally {
        record.finishedAt = Date.now();
        if (persist || record.error !== null) await save();
      }
    },
  };
}

interface WitnessWindow extends Window {
  __paintWitness?: {
    read: () => {
      matches: boolean;
      contentAt: number | null;
      observation: ConversationObservation;
      rect: { x: number; y: number; width: number; height: number } | null;
      /** The page's turns as the comparison reads them, from a witness that reads them. */
      content?: Turn[];
    };
    stop: () => void;
  };
}

export interface NativePaintResult {
  frame: NativePaintFrame;
  png: Buffer;
  state: ReturnType<NonNullable<WitnessWindow["__paintWitness"]>["read"]>;
}
function watchReadActivity(
  page: Page,
  reads: (url: URL) => boolean
): {
  read: () => ConversationReadActivity;
  stop: () => void;
} {
  const requests: ConversationReadActivity["requests"] = [];
  const inFlight = new Map<Request, ConversationReadActivity["requests"][number]>();
  let lastObservedAt: number | null = null;
  const start = (request: Request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET" || !reads(url)) return;
    const observedAt = Date.now();
    const record = {
      path: `${url.pathname}${url.search}`,
      observedAt,
      timing: browserRequestTiming(request.timing()),
      upstream: null as string | null,
      status: 0,
    };
    requests.push(record);
    inFlight.set(request, record);
    lastObservedAt = observedAt;
  };
  const response = (response: Response) => {
    const record = inFlight.get(response.request());
    if (record === undefined) return;
    record.status = response.status();
    const attribution = response.headers()[responseAttributionHeader.toLowerCase()];
    if (attribution !== undefined)
      record.upstream = text(field(JSON.parse(attribution), "process"));
  };
  const finish = (request: Request) => {
    const record = inFlight.get(request);
    if (record === undefined) return;
    record.timing = browserRequestTiming(request.timing());
    inFlight.delete(request);
  };
  page.on("request", start);
  page.on("response", response);
  page.on("requestfinished", finish);
  page.on("requestfailed", finish);
  return {
    read: () => ({
      inFlight: inFlight.size,
      lastObservedAt,
      requests: requests.map((record) => ({ ...record, timing: { ...record.timing } })),
    }),
    stop: () => {
      page.off("request", start);
      page.off("response", response);
      page.off("requestfinished", finish);
      page.off("requestfailed", finish);
    },
  };
}

export interface ControlledPaintPair {
  /** The selected page, then the control page, whichever browser each is in. */
  pages: readonly [Page, Page];
  version: string;
  browserVersion: unknown;
  stages: PaintStages;
  pressSetup?: PairedPressSetup;
  /** The pair's `[selected, control]` values in seat order: the order in which the pair commands
   *  each frame, presses its rows and releases a held update, the first browser's page first. */
  seated: <T>(roles: readonly [T, T]) => readonly [T, T];
  pause: () => Promise<void>;
  resume: () => void;
  frame: () => Promise<[NativePaintResult, NativePaintResult]>;
  index: () => number;
  readActivity: () => readonly [ConversationReadActivity, ConversationReadActivity];
  /** Runs a setup step that needs the setup frame pump, and fails it as soon as the pump fails:
   *  a page waits for animation frames that no stalled pump commands. */
  whilePumping: <T>(operation: () => Promise<T>) => Promise<T>;
  /** Traces each side's browser until `stopTrace` or `stop`, into `<name>-<side>.json.gz`. */
  startTrace: (info: TestInfo, name: string) => Promise<void>;
  stopTrace: () => Promise<void>;
  stop: () => Promise<void>;
}

const TRACE_CATEGORIES = [
  "toplevel",
  "benchmark",
  "devtools.timeline",
  "disabled-by-default-devtools.timeline",
  "disabled-by-default-devtools.timeline.frame",
  "viz",
  "cc",
  "gpu",
  "input",
  "blink.user_timing",
  "renderer.scheduler",
  // Sampled JavaScript stacks, which the build's source maps name by function and file.
  "disabled-by-default-v8.cpu_profiler",
];
// Chromium stops recording when its buffer fills, so a stalled renderer cannot grow a trace past
// what an artifact set and the Job reading it hold; the read limit only guards a larger stream.
const TRACE_BUFFER_KB = 65_536;
const TRACE_LIMIT_BYTES = 128 * 1024 * 1024;

/** Ends `root`'s trace and writes its gzip stream to `path`. */
async function endTrace(
  root: CDPSession,
  path: string
): Promise<{ path: string; bytes: number; truncated: boolean }> {
  const complete = new Promise<string | undefined>((resolve) =>
    root.once("Tracing.tracingComplete", (event) => resolve(event.stream))
  );
  await root.send("Tracing.end");
  const handle = await complete;
  if (handle === undefined) throw new Error("the trace ended with no stream");
  const chunks: Buffer[] = [];
  let bytes = 0;
  let truncated = false;
  for (;;) {
    const chunk = await root.send("IO.read", { handle, size: 1 << 20 });
    const data = Buffer.from(chunk.data, chunk.base64Encoded ? "base64" : "utf8");
    if (bytes + data.length > TRACE_LIMIT_BYTES) {
      truncated = true;
      break;
    }
    chunks.push(data);
    bytes += data.length;
    if (chunk.eof) break;
  }
  await root.send("IO.close", { handle });
  await writeFile(path, Buffer.concat(chunks));
  return { path, bytes, truncated };
}

function isSelectedConversationRead(url: URL): boolean {
  return url.pathname === `/api/v1/agents/${THREAD_SESSION.session_id}/messages`;
}

/** Takes the selected page's context, then the control page's, each in its own browser; `first`
 *  names the page whose frame commands go first. */
export async function controlledPaintPair(
  contexts: readonly [BrowserContext, BrowserContext],
  stages: PaintStages,
  first: PairSeats["first"],
  reads: (url: URL) => boolean = isSelectedConversationRead
): Promise<ControlledPaintPair> {
  const seated = <T>(roles: readonly [T, T]): readonly [T, T] =>
    first === "selected" ? roles : [roles[1], roles[0]];
  const browsers = contexts.map((context) => {
    const browser = context.browser();
    if (browser === null)
      throw new Error("comparative proof unavailable: native frame context has no browser");
    return browser;
  });
  if (browsers[0] === browsers[1])
    throw new Error(
      "comparative proof unavailable: paired native frames require independent browser GPU processes"
    );
  if (browsers[0].version() !== browsers[1].version())
    throw new Error(
      "comparative proof unavailable: paired native browsers have different versions"
    );
  const send = async <T>(
    side: string,
    method: string,
    operation: () => Promise<T>,
    persist = true
  ): Promise<T> => {
    stages.observe(side, { method, answered: false });
    return stages
      .run(
        `${side}/${method}`,
        async () => {
          try {
            const answer = await operation();
            const png = text(field(answer, "screenshotData"));
            stages.observe(side, {
              method,
              answered: true,
              answer:
                png === null
                  ? answer
                  : { hasDamage: field(answer, "hasDamage"), screenshotCharacters: png.length },
            });
            return answer;
          } catch (error) {
            throw new Error(`comparative proof unavailable: ${String(error)}`, { cause: error });
          }
        },
        5_000,
        false,
        persist
      )
      .catch((error: unknown) => {
        const message = String(error);
        if (message.includes("comparative proof unavailable")) throw error;
        throw new Error(`comparative proof unavailable: ${message}`, { cause: error });
      });
  };
  const roots = await Promise.all(
    browsers.map((browser, side) =>
      stages.run(`browser-${side}/session`, () => browser.newBrowserCDPSession())
    )
  );
  const browserVersion: unknown = await Promise.all(
    roots.map((root, side) =>
      send(`browser-${side}`, "Browser.getVersion", () => root.send("Browser.getVersion"))
    )
  );
  const createPage = async (
    context: BrowserContext,
    side: "selected" | "control"
  ): Promise<{ page: Page; cdp: CDPSession; side: string }> => {
    const root = roots[side === "selected" ? 0 : 1];
    const temporary = await stages.run(`${side}/temporary-page`, () => context.newPage());
    const tempSession = await stages.run(`${side}/temporary-session`, () =>
      context.newCDPSession(temporary)
    );
    const info: unknown = await send(side, "Target.getTargetInfo", () =>
      tempSession.send("Target.getTargetInfo")
    );
    const browserContextId = text(field(field(info, "targetInfo"), "browserContextId"));
    if (browserContextId === null)
      throw new Error(
        "comparative proof unavailable: Chromium did not identify the browser context"
      );
    const opened = context.waitForEvent("page", { timeout: 15_000 });
    void opened.catch(() => undefined);
    await send(side, "Target.createTarget", () =>
      root.send("Target.createTarget", {
        url: "about:blank",
        browserContextId,
        enableBeginFrameControl: true,
        width: 1280,
        height: 720,
      })
    );
    const page = await stages.run(`${side}/controlled-page-published`, () => opened);
    await stages.run(`${side}/temporary-close`, () => temporary.close());
    const cdp = await stages.run(`${side}/controlled-session`, () => context.newCDPSession(page));
    await send(side, "HeadlessExperimental.enable", () => cdp.send("HeadlessExperimental.enable"));
    await send(side, "Performance.enable", () => cdp.send("Performance.enable"));
    await stages.run(`${side}/without-rum`, () => withoutRum(page));
    return { page, cdp, side };
  };
  let targets: [
    { page: Page; cdp: CDPSession; side: string },
    { page: Page; cdp: CDPSession; side: string },
  ];
  try {
    targets = await Promise.all([
      createPage(contexts[0], "selected"),
      createPage(contexts[1], "control"),
    ]);
  } catch (error) {
    await Promise.all(
      roots.map((root, side) =>
        stages
          .run(`browser-${side}/failed-setup-detach`, () => root.detach(), 5_000, true)
          .catch(() => undefined)
      )
    );
    throw new Error(`comparative proof unavailable: native begin-frame control: ${String(error)}`, {
      cause: error,
    });
  }
  const activity = targets.map(({ page }) => watchReadActivity(page, reads));
  const timestamp = async (cdp: CDPSession, side: string): Promise<number> => {
    const value: unknown = await send(
      side,
      "Performance.getMetrics",
      () => cdp.send("Performance.getMetrics"),
      false
    );
    const metrics = field(value, "metrics");
    const item = Array.isArray(metrics)
      ? metrics.find((metric) => field(metric, "name") === "Timestamp")
      : undefined;
    const time = field(item, "value");
    if (typeof time !== "number")
      throw new Error("comparative proof unavailable: Chromium supplied no monotonic timestamp");
    return time * 1_000;
  };
  const startTicks = Math.max(
    ...(await Promise.all(targets.map(({ cdp, side }) => timestamp(cdp, side))))
  );
  let frameIndex = 0;
  let stopped = false;
  let paused = false;
  let failure: unknown;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let pending: Promise<void> = Promise.resolve();
  const pumpFailed = Promise.withResolvers<never>();
  pumpFailed.promise.catch(() => undefined);
  let tracing: { info: TestInfo; name: string } | undefined;
  const stopTrace = async () => {
    const trace = tracing;
    if (trace === undefined) return;
    tracing = undefined;
    await Promise.all(
      roots.map(async (root, index) => {
        const side = index === 0 ? "selected" : "control";
        try {
          const written = await stages.run(
            `trace/${side}/stop`,
            () => endTrace(root, trace.info.outputPath(`${trace.name}-${side}.json.gz`)),
            20_000,
            true
          );
          stages.observe(`trace/${side}`, written);
          await trace.info.attach(`${trace.name}-${side}`, {
            path: written.path,
            contentType: "application/gzip",
          });
        } catch (error) {
          stages.observe(`trace/${side}`, { error: String(error) });
        }
      })
    );
  };
  const command = async (capture: boolean): Promise<NativePaintResult[] | undefined> => {
    if (failure !== undefined) throw failure;
    frameIndex += 1;
    const index = frameIndex;
    const frameTimeTicks = startTicks + index * PAINT_FRAME_INTERVAL_MS;
    const values = await Promise.all(
      seated(targets).map(async ({ page, cdp, side }) => {
        const commandedAt = Date.now();
        const answer: unknown = await send(
          side,
          `HeadlessExperimental.beginFrame-${index}`,
          () =>
            cdp.send("HeadlessExperimental.beginFrame", {
              frameTimeTicks,
              interval: PAINT_FRAME_INTERVAL_MS,
              noDisplayUpdates: false,
              ...(capture ? { screenshot: { format: "png", optimizeForSpeed: true } } : {}),
            }),
          index === 1
        ).catch((error: unknown) => {
          if (capture) throw error;
          throw new Error(`comparative proof unavailable: ${side} beginFrame-${index} no answer`, {
            cause: error,
          });
        });
        const completedAt = Date.now();
        if (!capture) return undefined;
        const encoded = text(field(answer, "screenshotData"));
        if (encoded === null)
          throw new Error("comparative proof unavailable: a completed native frame has no PNG");
        const png = Buffer.from(encoded, "base64");
        const witness = await paintWitnessGreenPrefix(png);
        const state = await stages.run(
          `${side}/witness-${index}`,
          () =>
            page.evaluate(() => {
              const witness = (window as WitnessWindow).__paintWitness;
              if (witness === undefined) throw new Error("native paint witness is not installed");
              return witness.read();
            }),
          5_000,
          false,
          false
        );
        return {
          frame: {
            index,
            frameTimeTicks,
            commandedAt,
            completedAt,
            chromiumPostCompletionTimestamp: await timestamp(cdp, side),
            hasDamage: field(answer, "hasDamage") === true,
            witness,
            pngSHA256: createHash("sha256").update(png).digest("hex"),
          },
          png,
          state,
        };
      })
    );
    return capture ? [...seated(values as [NativePaintResult, NativePaintResult])] : undefined;
  };
  const pump = () => {
    if (paused || stopped || failure !== undefined) return;
    const startedAt = Date.now();
    pending = command(false)
      .then(() => undefined)
      .catch((error: unknown) => {
        failure = error;
        pumpFailed.reject(error);
      })
      .finally(() => {
        if (!paused && !stopped && failure === undefined)
          timer = setTimeout(pump, Math.max(0, PAINT_FRAME_INTERVAL_MS - (Date.now() - startedAt)));
      });
  };
  pump();
  return {
    pages: [targets[0].page, targets[1].page],
    version: browsers[0].version(),
    browserVersion,
    stages,
    seated,
    pause: async () => {
      paused = true;
      clearTimeout(timer);
      await stages.run("frames/pause", () => pending);
      if (failure !== undefined) throw failure;
    },
    resume: () => {
      if (stopped) return;
      paused = false;
      pump();
    },
    frame: async () => {
      if (!paused) throw new Error("native measurement requires the setup frame pump to be paused");
      return (await command(true)) as [NativePaintResult, NativePaintResult];
    },
    index: () => frameIndex,
    readActivity: () => [activity[0].read(), activity[1].read()],
    whilePumping: (operation) => Promise.race([operation(), pumpFailed.promise]),
    startTrace: async (info, name) => {
      if (tracing !== undefined) throw new Error("a trace of this pair is already running");
      await Promise.all(
        roots.map((root, index) =>
          stages.run(`trace/${index === 0 ? "selected" : "control"}/start`, () =>
            root.send("Tracing.start", {
              transferMode: "ReturnAsStream",
              streamFormat: "json",
              streamCompression: "gzip",
              traceConfig: {
                recordMode: "recordUntilFull",
                traceBufferSizeInKb: TRACE_BUFFER_KB,
                includedCategories: TRACE_CATEGORIES,
              },
            })
          )
        )
      );
      tracing = { info, name };
    },
    stopTrace,
    stop: async () => {
      stopped = true;
      paused = true;
      clearTimeout(timer);
      for (const tracker of activity) tracker.stop();
      await stages.run("frames/stop-pending", () => pending, 6_000, true);
      await stopTrace();
      await Promise.all(
        roots.map((root, side) =>
          stages.run(`browser-${side}/detach`, () => root.detach(), 5_000, true)
        )
      );
      if (failure !== undefined) throw failure;
    },
  };
}

export async function preparePaintWitness(
  page: Page,
  authoritative: ConversationStage["authoritative"],
  aliases: Record<string, string>,
  focus: { turn: string; title: boolean },
  expectedTitle?: string
): Promise<void> {
  await page.evaluate(
    ({ expected, aliases, focus, expectedTitle, nameSelector }) => {
      const host = window as WitnessWindow & ConversationWindow;
      host.__paintWitness?.stop();
      const marker = document.createElement("div");
      marker.setAttribute("aria-hidden", "true");
      marker.style.cssText =
        "position:fixed;left:0;top:0;width:6px;height:6px;background:#ff0000;z-index:2147483647;pointer-events:none";
      document.body.append(marker);
      let matches = false;
      let contentAt: number | null = null;
      let observation: ConversationObservation;
      let rect: { x: number; y: number; width: number; height: number } | null = null;
      const tuple = (turn: ConversationTurn) => [
        aliases[turn.id] ?? turn.id,
        turn.body,
        turn.deleted,
        turn.edited,
        turn.withdrawn,
        turn.unread,
      ];
      const expectedTurns = JSON.stringify(expected.turns.map(tuple));
      const update = () => {
        const reader = host.__selectedConversation;
        if (reader === undefined) throw new Error("native paint has no independent DOM reader");
        observation = reader.read();
        const drawn = observation.drawn;
        const pane = document.querySelector('[data-testid="inbox-pane"]');
        const turn = pane?.querySelector(`[data-inbox-thread-turn="${focus.turn}"]`);
        const changed = focus.title ? pane?.querySelector(nameSelector) : turn;
        const scroller = pane?.querySelector("[data-inbox-pane-scroller]");
        const bound = scroller?.getBoundingClientRect();
        const box = changed?.getBoundingClientRect();
        const visible =
          document.visibilityState === "visible" &&
          bound !== undefined &&
          box !== undefined &&
          box.width > 0 &&
          box.height > 0 &&
          box.top >= Math.max(0, bound.top) &&
          box.bottom <= Math.min(innerHeight, bound.bottom) &&
          box.left >= Math.max(0, bound.left) &&
          box.right <= Math.min(innerWidth, bound.right);
        rect =
          box === undefined ? null : { x: box.x, y: box.y, width: box.width, height: box.height };
        matches =
          drawn.reader === expected.reader &&
          drawn.selected &&
          !drawn.pending &&
          !drawn.unavailable &&
          drawn.expanded &&
          (drawn.root === null ? null : (aliases[drawn.root] ?? drawn.root)) === expected.root &&
          JSON.stringify(drawn.turns.map(tuple)) === expectedTurns &&
          visible &&
          (expectedTitle === undefined || changed?.textContent?.trim() === expectedTitle);
        if (matches && contentAt === null) contentAt = Date.now();
        const color = matches ? "rgb(0, 255, 0)" : "rgb(255, 0, 0)";
        if (marker.style.backgroundColor !== color) marker.style.backgroundColor = color;
      };
      const observer = new MutationObserver(update);
      observer.observe(document, {
        attributes: true,
        childList: true,
        characterData: true,
        subtree: true,
      });
      update();
      host.__paintWitness = {
        read: () => ({ matches, contentAt, observation, rect }),
        stop: () => {
          observer.disconnect();
          marker.remove();
        },
      };
    },
    {
      expected: authoritative,
      aliases,
      focus,
      expectedTitle,
      nameSelector: conversationNameSelector(THREAD_SESSION.session_id),
    }
  );
}

interface RegistryHoldWindow extends Window {
  __registryHold?: {
    arm: (title: string) => number | null;
    ready: () => boolean;
    release: () => number;
    stop: () => { reads: RegistryDeliveryRead[]; pollIntervalAfterMs: number | null };
  };
}

/** Installs, before the page's first navigation and before `observePairPage` (so the observer's
 *  fetch callback is the page's receipt of a held answer), the registry hold `registryResponsePair`
 *  arms. Inside the page's own `fetch`, an armed hold lets each read of `session`'s registry row
 *  (`isThreadRegistryRead`) go to the network as usual and holds the first answers naming the
 *  expected title until the release; every other call goes to the browser untouched. A
 *  `page.route` would pause every request of the page in Playwright instead. The page cannot
 *  import the compare script, so the read and title tests are written here again. */
export async function installRegistryHold(page: Page, session: string): Promise<void> {
  await page.addInitScript((session) => {
    let expected: string | null = null;
    let released = false;
    let reads: RegistryDeliveryRead[] = [];
    let held: { record: RegistryDeliveryRead; deliver: () => void }[] = [];
    const pollIntervalMs = () => {
      const value: unknown = Reflect.get(window, "__dispatchAgentRegistryPollMs");
      return typeof value === "number" ? value : null;
    };
    const isRegistryRead = (url: URL) =>
      url.pathname === "/api/v1/agents" ||
      (url.pathname === "/api/v1/agents/states" && url.searchParams.getAll("id").includes(session));
    const hasTitle = (body: unknown, title: string) => {
      const rows = body !== null && typeof body === "object" && "items" in body ? body.items : body;
      return (
        Array.isArray(rows) &&
        rows.some(
          (row: unknown) =>
            row !== null &&
            typeof row === "object" &&
            "session_id" in row &&
            row.session_id === session &&
            "title" in row &&
            row.title === title
        )
      );
    };
    window.fetch = new Proxy(window.fetch, {
      apply(target, receiver, args: Parameters<typeof fetch>) {
        const [input, init] = args;
        const request = input instanceof Request ? input : null;
        const method = (init?.method ?? request?.method ?? "GET").toUpperCase();
        const url = new URL(request?.url ?? String(input), location.href);
        const title = expected;
        if (title === null || method !== "GET" || !isRegistryRead(url))
          return Reflect.apply(target, receiver, args);
        const requestedAt = Date.now();
        const path = `${url.pathname}${url.search}`;
        const signal = init?.signal ?? request?.signal ?? null;
        return (Reflect.apply(target, receiver, args) as Promise<globalThis.Response>).then(
          async (response) => {
            const titled = await response
              .clone()
              .json()
              .then(
                (body: unknown) => hasTitle(body, title),
                () => false
              );
            const arrivedAt = Date.now();
            if (titled && !released && title !== "") {
              const record = {
                path,
                requestedAt,
                arrivedAt,
                hasTitle: true,
                held: true,
                forwardedAt: 0,
              };
              reads.push(record);
              return new Promise<globalThis.Response>((resolve, reject) => {
                if (signal?.aborted) return reject(signal.reason);
                const entry = { record, deliver: () => resolve(response) };
                held.push(entry);
                // An answer the app gave up on is never handed over, so it leaves the hold.
                signal?.addEventListener(
                  "abort",
                  () => {
                    const index = held.indexOf(entry);
                    if (index !== -1) held.splice(index, 1);
                    reject(signal.reason);
                  },
                  { once: true }
                );
              });
            }
            reads.push({
              path,
              requestedAt,
              arrivedAt,
              hasTitle: titled,
              held: false,
              forwardedAt: Date.now(),
            });
            return response;
          }
        );
      },
    });
    const hold: NonNullable<RegistryHoldWindow["__registryHold"]> = {
      arm: (title) => {
        expected = title;
        released = false;
        reads = [];
        held = [];
        return pollIntervalMs();
      },
      ready: () => held.length > 0,
      release: () => {
        released = true;
        const pending = held.splice(0);
        for (const { record, deliver } of pending) {
          deliver();
          record.forwardedAt = Date.now();
        }
        return pending.length;
      },
      stop: () => {
        expected = null;
        return { reads: structuredClone(reads), pollIntervalAfterMs: pollIntervalMs() };
      },
    };
    Object.defineProperty(window, "__registryHold", { value: hold });
  }, session);
}

type RegistryHold = NonNullable<RegistryHoldWindow["__registryHold"]>;

function onRegistryHold<A extends keyof RegistryHold>(
  page: Page,
  action: A,
  title = ""
): Promise<ReturnType<RegistryHold[A]>> {
  return page.evaluate(
    ([action, title]) => {
      const hold = (window as RegistryHoldWindow).__registryHold;
      if (hold === undefined) throw new Error("the registry hold is not installed on this page");
      const name: keyof RegistryHold = action;
      return name === "arm" ? hold.arm(title) : hold[name]();
    },
    [action, title] as const
  ) as Promise<ReturnType<RegistryHold[A]>>;
}

/** Arms both pages' registry holds (`installRegistryHold`) for `title`: each page's first
 *  answers naming it are held in the page until `release` hands them to both apps together, in
 *  the pair's seat order. */
export async function registryResponsePair(
  pair: ControlledPaintPair,
  title: string
): Promise<{
  ready: () => Promise<boolean>;
  release: (releasedAt?: number) => Promise<number>;
  sides: () => { selected: RegistrySideDelivery; control: RegistrySideDelivery };
  stop: () => Promise<void>;
}> {
  const pages = pair.pages;
  const before = await Promise.all(pages.map((page) => onRegistryHold(page, "arm", title)));
  let stopped: [RegistrySideDelivery, RegistrySideDelivery] | null = null;
  return {
    ready: async () =>
      (await Promise.all(pages.map((page) => onRegistryHold(page, "ready")))).every(Boolean),
    release: async (commonReleaseAt) => {
      const releasedAt = commonReleaseAt ?? Date.now();
      const released = await Promise.all(
        pair.seated(pages).map((page) => onRegistryHold(page, "release"))
      );
      if (released.some((count) => count === 0))
        throw new Error("a registry side held no response at the release");
      return releasedAt;
    },
    sides: () => {
      if (stopped === null) throw new Error("the registry hold's reads are read when it stops");
      return { selected: stopped[0], control: stopped[1] };
    },
    stop: async () => {
      const results = await Promise.all(pages.map((page) => onRegistryHold(page, "stop")));
      stopped = [
        { pollIntervalBeforeMs: before[0], ...results[0] },
        { pollIntervalBeforeMs: before[1], ...results[1] },
      ];
    },
  };
}

/** The routes Playwright holds for `page`, read from its client's own lists (`_routes` and
 *  `_webSocketRoutes` of the page and its context, playwright-core 1.64.1): while either request
 *  list is nonempty, Playwright pauses every request of the page until its handler decides. A
 *  WebSocket route mocks the socket inside the page and pauses no request. */
function routeCensus(page: Page): { page: number; context: number; webSockets: number } {
  const count = (owner: Page | BrowserContext, list: "_routes" | "_webSocketRoutes") => {
    const routes: unknown = Reflect.get(owner, list);
    if (!Array.isArray(routes)) throw new Error(`Playwright's ${list} list cannot be read`);
    return routes.length;
  };
  return {
    page: count(page, "_routes"),
    context: count(page.context(), "_routes"),
    webSockets: count(page, "_webSocketRoutes") + count(page.context(), "_webSocketRoutes"),
  };
}

/** Records each paired page's `routeCensus` under `key`. */
export function observeRoutes(
  stages: PaintStages,
  key: string,
  pages: readonly [Page, Page]
): void {
  stages.observe(key, [routeCensus(pages[0]), routeCensus(pages[1])]);
}

async function savePaintCrop(
  info: TestInfo,
  key: string,
  before: { image: PaintImage },
  after: { image: PaintImage; state: NativePaintResult["state"] }
): Promise<{ before: string; after: string; changedPixels: boolean }> {
  const rect = after.state.rect;
  if (rect === null) throw new Error("native paint witness has no changed-element crop");
  const oldPNG = cropPaintPNG(before.image, rect);
  const newPNG = cropPaintPNG(after.image, rect);
  const beforePath = info.outputPath(`${key}-before.png`);
  const afterPath = info.outputPath(`${key}-paint.png`);
  await writeFile(beforePath, oldPNG);
  await writeFile(afterPath, newPNG);
  await info.attach(`${key}-before`, { path: beforePath, contentType: "image/png" });
  await info.attach(`${key}-paint`, { path: afterPath, contentType: "image/png" });
  return { before: beforePath, after: afterPath, changedPixels: !oldPNG.equals(newPNG) };
}

async function settleConversationReads(pair: ControlledPaintPair, key: string): Promise<void> {
  // Calibration setup must not decide which page is eligible to refetch.
  await pair.stages.run(`${key}/refetch-interval-ready`, async () => {
    for (;;) {
      const activity = pair.readActivity();
      const wait = refetchIntervalWaitMs(
        activity.map((side) => side.lastObservedAt),
        Date.now(),
        MIN_REFETCH_INTERVAL_MS
      );
      pair.stages.observe("conversation-read-setup", activity);
      if (wait === 0 && activity.every((side) => side.inFlight === 0)) return;
      await new Promise((resolve) => setTimeout(resolve, Math.max(10, wait)));
    }
  });
}

/** How a measured update's release treats the two pages' conversation reads. `quiescent`, the
 *  identical-build diagnostics' setup, waits until neither page has a read out or inside the app's
 *  refetch interval and refuses a pair whose reads restart before the release: their sequential
 *  opens are harness order, not product scheduling. `scheduled`, the candidate/base rows, releases
 *  on the row's own schedule, so a refetch interval that the product leaves running stays in the
 *  comparison; both record each side's reads at the release, and each page's RUM as the frame
 *  pump pauses for it. */
export type ReadStart = ConversationReadSetup["readStart"];

export async function measureNativePaint(
  pair: ControlledPaintPair,
  release: (releasedAt: number) => unknown,
  info: TestInfo,
  key: string,
  readStart: ReadStart,
  readReceipts: (releasedAt: number) => Promise<readonly [PairReceiptReading, PairReceiptReading]>
): Promise<{
  releasedAt: number;
  readSetup: ConversationReadSetup;
  observations: {
    selected: PairReceiptReading["observation"];
    control: PairReceiptReading["observation"];
  };
  applications: [PaintedApplication, PaintedApplication];
  evidence: [NativePaintEvidence, NativePaintEvidence];
  states: [NativePaintResult["state"], NativePaintResult["state"]];
}> {
  if (readStart === "quiescent") await settleConversationReads(pair, key);
  const rum = await pair.stages.run(`${key}/rum-state`, () =>
    Promise.all(pair.pages.map((page) => readRumState(page)))
  );
  await pair.pause();
  try {
    const baseline = await pair.frame();
    const releaseFrame = pair.index();
    const releasedAt = Date.now();
    const activity = pair.readActivity();
    const readSetup: ConversationReadSetup = {
      readStart,
      minimumIntervalMs: MIN_REFETCH_INTERVAL_MS,
      checkedAt: releasedAt,
      selected: activity[0],
      control: activity[1],
      press: pair.pressSetup,
      rum: { selected: rum[0], control: rum[1] },
    };
    pair.stages.observe("conversation-read-setup", readSetup);
    if (
      readStart === "quiescent" &&
      (activity.some((side) => side.inFlight !== 0) ||
        refetchIntervalWaitMs(
          activity.map((side) => side.lastObservedAt),
          releasedAt,
          MIN_REFETCH_INTERVAL_MS
        ) !== 0)
    )
      throw new Error(
        `comparative proof unavailable: conversation read restarted during baseline capture: ${JSON.stringify(readSetup)}`
      );
    const released = Promise.resolve(release(releasedAt));
    const frames: [NativePaintFrame[], NativePaintFrame[]] = [[], []];
    const samples: [NativePaintResult[], NativePaintResult[]] = [[baseline[0]], [baseline[1]]];
    const first: [NativePaintResult | null, NativePaintResult | null] = [null, null];
    let latest = baseline;
    const deadline = releasedAt + 15_000;
    while (Date.now() < deadline && first.some((value) => value === null)) {
      const wait =
        releasedAt + (pair.index() - releaseFrame + 1) * PAINT_FRAME_INTERVAL_MS - Date.now();
      if (wait > 0) await new Promise((resolve) => setTimeout(resolve, wait));
      latest = await pair.frame();
      for (const side of [0, 1] as const) {
        const result = latest[side];
        result.frame.index -= releaseFrame;
        frames[side].push(result.frame);
        samples[side].push(result);
        if (result.frame.witness && first[side] === null) first[side] = result;
      }
    }
    await pair.stages.run(`${key}/delivery-completed`, () => released, 5_000);
    const receipts = await readReceipts(releasedAt);
    const verified = new Map<NativePaintResult, PaintImage>();
    await pair.stages.run(
      `${key}/verify-all-native-PNGs`,
      async () => {
        for (const side of [0, 1] as const)
          for (const [index, sample] of samples[side].entries())
            await writeFile(
              info.outputPath(
                `${key}-${side}-${index === 0 ? "baseline" : `frame-${sample.frame.index}`}.png`
              ),
              sample.png
            );
        await writeFile(
          info.outputPath(`${key}-native-samples.json`),
          JSON.stringify(
            {
              status: "unverified",
              sides: samples.map((side) => side.map((sample) => sample.frame)),
            },
            null,
            2
          )
        );
        for (const side of [0, 1] as const)
          for (const sample of samples[side]) {
            const image = verifyPaintWitnessPNG(sample.png, sample.frame.witness);
            if (sample === baseline[side] || sample === first[side]) verified.set(sample, image);
          }
        await writeFile(
          info.outputPath(`${key}-native-samples.json`),
          JSON.stringify(
            {
              status: "verified",
              sides: samples.map((side) => side.map((sample) => sample.frame)),
            },
            null,
            2
          )
        );
      },
      30_000
    );
    const imageOf = (sample: NativePaintResult) => {
      const image = verified.get(sample);
      if (image === undefined)
        throw new Error("comparative proof unavailable: missing verified native image");
      return image;
    };
    const applications = [0, 1].map(
      (side): PaintedApplication => ({
        releasedAt,
        releaseFrame: 0,
        receipt: receipts[side].receipt,
        receiptFrame: browserReceiptFrame(receipts[side].receipt, frames[side]),
        contentAt: latest[side].state.contentAt,
        paintedAt: first[side]?.frame.completedAt ?? null,
        paintedFrame: first[side]?.frame.index ?? null,
        framePeriodMs: PAINT_FRAME_INTERVAL_MS,
        focusVisible: first[side]?.state.rect !== null && first[side] !== null,
      })
    ) as [PaintedApplication, PaintedApplication];
    const evidence = await Promise.all(
      ([0, 1] as const).map(async (side) => ({
        baselineWitness: baseline[side].frame.witness,
        verifiedFrames: samples[side].length,
        frames: frames[side],
        crop:
          first[side] === null
            ? null
            : await savePaintCrop(
                info,
                `${key}-${side}`,
                { image: imageOf(baseline[side]) },
                { image: imageOf(first[side]), state: first[side].state }
              ),
      }))
    );
    return {
      releasedAt,
      readSetup,
      observations: {
        selected: receipts[0].observation,
        control: receipts[1].observation,
      },
      applications,
      evidence: evidence as [(typeof evidence)[number], (typeof evidence)[number]],
      states: [latest[0].state, latest[1].state],
    };
  } finally {
    pair.resume();
  }
}
