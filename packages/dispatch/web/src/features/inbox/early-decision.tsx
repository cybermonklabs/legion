import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";
import type { DocumentJSON, ProseMirrorNode } from "@legion/proof-editor/display";
import { hashKey, type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type Dispatch,
  type ReactNode,
  type SetStateAction,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { createPortal } from "react-dom";

import { api } from "../../api/client";
import { artifactTextWithBlocksQuery, askThreadQuery } from "../../api/queries";
import { owesRefresh, subscribeHeardRefreshes } from "../../api/query-refresh";
import type { Ask, AskRead, AskWithTrees } from "../../api/types";
import { InboxOpenPaintScope, useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_BODY_ATTRIBUTE } from "../../lib/timing-contract";
import { dangerText } from "../../theme/shell-classes";
import { BlockInstructionsSlot } from "../ask-body/RewriteInstructionsBox";
import {
  type AskBlockFooterHost,
  type PlacedAskBlock,
  samePlacedBlock,
} from "../doc/ask-block-footer";
import { askBlockFacts, servedAskOfBlock } from "../doc/typed-block-drawing";
import { tagHolders } from "../refs/MarkdownBody";
import { loadedEngine } from "../refs/markdown-engine";
import type { DocumentOwner as ProjectDocument } from "../refs/routes";
import { hasPendingAskThreadInvalidation } from "./ask-thread-freshness";
import { decisionReadinessQuery, readinessNode, retirementOf } from "./decision-readiness";
import { footerReleases, moveThreadHost, ThreadHost } from "./early-thread";
import type { InboxOpenTiming } from "./inbox-open-timing";
import { blockElement, sectionHeadingId } from "./pane-geometry";

export interface PaneDecision {
  readonly ask: Ask & Pick<AskWithTrees, "question_tree">;
  readonly initialThread: AskRead | undefined;
  readonly open: InboxOpenTiming | undefined;
  readonly owner: ProjectDocument | undefined;
}

type EarlyDecision =
  | { readonly kind: "ended" }
  | { readonly kind: "unreadable" }
  | { readonly kind: "waiting" }
  | ({ readonly kind: "ready"; readonly retired: boolean } & PlacedAskBlock);

function earlyDecisionOf(
  readiness: BlockReadiness | undefined,
  failed: boolean,
  retiredOnFailure: boolean | undefined,
  ownerRead: boolean,
  isClosed: boolean,
  { ask, artifactId, blockId }: { ask: Ask; artifactId: string; blockId: string }
): EarlyDecision {
  if (readiness === undefined) {
    if (!failed || retiredOnFailure === undefined) return { kind: "waiting" };
    return { kind: retiredOnFailure ? "unreadable" : "ended" };
  }
  const retirement = retirementOf(readiness);
  if (readiness.admission.state === "refused" && retirement === undefined) return { kind: "ended" };
  const node = readinessNode(readiness);
  if (node === undefined) return { kind: retirement === undefined ? "ended" : "unreadable" };
  if (retirement === "unknown") return { kind: "unreadable" };
  if (!ownerRead) return { kind: "waiting" };
  const served = servedAskOfBlock(
    [ask],
    { asks: readiness.ask === null ? [] : [readiness.ask], markdown: "" },
    artifactId,
    blockId
  );
  return {
    facts: askBlockFacts(node, served),
    kind: "ready",
    readOnly: isClosed || (retirement ?? readiness.admission.state) === "read_only",
    retired: retirement !== undefined,
    rowResolution: isClosed,
  };
}

function useSupersededAnswer(queryKey: QueryKey): boolean {
  const client = useQueryClient();
  const hash = hashKey(queryKey);
  const store = useMemo(() => {
    const cache = client.getQueryCache();
    return {
      read: () => {
        const query = cache.get(hash);
        if (query?.state.data === undefined) return false;
        return query.state.isInvalidated || owesRefresh(client, query);
      },
      subscribe: (changed: () => void) => {
        const stopHearing = subscribeHeardRefreshes(client, hash, changed);
        const stopWatching = cache.subscribe((event) => {
          if (event.type === "updated" && event.query.queryHash === hash) changed();
        });
        return () => {
          stopHearing();
          stopWatching();
        };
      },
    };
  }, [client, hash]);
  return useSyncExternalStore(store.subscribe, store.read);
}

export function BlockContent({ node }: { node: ProseMirrorNode }): ReactNode {
  const identifier = useInboxOpenElementTiming();
  const root = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = root.current;
    const engine = loadedEngine();
    if (element === null || engine === undefined) return;
    const drawn = engine.drawDisplayTree(engine.schema.topNodeType.create(null, node), {
      schema: engine.schema,
      serializer: engine.serializer,
    });
    const blocks = [...(drawn.querySelector("[data-proof-block-content]")?.childNodes ?? [])];
    for (const block of blocks) tagHolders(block, identifier);
    element.replaceChildren(...blocks);
  }, [identifier, node]);
  return (
    <div
      className="dispatch-markdown mt-2"
      ref={root}
      {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: identifier === undefined ? undefined : "" }}
    />
  );
}

