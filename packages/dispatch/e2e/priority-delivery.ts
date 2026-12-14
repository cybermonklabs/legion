import { isDeepStrictEqual } from "node:util";

import type { Locator, Page } from "@playwright/test";
import type {} from "../web/src/features/doc/editor";

/**
 * What the page and the description's own component take in of a priority's server text, read in
 * the page for `priorityScenario` of `e2e/html-flow-scenarios.ts`.
 *
 * This process's receipt of a read's answer says nothing of when the page used it. The page parses
 * the answer's body itself, and the query client then tells its subscribers through a zero-delay
 * timer (`systemSetTimeoutZero`, `@tanstack/query-core` 5.102.8), which a paused page clock holds.
 * So this records two things the page does, each in the page's own event log
 * (`__htmlFlowEvents`, in the order the page made them) and on the page's clock:
 *
 * - each answer body the page parses that holds the priority (`Response.prototype.json`, which
 *   every read of `web/src/api/client.ts` calls), with the text, reading and exactness it carries;
 * - each change of the props of the `PriorityDescription` that holds the editor, read from React's
 *   committed tree through the hook React keeps for its developer tools
 *   (`__REACT_DEVTOOLS_GLOBAL_HOOK__`). React 19.2.8 calls `onCommitFiberRoot` once a commit has
 *   applied and before that commit's passive effects run - the description's arrival effect among
 *   them - and `onPostCommitFiberRoot` after they ran.
 *
 * Timing A can also record its held PATCH's answer before the caller continues, using the
 * request's idempotency key and the same page-event order. The fetch observer returns the
 * original promise and consumes no response body.
 *
 * These observers leave the original parse and fetch promises unchanged; the React hook only
 * reads. The component is the nearest function component above the
 * `.dispatch-description` box that holds the editor, which only `PriorityDescription` draws, on
 * main as on the repair, and its props are checked for that component's names.
 */

export const CONSUMER_RECEIPT = "PriorityDescription received props";
export const CONSUMER_EFFECTS = "PriorityDescription passive effects ran";
export const PAGE_CONSUMPTION = "page parsed a priorities answer";
export const PRIORITY_WRITE_ANSWER = "page received a priority write answer";

export interface ComponentName {
  /** The function's name, which a minified build shortens. */
  name: string;
  props: string[];
}

/** The props a commit gave `PriorityDescription`, as the component received them. */
export interface ConsumerInput {
  description: unknown;
  descriptionTree: unknown;
  descriptionTreeExact: unknown;
  canWrite: unknown;
  component: ComponentName;
  /** The function component that drew it. */
  caller: ComponentName | null;
  /** Whether the props carry `PriorityDescription`'s names. */
  identified: boolean;
}

interface Logged {
  /** The record's place among this observer's own records. */
  position: number;
  /** The record's place in `__htmlFlowEvents`, or -1 before `observeEditor` made that log. */
  order: number;
  /** The page's clock. */
  at: number;
}
export interface ReceiptRecord extends Logged, ConsumerInput {
  kind: typeof CONSUMER_RECEIPT;
  phase: string;
}
export interface EffectsRecord extends Logged {
  kind: typeof CONSUMER_EFFECTS;
  phase: string;
}
export interface ConsumptionRecord extends Logged {
  kind: typeof PAGE_CONSUMPTION;
  text: unknown;
  tree: unknown;
  exact: unknown;
  status: number;
}
export interface WriteAnswerRecord extends Logged {
  kind: typeof PRIORITY_WRITE_ANSWER;
  key: string | null;
  url: string;
  status: number;
}
export type DeliveryRecord = ReceiptRecord | EffectsRecord | ConsumptionRecord | WriteAnswerRecord;

export interface ConsumerAttachment {
  hook: "installed" | "foreign";
  box: string | null;
  /** Whether calls of the handle's `whenEmptyPreparationEnds` are counted (`savePathCalls`). */
  savePath: "counted" | "unavailable";
  input: ConsumerInput | null;
}

interface DeliveryProbe {
  records: DeliveryRecord[];
  attach(root: Element, handle: Record<string, unknown>): ConsumerAttachment;
  read(): ConsumerInput | null;
  savePathCalls(): number;
}
type ProbeWindow = typeof window & { __htmlFlowDelivery?: DeliveryProbe };

/** Installs the observer before the page's first script, so React finds the hook as it loads and
 *  every parse of an answer goes through the observer. Called before the page opens. */
