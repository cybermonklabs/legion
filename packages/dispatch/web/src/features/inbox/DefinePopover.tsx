import type { Definition } from "@legion/contracts/dispatch-api-v2";
import { rangeBoxOutsideFolds } from "@legion/proof-editor/fold-anchor";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { sameRead } from "../../api/read-purpose";
import { floatLayer } from "../../components/float-layer";
import { boxInSight, focusNoScroll } from "../../components/focus-place";
import { PanelCard } from "../../components/PanelCard";
import { PagePalette, useTooltips } from "../../components/tooltips";
import { type ModelAidPress, useModelAidMark } from "../../lib/model-aid-mark";
import { occurrenceKeys } from "../../lib/occurrence-keys";
import { pageHairBg, pageHairBorder } from "../../theme/classes";
import {
  borderDefault,
  linkHoverText,
  linkText,
  liveDotBg,
  pageInkText,
  pageMutedText,
  pageQuietText,
  pageSegmentDoneBg,
  skeletonBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import {
  buildReferencePath,
  type DispatchReferenceRoute,
  type PagedReferenceRoute,
  pagedRoute,
  parseNodeReference,
  shortForm,
} from "../refs/routes";
import type { DefinitionPlace } from "./ask-rewrite";
import { citationLabel } from "./citation-label";
import { type RunningDefine, runningDefine, useRunningDefineDraft } from "./define-write";

const definePresses = new WeakMap<RunningDefine, ModelAidPress>();

function pressOf(running: RunningDefine): ModelAidPress {
  let press = definePresses.get(running);
  if (press === undefined) {
    press = { at: performance.now() };
    definePresses.set(running, press);
  }
  return press;
}

const ON_PAGE = {
  agentRule: pageHairBorder,
  frame: pageHairBorder,
  link: `${pageInkText} underline max-w-full [overflow-wrap:anywhere]`,
  prose: `${pageMutedText} max-w-full [overflow-wrap:anywhere]`,
  quiet: pageQuietText,
  skeleton: pageHairBg,
} as const;

const AGENT_POLL_MS = 1_000;
const AGENT_WAIT_MS = 60_000;
const WIDTH = 340;
const GAP = 6;
const SNAP = 120;

export interface SelectedWords {
  words: string;
  range: Range;
  rect: DOMRect;
  column: { left: number; right: number };
}

/** The words selected in `root`, or in its question's words where the page draws them outside it
 *  (`question`), or from those words on into `root`; the popover keeps to `root`'s column. */
export function selectedWordsIn(
  root: HTMLElement | null,
  question: HTMLElement | null = null
): SelectedWords | null {
  const selection = window.getSelection();
  if (root === null || selection === null || selection.rangeCount === 0 || selection.isCollapsed)
    return null;
  const range = selection.getRangeAt(0);
  const inside = (node: Node) => root.contains(node) || question?.contains(node) === true;
  if (!inside(range.startContainer) || !inside(range.endContainer)) return null;
  const words = selection.toString().replace(/\s+/g, " ").trim();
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

function shownBox(range: Range): DOMRect | null {
  const box = rangeBoxOutsideFolds(range);
  if (box.width === 0 && box.height === 0) return null;
  return boxInSight(box, range.commonAncestorContainer);
}

function agentAnswerDue(definition: Definition | undefined, pressedAt: number): boolean {
  if (definition?.agent.state !== "waiting") return false;
  const until = definition.agent.until;
  const deadline = until === undefined ? pressedAt + AGENT_WAIT_MS : Date.parse(until);
  return Date.now() <= deadline + AGENT_POLL_MS;
}

type Answered =
  | { readonly press: DOMRect; readonly definition: Definition; readonly failure?: undefined }
  | { readonly press: DOMRect; readonly definition?: undefined; readonly failure: string };

async function citedText(route: DispatchReferenceRoute) {
  if (route.kind === "spec") {
    const same = sameRead();
    const issue = await api.getIssue(route.key, { referenced_by_count: "none" });
    return same(() => api.getArtifactTextWithBlocks(issue.primary_artifact_id));
  }
  if (route.kind === "artifact" && "key" in route) {
    return api.getIssueArtifactTextWithBlocks(route.key, route.slug);
  }
  return undefined;
}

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

function DefinitionLink({ href, onFollow }: { href: string; onFollow: () => void }): ReactNode {
  const route = parseNodeReference(href);
  const paged = route === undefined ? undefined : pagedRoute(route);
  return paged === undefined ? (
    <WebDefinitionLink href={href} />
  ) : (
    <ReferenceDefinitionLink onFollow={onFollow} route={paged} />
  );
}

const definitionLinkShape = "mt-1.5 mr-3 inline-block text-xs font-medium";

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

export function DefinePopover({
  column,
  onClose,
  place,
  range,
  rect,
  retryKey,
  words,
}: {
  column: SelectedWords["column"];
  onClose: () => void;
  place: DefinitionPlace;
  range: Range;
  rect: DOMRect;
  retryKey: string;
  words: string;
}): ReactNode {
  const panelRef = useRef<HTMLDivElement>(null);
  const client = useQueryClient();
  const latest = useRef({ place, words });
  latest.current = { place, words };
  const [pressedAt, setPressedAt] = useState(() => Date.now());
  const [answered, setAnswered] = useState<Answered | undefined>(undefined);
  const [press, setPress] = useState<ModelAidPress | undefined>(undefined);
  const [pending, setPending] = useState<{ run: RunningDefine; press: DOMRect }>();
  useEffect(() => {
    const { place: where, words: defined } = latest.current;
    const running = runningDefine(client, where, defined);
    let shown = true;
    setPressedAt(running.pressedAt);
    setPending({ run: running, press: rect });
    setPress(pressOf(running));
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
  const draft = useRunningDefineDraft(pending?.press === rect ? pending.run : undefined);
  const shownDraft = draft?.filter(({ meaning }) => meaning.trim() !== "");
  const draftKeys = occurrenceKeys(shownDraft ?? [], ({ words }) => words);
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
  const agentText = useAgentText(agent?.session);
  const agentShown =
    agent?.session !== undefined &&
    (agent.state === "answered" || agentAnswerDue(definition, pressedAt));

  const [scrolled, setScrolled] = useState<{ box: DOMRect; press: DOMRect } | null>(null);
  const at = scrolled?.press === rect ? scrolled.box : rect;
  const anchor = useMemo(() => {
    const width = Math.min(WIDTH, window.innerWidth - 32);
    const low = Math.max(16, column.left);
    const high = Math.min(window.innerWidth - 16, column.right) - width;
    const left =
      high < low
        ? Math.max(16, Math.min(at.left, window.innerWidth - width - 16))
        : at.left - low < SNAP
          ? low
          : Math.min(at.left, high);
    const words = new DOMRect(left, at.top, width, at.height);
    return { getBoundingClientRect: () => words };
  }, [at, column.left, column.right]);

  const layer = useMemo(() => floatLayer("define", range.commonAncestorContainer), [range]);

  useLayoutEffect(() => {
    const opener = document.activeElement;
    return () => {
      if (
        opener instanceof HTMLElement &&
        panelRef.current?.contains(document.activeElement) === true
      ) {
        focusNoScroll(opener);
      }
    };
  }, []);

  const close = useRef(onClose);
  close.current = onClose;
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented) return;
      event.preventDefault();
      event.stopPropagation();
      close.current();
    };
    const onPointer = (event: PointerEvent) => {
      if (event.target instanceof Node && panelRef.current?.contains(event.target)) return;
      close.current();
    };
    document.addEventListener("keydown", onKey, true);
    document.addEventListener("pointerdown", onPointer, true);
    return () => {
      document.removeEventListener("keydown", onKey, true);
      document.removeEventListener("pointerdown", onPointer, true);
    };
  }, []);
  useEffect(() => {
    const follow = (event: Event) => {
      if (event.target instanceof Node && panelRef.current?.contains(event.target)) return;
      const box = shownBox(range);
      if (box === null) close.current();
      else setScrolled({ box, press: rect });
    };
    window.addEventListener("resize", follow);
    window.addEventListener("scroll", follow, true);
    return () => {
      window.removeEventListener("resize", follow);
      window.removeEventListener("scroll", follow, true);
    };
  }, [range, rect]);

  const tooltips = useTooltips();
  const prose = `text-[13px] leading-5 ${tooltips ? textSecondaryOnSurface : ON_PAGE.prose}`;
  const failure =
    definition === undefined
      ? answer?.failure
      : meaning === undefined
        ? definition.failure
        : undefined;
  useModelAidMark(
    "define",
    press,
    definition === undefined
      ? failure === undefined
        ? shownDraft?.length
          ? "draft"
          : "running"
        : "failure"
      : meaning === undefined
        ? "failure"
        : "words"
  );
  const defining = `Defining “${words}”…`;
  const popup = (
    <PanelCard
      aria-label={`What “${words}” means`}
      anchor={anchor}
      className={`w-(--anchor-width) p-3 ${tooltips ? "" : ON_PAGE.frame}`}
      data-define-popover=""
      layer={layer}
      ref={panelRef}
      role="dialog"
      sideOffset={GAP}
    >
      {definition === undefined ? (
        failure !== undefined ? (
          <p className={prose}>
            Dispatch could not define these words. Press {retryKey} to try again.
          </p>
        ) : shownDraft?.length ? (
          <div aria-label={defining} className="space-y-1.5 py-0.5" role="status">
            {shownDraft.map(({ meaning: text }, index) => (
              <p className={prose} data-definition-meaning="" key={draftKeys[index]}>
                {text}
              </p>
            ))}
          </div>
        ) : (
          <div aria-label={defining} className="space-y-2" role="status">
            <p className={prose}>{defining}</p>
            <div
              className={`h-3 w-full animate-pulse rounded-md ${tooltips ? skeletonBg : ON_PAGE.skeleton}`}
            />
            <div
              className={`h-3 w-4/5 animate-pulse rounded-md ${tooltips ? skeletonBg : ON_PAGE.skeleton}`}
            />
          </div>
        )
      ) : meaning === undefined ? (
        <p className={prose}>Dispatch could not define these words.</p>
      ) : (
        <>
          <p className={prose} data-definition-meaning="">
            {meaning.meaning}
          </p>
          {(meaning.links ?? []).map((href) => (
            <DefinitionLink href={href} key={href} onFollow={onClose} />
          ))}
        </>
      )}
      {failure === undefined ? null : (
        <p
          className={`mt-1 max-w-full text-xs [overflow-wrap:anywhere] ${tooltips ? textMutedOnSurface : ON_PAGE.quiet}`}
        >
          {failure}
        </p>
      )}
      {!agentShown || agent?.session === undefined ? null : (
        <div
          className={`mt-2 border-t pt-2 ${tooltips ? borderDefault : ON_PAGE.agentRule}`}
          data-define-agent={agent.state}
        >
          {}
          <p
            className={`flex items-center gap-1 text-xs font-medium ${tooltips ? textMutedOnSurface : ON_PAGE.quiet}`}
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
    </PanelCard>
  );
  return <PagePalette>{popup}</PagePalette>;
}