const WAITING_STYLE = {
  "contain-intrinsic-block-size": "auto 1lh",
  "content-visibility": "auto",
  "overflow-clip-margin": "8px",
} as const;

function stopWaiting(block: HTMLElement): void {
  for (const property of Object.keys(WAITING_STYLE)) block.style.removeProperty(property);
  block.removeEventListener("contentvisibilityautostatechange", stopWaitingOnceDrawn);
}

function stopWaitingOnceDrawn(event: Event): void {
  const drawn = (event as Event & { readonly skipped?: boolean }).skipped === false;
  if (drawn && event.currentTarget instanceof HTMLElement) stopWaiting(event.currentTarget);
}

function waitForView(root: HTMLElement, block: HTMLElement, blockId: string): void {
  const topLevel = (element: HTMLElement): HTMLElement => {
    let top = element;
    while (top.parentElement !== null && top.parentElement !== root) top = top.parentElement;
    return top;
  };
  const waiting = (from: Element | null, step: (each: Element) => Element | null) => {
    const blocks: HTMLElement[] = [];
    for (let each = from; each !== null; each = step(each)) {
      if (
        each instanceof HTMLElement &&
        !each.matches("pre") &&
        each.querySelector("pre") === null
      ) {
        for (const [property, value] of Object.entries(WAITING_STYLE)) {
          each.style.setProperty(property, value);
        }
        each.addEventListener("contentvisibilityautostatechange", stopWaitingOnceDrawn);
        blocks.push(each);
      }
    }
    return blocks;
  };
  const placed = topLevel(block);
  const headingId = sectionHeadingId(root, blockId);
  const heading = headingId === undefined ? null : blockElement(root, headingId);
  const sides = [
    {
      blocks: waiting(placed.nextElementSibling, (each) => each.nextElementSibling),
      near: 0,
      span: (last: HTMLElement) =>
        last.getBoundingClientRect().bottom - placed.getBoundingClientRect().bottom,
    },
  ];
  if (heading !== null) {
    sides.push({
      blocks: waiting(
        topLevel(heading).previousElementSibling,
        (each) => each.previousElementSibling
      ),
      near: 0,
      span: (last: HTMLElement) =>
        heading.getBoundingClientRect().top - last.getBoundingClientRect().top,
    });
  }
  const room = 4 * window.innerHeight;
  for (let batch = 4, open = sides; open.length > 0; batch *= 2) {
    for (const side of open) {
      const end = Math.min(side.blocks.length, side.near + batch);
      for (const each of side.blocks.slice(side.near, end)) stopWaiting(each);
      side.near = end;
    }
    open = open.filter(
      (side) => side.near < side.blocks.length && side.span(side.blocks[side.near - 1]) < room
    );
  }
}

export function RetiredContext({
  artifactId,
  blockId,
  holdQuestion,
  hold,
  item,
}: {
  artifactId: string;
  blockId: string;
  holdQuestion: (target: HTMLElement) => (() => void) | undefined;
  hold: (target: HTMLElement) => (() => void) | undefined;
  item: string;
}): ReactNode {
  const text = useQuery(artifactTextWithBlocksQuery(artifactId));
  const root = useRef<HTMLDivElement>(null);
  const [slots, setSlots] = useState<
    | { readonly footer: HTMLElement; readonly header: HTMLElement }
    | "missing"
    | "undrawable"
    | undefined
  >(undefined);
  useLayoutEffect(() => {
    const element = root.current;
    const engine = loadedEngine();
    const answer = text.data;
    if (element === null || engine === undefined || answer === undefined) return;
    const tree = answer.markdown_tree as DocumentJSON | undefined;
    let drawn: DocumentFragment | undefined;
    try {
      drawn =
        tree === undefined
          ? undefined
          : engine.drawDisplayTree(tree, {
              blockIds: answer.blocks?.map((block) => block.id),
              schema: engine.schema,
              serializer: engine.serializer,
            });
    } catch {
      element.replaceChildren();
      setSlots("undrawable");
      return;
    }
    element.replaceChildren(...(drawn === undefined ? [] : [drawn]));
    const block = blockElement(element, blockId);
    const headerSlot = block?.querySelector<HTMLElement>("[data-dispatch-ask-header]") ?? null;
    const footerSlot = block?.querySelector<HTMLElement>("[data-dispatch-ask-footer]") ?? null;
    if (block === null || headerSlot === null || footerSlot === null) {
      setSlots("missing");
      return;
    }
    block.setAttribute("data-inbox-decision", item);
    block.querySelector<HTMLElement>("[data-proof-block-content]")?.setAttribute("hidden", "");
    waitForView(element, block, blockId);
    setSlots({ footer: footerSlot, header: headerSlot });
  }, [blockId, item, text.data]);
  return (
    <div data-inbox-retired-context="">
      {text.isError || slots === "undrawable" ? (
        <p className={`mt-2 text-sm ${dangerText}`}>
          The document's current text could not be read.
        </p>
      ) : null}
      {slots === "missing" ? (
        <p className={`mt-2 text-sm ${dangerText}`}>
          The document's current text holds no such question.
        </p>
      ) : null}
      <div className="dispatch-markdown mt-3" ref={root} />
      {typeof slots === "object"
        ? createPortal(<ThreadHost hold={holdQuestion} />, slots.header)
        : null}
      {typeof slots === "object" ? createPortal(<ThreadHost hold={hold} />, slots.footer) : null}
    </div>
  );
}