export async function observePriorityDelivery(
  page: Page,
  priorityId: string,
  observeWriteAnswers = false
): Promise<void> {
  await page.addInitScript(
    ({ id, kinds, writeAnswers }) => {
      type Props = Record<string, unknown>;
      type Fiber = {
        type: unknown;
        stateNode: unknown;
        memoizedProps: Props | null;
        child: Fiber | null;
        sibling: Fiber | null;
      };
      type FiberRoot = { current: Fiber; containerInfo: unknown };
      type Found = { owner: Fiber; caller: Fiber | undefined };
      type Row = {
        description?: unknown;
        description_tree?: unknown;
        description_tree_exact?: unknown;
      };
      const target = window as typeof window & {
        __htmlFlowEvents?: unknown[];
        __htmlFlowRecord?: (event: unknown) => Promise<void>;
        __htmlFlowDelivery?: unknown;
        __REACT_DEVTOOLS_GLOBAL_HOOK__?: unknown;
      };
      const records: Record<string, unknown>[] = [];
      const record = (event: Record<string, unknown>) => {
        const entry = {
          ...event,
          position: records.length,
          order: target.__htmlFlowEvents?.length ?? -1,
        };
        records.push(entry);
        target.__htmlFlowEvents?.push(entry);
        void target.__htmlFlowRecord?.(entry);
      };
      let box: Element | undefined;
      let last: Props | undefined;
      let effectsPending = false;
      let savePathCalls = 0;
      const roots = new Set<FiberRoot>();
      const named = (fiber: Fiber | undefined) =>
        fiber === undefined
          ? null
          : {
              name: typeof fiber.type === "function" ? fiber.type.name : "",
              props: Object.keys(fiber.memoizedProps ?? {}).sort(),
            };
      // The walk starts at the committed root and follows child and sibling links, which hold the
      // committed fibers; a host node's own fiber link may name the previous render's copy.
      const find = (root: FiberRoot): Found | undefined => {
        const container = root.containerInfo;
        if (
          box === undefined ||
          !box.isConnected ||
          !(container instanceof Node) ||
          !container.contains(box)
        )
          return undefined;
        const stack: [Fiber, Fiber | undefined, Fiber | undefined][] = [
          [root.current, undefined, undefined],
        ];
        for (let next = stack.pop(); next !== undefined; next = stack.pop()) {
          const [fiber, owner, caller] = next;
          if (fiber.stateNode === box) return owner === undefined ? undefined : { owner, caller };
          if (fiber.sibling !== null) stack.push([fiber.sibling, owner, caller]);
          if (fiber.child !== null)
            stack.push(
              typeof fiber.type === "function"
                ? [fiber.child, fiber, owner]
                : [fiber.child, owner, caller]
            );
        }
        return undefined;
      };
      const input = ({ owner, caller }: Found) => {
        const props = owner.memoizedProps ?? {};
        return {
          description: props.description,
          descriptionTree: props.descriptionTree,
          descriptionTreeExact: props.descriptionTreeExact,
          canWrite: props.canWrite,
          component: named(owner),
          caller: named(caller),
          identified:
            typeof props.onSave === "function" &&
            typeof props.description === "string" &&
            typeof props.canWrite === "boolean" &&
            typeof props.label === "string" &&
            "descriptionTree" in props &&
            "descriptionTreeExact" in props,
        };
      };
      const watched = ["description", "descriptionTree", "descriptionTreeExact", "canWrite"];
      const remember = (props: Props) => {
        last = Object.fromEntries(watched.map((name) => [name, props[name]]));
      };
      const commit = (root: FiberRoot) => {
        roots.add(root);
        const found = find(root);
        if (found === undefined) return;
        const props = found.owner.memoizedProps ?? {};
        if (last !== undefined && watched.every((name) => props[name] === last?.[name])) return;
        remember(props);
        effectsPending = true;
        record({
          kind: kinds.receipt,
          at: Date.now(),
          phase: "committed, before the commit's passive effects",
          ...input(found),
        });
      };
      const postCommit = (root: FiberRoot) => {
        if (!effectsPending || find(root) === undefined) return;
        effectsPending = false;
        record({
          kind: kinds.effects,
          at: Date.now(),
          phase: "after the commit's passive effects",
        });
      };
      const hook = target.__REACT_DEVTOOLS_GLOBAL_HOOK__ === undefined ? "installed" : "foreign";
      if (hook === "installed") {
        const renderers = new Map<number, unknown>();
        target.__REACT_DEVTOOLS_GLOBAL_HOOK__ = {
          supportsFiber: true,
          renderers,
          inject: (renderer: unknown) => {
            renderers.set(renderers.size + 1, renderer);
            return renderers.size;
          },
          onCommitFiberRoot: (_renderer: number, root: FiberRoot) => commit(root),
          onPostCommitFiberRoot: (_renderer: number, root: FiberRoot) => postCommit(root),
        };
      }
      if (writeAnswers) {
        const originalFetch = window.fetch;
        window.fetch = new Proxy(originalFetch, {
          apply(target, receiver, args: Parameters<typeof originalFetch>) {
            const answer: Promise<Response> = Reflect.apply(target, receiver, args);
            const [resource, init] = args;
            const request = resource instanceof Request ? resource : undefined;
            const url = new URL(request?.url ?? String(resource), window.location.href);
            if (
              (init?.method ?? request?.method ?? "GET").toUpperCase() === "PATCH" &&
              url.pathname === `/api/v1/priorities/${id}`
            ) {
              const key = new Headers(init?.headers ?? request?.headers).get("Idempotency-Key");
              // The fetch's own continuation precedes the caller's body read without mixing clocks.
              void answer.then(
                (response) =>
                  record({
                    kind: kinds.writeAnswer,
                    at: Date.now(),
                    key,
                    url: url.href,
                    status: response.status,
                  }),
                () => undefined
              );
            }
            return answer;
          },
        });
      }
      const parse = Response.prototype.json;
      Response.prototype.json = function (this: Response) {
        const body: Promise<unknown> = parse.call(this);
        const status = this.status;
        void body.then(
          (value) => {
            const rows =
              typeof value === "object" && value !== null && "priorities" in value
                ? value.priorities
                : undefined;
            if (!Array.isArray(rows)) return;
            const row = rows.find(
              (one) => typeof one === "object" && one !== null && "id" in one && one.id === id
            ) as Row | undefined;
            if (row === undefined) return;
            record({
              kind: kinds.consumption,
              at: Date.now(),
              text: row.description,
              tree: row.description_tree,
              exact: row.description_tree_exact,
              status,
            });
          },
          () => undefined
        );
        return body;
      };
      const located = () => [...roots].map(find).find((one) => one !== undefined);
      target.__htmlFlowDelivery = {
        records,
        attach: (root: Element, handle: Record<string, unknown>) => {
          box = root.closest(".dispatch-description") ?? undefined;
          const ends = handle.whenEmptyPreparationEnds;
          // `save` and `write` of `PriorityDescription` ask this before they write; its arrival,
          // access and redraw paths never do, so a count of the calls shows a save path run.
          if (typeof ends === "function")
            Object.assign(handle, {
              whenEmptyPreparationEnds: (...args: unknown[]) => {
                savePathCalls += 1;
                return ends.apply(handle, args);
              },
            });
          const found = located();
          if (found !== undefined) remember(found.owner.memoizedProps ?? {});
          return {
            hook,
            box: box?.className ?? null,
            savePath: typeof ends === "function" ? "counted" : "unavailable",
            input: found === undefined ? null : input(found),
          };
        },
        read: () => {
          const found = located();
          return found === undefined ? null : input(found);
        },
        savePathCalls: () => savePathCalls,
      };
    },
    {
      id: priorityId,
      writeAnswers: observeWriteAnswers,
      kinds: {
        receipt: CONSUMER_RECEIPT,
        effects: CONSUMER_EFFECTS,
        consumption: PAGE_CONSUMPTION,
        writeAnswer: PRIORITY_WRITE_ANSWER,
      },
    }
  );
}

