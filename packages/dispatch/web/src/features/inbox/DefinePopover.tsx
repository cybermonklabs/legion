import { Popover, PopoverPopup, SPACE_SCALE } from "@legion/design";
import { boxInSight } from "@legion/design/components/focus-place";
import { useTooltips } from "@legion/design/components/surface";
import {
  borderDefault,
  card,
  linkHoverText,
  linkText,
  skeletonBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "@legion/design/theme/shell-classes";
import { rangeBoxOutsideFolds } from "@legion/proof-editor/fold-anchor";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import type { Definition } from "../../api/types";
import { pageHairBg, pageHairBorder, pagePaperBg } from "../../theme/classes";
import {
  liveDotBg,
  pageInkText,
  pageMutedText,
  pageQuietText,
  pageSegmentDoneBg,
} from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import {
  buildReferencePath,
  type DispatchReferenceRoute,
  type PagedReferenceRoute,
  parseNodeReference,
  shortForm,
} from "../refs/routes";
import type { DefinitionPlace } from "./ask-rewrite";
import { citationLabel } from "./citation-label";
import { runningDefine } from "./define-write";

/**
 * Each colour the popover draws inside `NoTooltips`, the new issue page's, by the role its colour
 * has on today's pages: the popover is the page's paper inside its hairline rule, with a hairline
 * over the agent's answer; the meaning, the agent's answer and the line that says the words are
 * being defined are the muted grey, what qualifies them - the agent's name, why Dispatch could not
 * define the words, the dots while the agent is asked - the quiet grey, a link the ink with its
 * underline, and the lines drawn while the words are defined the hairline grey. The agent's dot, a
 * mark that draws no words, is the running mark `AgentName` draws there (`pageSegmentDoneBg`). A
 * link's words, a reason and an answer are values there, which break anywhere inside the
 * popover's width.
 */
const ON_PAGE = {
  agentRule: pageHairBorder,
  frame: `${pageHairBorder} ${pagePaperBg}`,
  link: `${pageInkText} underline max-w-full [overflow-wrap:anywhere]`,
  prose: `${pageMutedText} max-w-full [overflow-wrap:anywhere]`,
  quiet: pageQuietText,
  skeleton: pageHairBg,
} as const;

/** How often the popover reads the definition again while the agent's answer is on its way, and
 *  for how long at most: the side question waits 60 seconds for its answer (`agent.until`). */
const AGENT_POLL_MS = 1_000;
const AGENT_WAIT_MS = 60_000;
const WIDTH = 340;
const GAP = SPACE_SCALE[2];
/** A selection that starts this close to its column's left edge opens the popover on that edge,
 *  so no sliver of the text it covers shows to its left. */
const SNAP = 120;

/** Where a selection stands: its words, a copy of its range, which stays on those words when the
 *  reader selects others, its box, and the box of the text column it is in (the root's content
 *  box, inside its padding and border), the boxes in viewport coordinates. What a fold hides in
 *  the range is measured at its fold (`rangeBoxOutsideFolds`). */
export interface SelectedWords {
  words: string;
  range: Range;
  rect: DOMRect;
  column: { left: number; right: number };
}

/** The elements a line of a document's text ends at: a selection of the page reads a line
 *  between the text of two of them. */
const TEXT_BLOCKS = "p, pre, h1, h2, h3, h4, h5, h6, li, td, th, div, section, article, blockquote";

/**
 * The text of `range` as a reader reads it: what the page draws of it, with a line between the
 * text of two blocks and at each line break, as the page's selection reads its own
 * (`Selection.toString`). A range's own text (`Range.toString`) holds every character under it,
 * text the page draws as nothing - a reference's stored text under the title drawn in its place,
 * the blocks a fold hides - among them, and runs two blocks' text together. It reads from the
 * range's start to its end alone, however large the element both stand in.
 */
function isDrawnTextParent(element: Element | null): boolean {
  if (element === null) return true;
  const view = element.ownerDocument.defaultView;
  const ownStyle = view?.getComputedStyle(element);
  if (ownStyle !== undefined) {
    if (ownStyle.visibility === "hidden" || ownStyle.visibility === "collapse") return false;
  }
  for (let at: Element | null = element; at !== null; at = at.parentElement) {
    const style = at === element ? ownStyle : view?.getComputedStyle(at);
    if (style !== undefined) {
      if (style.display === "none") return false;
      if (style.display === "contents") continue;
    }
    if (typeof at.checkVisibility === "function") {
      return at.checkVisibility({ visibilityProperty: false });
    }
  }
  return true;
}

function rangeText(range: Range): string {
  const {
    commonAncestorContainer: root,
    endContainer,
    endOffset,
    startContainer,
    startOffset,
  } = range;
  const walker = (root.ownerDocument ?? document).createTreeWalker(
    root,
    NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT
  );
  walker.currentNode = startContainer;
  let text = "";
  let block: Element | null = null;
  for (let node: Node | null = startContainer; node !== null; node = walker.nextNode()) {
    if (range.comparePoint(node, 0) > 0) break;
    if (!range.intersectsNode(node)) continue;
    if (node.nodeName === "BR") {
      text += "\n";
      continue;
    }
    const drawnIn = node.parentElement;
    if (node.nodeType !== node.TEXT_NODE || !isDrawnTextParent(drawnIn)) continue;
    const owner = drawnIn?.closest(TEXT_BLOCKS) ?? null;
    if (text !== "" && owner !== block) text += "\n";
    block = owner;
    const characters = node.nodeValue ?? "";
    text += characters.slice(
      node === startContainer ? startOffset : 0,
      node === endContainer ? endOffset : characters.length
    );
  }
  return text;
}

/** The words of `range`, a range under `root`, with where they stand on screen, or null when the
 *  range is empty, holds no words or reaches outside `root`. `text` is the range's text as the
 *  page reads it: a selection of the page gives its own (`selectedWordsIn`), and a range alone -
 *  the one the editor hands its Define, which stays on the words once the page's selection has
 *  left them - is read by `rangeText`. */
export function selectedWordsOf(
  range: Range,
  root: HTMLElement | null,
  text?: string
): SelectedWords | null {
  if (root === null || range.collapsed || !root.contains(range.commonAncestorContainer)) {
    return null;
  }
  const words = (text ?? rangeText(range)).replace(/\s+/g, " ").trim();
  if (words === "") return null;
  const box = root.getBoundingClientRect();
  const style = getComputedStyle(root);
  const inset = (side: "Left" | "Right") =>
    (Number.parseFloat(style[`padding${side}`]) || 0) +
    (Number.parseFloat(style[`border${side}Width`]) || 0);
  return {
    words,
    range: range.cloneRange(),
    rect: rangeBoxOutsideFolds(range),
    column: { left: box.left + inset("Left"), right: box.right - inset("Right") },
  };
}

/** Words selected under `root`, with where they stand on screen, or null when the selection is
 *  empty or reaches outside `root`. */
export function selectedWordsIn(root: HTMLElement | null): SelectedWords | null {
  const selection = window.getSelection();
  if (selection === null || selection.rangeCount === 0 || selection.isCollapsed) return null;
  return selectedWordsOf(selection.getRangeAt(0), root, selection.toString());
}

/** Where the words of `range` stand now, or null once the reader can see none of them: their
 *  box, measured outside folds as the press measured it, is empty (no width and no height, as a
 *  range whose words left the page or collapsed gives), or out of the reader's sight
 *  (`boxInSight`). */
function shownBox(range: Range): DOMRect | null {
  const box = rangeBoxOutsideFolds(range);
  if (box.width === 0 && box.height === 0) return null;
  return boxInSight(box, range.commonAncestorContainer);
}

/** Whether the asking session's answer may still come: its side question waits, and its time
 *  (`until`, else 60 seconds from the press) has not passed by more than one more read. */
function agentAnswerDue(definition: Definition | undefined, pressedAt: number): boolean {
  if (definition?.agent.state !== "waiting") return false;
  const until = definition.agent.until;
  const deadline = until === undefined ? pressedAt + AGENT_WAIT_MS : Date.parse(until);
  return Date.now() <= deadline + AGENT_POLL_MS;
}

/** What the Define a press shows came to: Dispatch's definition, or why there is none. */
type Answered =
  | { readonly press: DOMRect; readonly definition: Definition; readonly failure?: undefined }
  | { readonly press: DOMRect; readonly definition?: undefined; readonly failure: string };

/** The text of a document a citation names, with its blocks: an issue's spec by the issue's
 *  document, or another document of the issue by its slug. Undefined for any other place. */
async function citedText(route: DispatchReferenceRoute) {
  if (route.kind === "spec") {
    const issue = await api.getIssue(route.key);
    return api.getArtifactTextWithBlocks(issue.primary_artifact_id);
  }
  if (route.kind === "artifact" && "key" in route) {
    return api.getIssueArtifactTextWithBlocks(route.key, route.slug);
  }
  return undefined;
}

/** How Define's citation reads: the document, then the block it cites by what
 *  the block carries (`citationLabel`), "PANE-5 spec · R3"; the document alone where the
 *  citation names no block, and the reference's own short form until the document is read. */
function useCitationName(route: PagedReferenceRoute): string {
  const blockId = "block" in route ? route.block?.id : undefined;
  const text = useQuery({
    enabled: blockId !== undefined && (route.kind === "spec" || route.kind === "artifact"),
    queryFn: () => citedText(route),
    queryKey: ["define-citation", buildReferencePath(route)],
  }).data;
  const document = shortForm({ ...route, block: undefined } as DispatchReferenceRoute);
  if (blockId === undefined) return document;
  if (text === undefined) return shortForm(route);
  return `${document} · ${citationLabel(text.markdown, text.blocks ?? [], blockId)}`;
}

/** A link of the record to the place that defines the words: a `dispatch://` reference opens
 *  that place in the app, named as `useCitationName` names it; a web address opens in a tab of
 *  its own, and anything else is no link, a person's reference among them, since no page shows
 *  a person. */
function DefinitionLink({ href, onFollow }: { href: string; onFollow: () => void }): ReactNode {
  const route = parseNodeReference(href);
  return route === undefined || route.kind === "person" ? (
    <WebDefinitionLink href={href} />
  ) : (
    <ReferenceDefinitionLink onFollow={onFollow} route={route} />
  );
}

const definitionLinkShape = "mt-2 mr-3 inline-block type-meta font-medium";

function ReferenceDefinitionLink({
  route,
  onFollow,
}: {
  route: PagedReferenceRoute;
  onFollow: () => void;
}): ReactNode {
  const tooltips = useTooltips();
  const name = useCitationName(route);
  return (
    <Link
      className={`${definitionLinkShape} ${tooltips ? `${linkText} ${linkHoverText}` : ON_PAGE.link}`}
      onClick={onFollow}
      to={buildReferencePath(route)}
    >
      {name} →
    </Link>
  );
}

function WebDefinitionLink({ href }: { href: string }): ReactNode {
  const tooltips = useTooltips();
  if (!/^https?:\/\//.test(href)) return null;
  return (
    <a
      className={`${definitionLinkShape} ${tooltips ? `${linkText} ${linkHoverText}` : ON_PAGE.link}`}
      href={href}
      rel="noreferrer"
      target="_blank"
    >
      {href} →
    </a>
  );
}

/**
 * Define's answer, beside the selected words: what they mean where they stand, read from
 * Dispatch's record (`POST /api/v1/definitions`), with a link to the place in the documents that
 * defines them, and below it, for words in an ask, the asking agent's own answer under its name
 * once it comes (`GET /api/v1/definitions/{id}`, read again while it may). The agent's name is the
 * one label: it tells the agent's words from the record's.
 *
 * Each press of Define is one Define (a new `rect`, the selection's box as it was pressed), which
 * Dispatch records as the reader's question about those words, but for a press of the same words
 * in the same place while a Define of them is still out: the popover shows that Define, and sends
 * nothing of its own (`runningDefine`). A Define is a write of the page's store that no list of
 * pending changes names, and it ends within `DEFINE_BOUND_MS` of its press, with the definition
 * or with why there is none; closing the popover does not end it. Until then the popover says the
 * words are being defined. The popover takes no focus, so the selection stays drawn under it,
 * and it closes on Escape and on a press anywhere outside it. While the page scrolls it follows
 * the words, and it closes once they are scrolled out of view (`shownBox`).
 */
export function DefinePopover({
  column,
  container,
  onClose,
  place,
  range,
  rect,
  retryKey,
  words,
}: {
  /** The text column the words are in: the popover keeps inside it where it can. */
  column: SelectedWords["column"];
  /** The modal layer that hosts this document's bar, without changing its React context. */
  container?: HTMLElement;
  onClose: () => void;
  place: DefinitionPlace;
  /** The selection's range when Define was pressed: where the words stand as the page scrolls. */
  range: Range;
  /** The selection's box when Define was pressed, in viewport coordinates: the press itself, and
   *  the box the popover is first placed beside. */
  rect: DOMRect;
  /** The key that opens Define where this popover was opened (`d`, or the editor's own key in an
   *  editable document), which a failed definition names to try again. */
  retryKey: string;
  words: string;
}): ReactNode {
  const panelRef = useRef<HTMLDivElement>(null);
  const agentText = useAgentText();
  const client = useQueryClient();
  const latest = useRef({ place, words });
  latest.current = { place, words };
  // When the Define shown was pressed, and what it came to: nothing while it is out.
  const [pressedAt, setPressedAt] = useState(() => Date.now());
  const [answered, setAnswered] = useState<Answered | undefined>(undefined);
  // One Define for each press: the press is what draws a new box. A press of words a Define of
  // which is still out shows that one, and so does a render of the same press - React's second
  // run of an effect in development among them - and the popover opened again on them.
  useEffect(() => {
    const { place: where, words: defined } = latest.current;
    const running = runningDefine(client, where, defined);
    let shown = true;
    setPressedAt(running.pressedAt);
    running.definition.then(
      (definition) => {
        if (shown) setAnswered({ definition, press: rect });
      },
      (error: unknown) => {
        if (!shown) return;
        setAnswered({
          failure: error instanceof Error ? error.message : String(error),
          press: rect,
        });
      }
    );
    return () => {
      shown = false;
    };
  }, [client, rect]);
  const answer = answered?.press === rect ? answered : undefined;
  const first = answer?.definition;
  const later = useQuery({
    enabled: first !== undefined && agentAnswerDue(first, pressedAt),
    queryKey: ["definition", first?.id],
    queryFn: () => api.getDefinition(first?.id ?? ""),
    refetchInterval: (query) =>
      agentAnswerDue(query.state.data ?? first, pressedAt) ? AGENT_POLL_MS : false,
  });
  const definition = later.data !== undefined && later.data.id === first?.id ? later.data : first;
  const meaning = definition?.definitions?.[0];
  const agent = definition?.agent;
  const agentShown =
    agent?.session !== undefined &&
    (agent.state === "answered" || agentAnswerDue(definition, pressedAt));

  // Where the words stood at the last scroll that left them in view, with the press they were
  // scrolled after: the popover stands beside them there, and a new press places it from its
  // own box again.
  const [scrolled, setScrolled] = useState<{ box: DOMRect; press: DOMRect } | null>(null);
  const at = scrolled?.press === rect ? scrolled.box : rect;
  const [position, setPosition] = useState({ left: rect.left, top: rect.bottom + GAP });
  useLayoutEffect(() => {
    const height = panelRef.current?.offsetHeight ?? 0;
    const width = Math.min(WIDTH, window.innerWidth - 32);
    // Inside the words' own column where it is wide enough, else inside the page's 16 px gutter.
    const low = Math.max(16, column.left);
    const high = Math.min(window.innerWidth - 16, column.right) - width;
    const left =
      high < low
        ? Math.max(16, Math.min(at.left, window.innerWidth - width - 16))
        : at.left - low < SNAP
          ? low
          : Math.min(at.left, high);
    const below = at.bottom + GAP;
    const top =
      below + height > window.innerHeight - 8 && at.top - GAP - height >= 8
        ? at.top - GAP - height
        : below;
    setPosition((current) =>
      current.left === left && current.top === top ? current : { left, top }
    );
  });
  const anchor = useMemo(
    () => ({ getBoundingClientRect: () => new DOMRect(position.left, position.top, 0, 0) }),
    [position.left, position.top]
  );

  const close = useRef(onClose);
  close.current = onClose;
  // A scroll outside the popover moves the words, the reader's scroll or one the page makes by
  // itself, as when an image above them loads or fails to: the popover follows them while the
  // reader can still see them.
  useEffect(() => {
    const onScroll = (event: Event) => {
      if (event.target instanceof Node && panelRef.current?.contains(event.target)) return;
      const box = shownBox(range);
      if (box === null) close.current();
      else setScrolled({ box, press: rect });
    };
    window.addEventListener("scroll", onScroll, true);
    return () => window.removeEventListener("scroll", onScroll, true);
  }, [range, rect]);

  const tooltips = useTooltips();
  const prose = `type-prose ${tooltips ? textSecondaryOnSurface : ON_PAGE.prose}`;
  const failure =
    definition === undefined
      ? answer?.failure
      : meaning === undefined
        ? definition.failure
        : undefined;
  const defining = `Defining “${words}”…`;
  return (
    <Popover
      open
      restoreFocusTo={() => false}
      onOpenChange={(next) => {
        if (!next) onClose();
      }}
    >
      <PopoverPopup
        aria-label={`What “${words}” means`}
        anchor={anchor}
        align="start"
        container={container}
        side="bottom"
        sideOffset={0}
        keepFocus
        closeOnOutsidePointerDown
        className={`rounded-card border p-3 shadow-lg ${tooltips ? `${card} ${borderDefault}` : ON_PAGE.frame}`}
        data-define-popover=""
        ref={panelRef}
        style={{ width: Math.min(WIDTH, window.innerWidth - SPACE_SCALE[8]) }}
      >
        {definition === undefined ? (
          failure !== undefined ? (
            <p className={prose}>
              Dispatch could not define these words. Press {retryKey} to try again.
            </p>
          ) : (
            <div aria-label={defining} className="space-y-2 py-1" role="status">
              <p className={prose}>{defining}</p>
              <div
                className={`h-3 w-full animate-pulse rounded-control ${tooltips ? skeletonBg : ON_PAGE.skeleton}`}
              />
              <div
                className={`h-3 w-4/5 animate-pulse rounded-control ${tooltips ? skeletonBg : ON_PAGE.skeleton}`}
              />
            </div>
          )
        ) : meaning === undefined ? (
          // The record's half gave no meaning (`failure` says why); the agent's may still come.
          <p className={prose}>Dispatch could not define these words.</p>
        ) : (
          <>
            <p className={prose}>{meaning.meaning}</p>
            {(meaning.links ?? []).map((href) => (
              <DefinitionLink href={href} key={href} onFollow={onClose} />
            ))}
          </>
        )}
        {failure === undefined ? null : (
          <p
            className={`mt-1 max-w-full type-meta [overflow-wrap:anywhere] ${tooltips ? textMutedOnSurface : ON_PAGE.quiet}`}
          >
            {failure}
          </p>
        )}
        {!agentShown || agent?.session === undefined ? null : (
          <div
            className={`mt-3 border-t pt-3 ${tooltips ? borderDefault : ON_PAGE.agentRule}`}
            data-define-agent={agent.state}
          >
            {/* The agent's name is the one label: it tells its words from the record's. Inside
              `NoTooltips` it is the page's name of the session - An agent for one nothing names -
              and a value, which breaks anywhere beside its dot. */}
            <p
              className={`flex items-center gap-2 type-meta font-medium ${tooltips ? textMutedOnSurface : ON_PAGE.quiet}`}
            >
              <span
                aria-hidden="true"
                className={`size-1.5 shrink-0 rounded-full ${tooltips ? liveDotBg : pageSegmentDoneBg}`}
              />
              {tooltips ? (
                agentText.sessionShown(agent.session, undefined)
              ) : (
                <span className="min-w-0 [overflow-wrap:anywhere]">
                  {agentText.sessionShown(agent.session, undefined)}
                </span>
              )}
            </p>
            {agent.state === "answered" ? (
              // The session's answer in its own words, as the characters it gave: the reading
              // list's `define-agent-answer`.
              <p className={`mt-1 ${prose}`}>{agent.answer}</p>
            ) : (
              <span aria-label="Asking the agent" className="mt-2 flex gap-1" role="status">
                {[0, 200, 400].map((delay) => (
                  <span
                    className={`size-1.5 animate-pulse rounded-full bg-current ${tooltips ? textMutedOnSurface : ON_PAGE.quiet}`}
                    key={delay}
                    style={{ animationDelay: `${delay}ms` }}
                  />
                ))}
              </span>
            )}
          </div>
        )}
      </PopoverPopup>
    </Popover>
  );
}