interface DecisionFooter {
  readonly blockId: string;
  readonly element: HTMLElement;
  readonly host: AskBlockFooterHost;
  readonly report: (own: ReactNode, instructions: HTMLElement | null) => void;
  readonly subscribe: (listener: () => void) => () => void;
}

const reportedFooters = new WeakMap<DecisionFooter, ReactNode>();
const reportedSlots = new WeakMap<DecisionFooter, HTMLElement | null>();

function createDecisionFooter(
  askId: string,
  blockId: string,
  release: (askId: string, footer: DecisionFooter) => void
): DecisionFooter {
  const element = window.document.createElement("div");
  const listeners = new Set<() => void>();
  const report = (next: ReactNode, instructions: HTMLElement | null) => {
    reportedFooters.set(footer, next);
    reportedSlots.set(footer, instructions);
    for (const listener of listeners) listener();
  };
  const hold = (target: HTMLElement) => {
    moveThreadHost(element, target);
    return () =>
      queueMicrotask(() => {
        if (!element.isConnected) release(askId, footer);
      });
  };
  const footer: DecisionFooter = {
    blockId,
    element,
    host: { hold, onPlaced: (_block, next, instructions) => report(next, instructions) },
    report,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
  footerReleases.set(element, () => release(askId, footer));
  return footer;
}

export function DecisionFooterPortal({
  children,
  footer,
  item,
}: {
  children?: ReactNode;
  footer: DecisionFooter;
  item: string | undefined;
}): ReactNode {
  const own = useSyncExternalStore(footer.subscribe, () => reportedFooters.get(footer));
  return createPortal(
    <InboxOpenPaintScope threadId={item}>
      <div data-inbox-decision-footer={item}>
        <BlockInstructionsSlot.Provider value={reportedSlots.get(footer) ?? null}>
          {children ?? own}
        </BlockInstructionsSlot.Provider>
      </div>
    </InboxOpenPaintScope>,
    footer.element
  );
}

interface KeptFooters {
  readonly artifactId: string | undefined;
  readonly footers: ReadonlyMap<string, DecisionFooter>;
}

interface PlacedFooterBlock {
  readonly block: PlacedAskBlock;
  readonly item: string;
}

interface DecisionFooters {
  readonly currentFooter: DecisionFooter | undefined;
  readonly kept: KeptFooters;
  readonly keptFooter: DecisionFooter | undefined;
  readonly placedBlock: PlacedFooterBlock | undefined;
  readonly setKept: Dispatch<SetStateAction<KeptFooters>>;
  readonly setPlacedBlock: Dispatch<SetStateAction<PlacedFooterBlock | undefined>>;
}

export function useDecisionFooters(
  decision: PaneDecision | undefined,
  item: string,
  blockId: string
): DecisionFooters {
  const [placedBlock, setPlacedBlock] = useState<PlacedFooterBlock | undefined>(undefined);
  const [earlyFooter, setEarlyFooter] = useState<
    { readonly footer: DecisionFooter; readonly item: string } | undefined
  >(undefined);
  const [kept, setKept] = useState<KeptFooters>({ artifactId: undefined, footers: new Map() });
  const releaseFooter = useCallback((askId: string, footer: DecisionFooter) => {
    setKept((current) => {
      if (current.footers.get(askId) !== footer) return current;
      const footers = new Map(current.footers);
      footers.delete(askId);
      return { artifactId: current.artifactId, footers };
    });
  }, []);
  const keptFooter = decision === undefined ? undefined : kept.footers.get(item);
  if (decision !== undefined && keptFooter === undefined && earlyFooter?.item !== item) {
    setEarlyFooter({ footer: createDecisionFooter(item, blockId, releaseFooter), item });
  }
  const currentFooter =
    decision === undefined
      ? undefined
      : (keptFooter ?? (earlyFooter?.item === item ? earlyFooter.footer : undefined));
  return { currentFooter, kept, keptFooter, placedBlock, setKept, setPlacedBlock };
}

export function useEarlyDecisionReads({
  artifactId,
  blockDrewFirst,
  blockId,
  decision,
  formUndrawn,
  item,
}: {
  artifactId: string;
  blockDrewFirst: boolean;
  blockId: string;
  decision: PaneDecision | undefined;
  formUndrawn: boolean;
  item: string;
}) {
  const readiness = useQuery({
    ...decisionReadinessQuery(artifactId, blockId),
    enabled: decision !== undefined,
  });
  const askThread = useQuery({
    ...askThreadQuery(decision?.ask.id ?? item),
    enabled: false,
    initialData: decision?.initialThread,
  });
  const decisionAsk = decision === undefined ? undefined : (askThread.data?.ask ?? decision.ask);
  const readinessSuperseded = useSupersededAnswer(
    decisionReadinessQuery(artifactId, blockId).queryKey
  );
  const askSuperseded = useSupersededAnswer(askThreadQuery(decision?.ask.id ?? item).queryKey);
  const queryClient = useQueryClient();
  const askPending =
    decision !== undefined &&
    !askThread.isFetchedAfterMount &&
    hasPendingAskThreadInvalidation(queryClient, decision.ask);
  const readinessHeld = formUndrawn && readinessSuperseded;
  const askHeld =
    formUndrawn &&
    (askSuperseded || askPending) &&
    !(askThread.isError && askThread.isFetchedAfterMount);
  const readinessAnswer = readinessHeld || askHeld ? undefined : readiness.data;
  const readsAgain =
    readinessHeld &&
    readiness.data !== undefined &&
    !readiness.isError &&
    readiness.fetchStatus === "idle" &&
    !blockDrewFirst;
  const { refetch } = readiness;
  useEffect(() => {
    if (readsAgain) void refetch({ cancelRefetch: false });
  }, [readsAgain, refetch]);
  const asksAgain =
    askHeld && askThread.data !== undefined && askThread.fetchStatus === "idle" && !blockDrewFirst;
  const { refetch: readAskAgain } = askThread;
  useEffect(() => {
    if (asksAgain) void readAskAgain({ cancelRefetch: false });
  }, [asksAgain, readAskAgain]);
  const roomFree =
    decision !== undefined &&
    readinessAnswer !== undefined &&
    (retirementOf(readinessAnswer) === "writable" ||
      retirementOf(readinessAnswer) === "read_only") &&
    readinessNode(readinessAnswer) !== undefined;
  return { decisionAsk, readiness, readinessAnswer, roomFree };
}

export function useEarlyForm({
  artifactId,
  ask,
  blockId,
  decided,
  isClosed,
  ownerRead,
  readinessAnswer,
  readinessFailed,
}: {
  artifactId: string;
  ask: Ask | undefined;
  blockId: string;
  decided: boolean;
  isClosed: boolean;
  ownerRead: boolean;
  readinessAnswer: BlockReadiness | undefined;
  readinessFailed: boolean;
}): EarlyDecision | undefined {
  const retirementRead = useQuery({
    enabled: decided && readinessFailed,
    queryFn: ({ signal }) => api.artifactRetired(artifactId, signal),
    queryKey: ["artifact", artifactId, "retired"],
  });
  const retiredOnFailure = !readinessFailed
    ? undefined
    : retirementRead.isSuccess
      ? retirementRead.data
      : retirementRead.isError
        ? false
        : undefined;
  return ask === undefined
    ? undefined
    : earlyDecisionOf(readinessAnswer, readinessFailed, retiredOnFailure, ownerRead, isClosed, {
        artifactId,
        ask,
        blockId,
      });
}

export function useFooterOnPlaced(footers: DecisionFooters, item: string) {
  const { currentFooter, setKept, setPlacedBlock } = footers;
  const onPlaced = useMemo(
    () =>
      currentFooter === undefined
        ? undefined
        : (block: PlacedAskBlock, own: ReactNode, instructions: HTMLElement | null) => {
            currentFooter.report(own, instructions);
            setPlacedBlock((current) =>
              current?.item === item && samePlacedBlock(current.block, block)
                ? current
                : { block, item }
            );
            setKept((current) =>
              current.footers.get(item) === currentFooter
                ? current
                : {
                    artifactId: current.artifactId,
                    footers: new Map(current.footers).set(item, currentFooter),
                  }
            );
          },
    [currentFooter, item, setKept, setPlacedBlock]
  );
  return onPlaced;
}