/** Points the observer at the `PriorityDescription` that holds `editor`, and answers the props it
 *  holds now; later records are of changes from them. */
export function attachPriorityConsumer(editor: Locator): Promise<ConsumerAttachment> {
  return editor.evaluate((root) => {
    const handle = window.__dispatchEditorHandles?.get(root);
    if (!handle) throw new Error("the real editor has no test handle");
    const probe = (window as ProbeWindow).__htmlFlowDelivery;
    if (!probe) throw new Error("the delivery observer was not installed before the page loaded");
    return probe.attach(root, handle as unknown as Record<string, unknown>);
  });
}

/** The observer's records from the `from`th on. */
export function deliveryRecords(page: Page, from = 0): Promise<DeliveryRecord[]> {
  return page.evaluate((start) => {
    const probe = (window as ProbeWindow).__htmlFlowDelivery;
    if (!probe) throw new Error("the delivery observer was not installed before the page loaded");
    return probe.records.slice(start);
  }, from);
}

/** The props `PriorityDescription` holds in React's committed tree now. */
export function consumerProps(page: Page): Promise<ConsumerInput | null> {
  return page.evaluate(() => {
    const probe = (window as ProbeWindow).__htmlFlowDelivery;
    if (!probe) throw new Error("the delivery observer was not installed before the page loaded");
    return probe.read();
  });
}

/** How many times the page has asked the editor's `whenEmptyPreparationEnds` since the attach. */
export function savePathCalls(page: Page): Promise<number> {
  return page.evaluate(() => {
    const probe = (window as ProbeWindow).__htmlFlowDelivery;
    if (!probe) throw new Error("the delivery observer was not installed before the page loaded");
    return probe.savePathCalls();
  });
}

export const isReceipt = (record: DeliveryRecord): record is ReceiptRecord =>
  record.kind === CONSUMER_RECEIPT;

export const isConsumption = (record: DeliveryRecord): record is ConsumptionRecord =>
  record.kind === PAGE_CONSUMPTION;

/** Whether the component received the text, reading and exactness the page parsed. */
export function sameInput(input: ConsumerInput, parsed: ConsumptionRecord): boolean {
  return (
    input.description === parsed.text &&
    isDeepStrictEqual(input.descriptionTree ?? null, parsed.tree ?? null) &&
    (input.descriptionTreeExact ?? null) === (parsed.exact ?? null)
  );
}
