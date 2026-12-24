import {
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
} from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { dispatchOrigins } from "../../api/origins";
import type { DisplayTree } from "../../api/types";
import { KEPT_SCROLLER, observeScrollers, type RowFocus } from "../../components/scroll-box-names";
import { useAgentText } from "../refs/AgentName";
import { registerCopiedReferences } from "../refs/copy-references";
import { MarkdownBody } from "../refs/MarkdownBody";
import { TextAskCard } from "../refs/markdown-cards";
import { useLoadedEngine } from "../refs/parsed-references";
import { isPlainClick, opensInThisTab } from "../refs/picture-lightbox";
import { useReferenceNames } from "../refs/plain-text";
import { WordedLinksMarked } from "../refs/RefLink";
import { useKnownReferences } from "../refs/reference-names";
import { issueOfRoute, parseNodeReference } from "../refs/routes";
import { blockTextScope, type TaskCommentScope } from "../refs/task-comments";
import type { TextSource } from "../refs/text-references";
import { wordsOf } from "../refs/tree-fragment";
import { AgentWorkspaceNavigation, openStandaloneAgentPath } from "../refs/WorkspaceLink";
import { joinSplitLinks } from "./joined-links";
import { documentWord } from "./node-row-chip";
import { authorText } from "./page-structure";
import {
  drawnRowReferences,
  knownIssueKeys,
  linkRowReferences,
  type RowReferenceNaming,
  rowReferenceNames,
  rowReferences,
  rowReferenceWords,
} from "./row-references";
import { titleReading } from "./statement-rules";

export function RowText({
  focused,
  markdown,
  onRedrawn,
  source,
  tabStops = false,
  tree,
}: {
  focused?: boolean;
  markdown: string;
  onRedrawn?: () => void;
  source?: TextSource;
  tabStops?: boolean;
  tree?: DisplayTree;
}): ReactNode {
  const { engine, failed } = useLoadedEngine();
  const parsed = useMemo(() => {
    if (tree !== undefined) return undefined;
    if (engine === undefined) return failed ? titleReading(markdown) : undefined;
    return (engine.parse(markdown)?.toJSON() as DisplayTree | undefined) ?? titleReading(markdown);
  }, [engine, failed, markdown, tree]);
  const reading = tree ?? parsed;
  return reading === undefined ? null : (
    <DrawnText
      focused={focused}
      markdown={markdown}
      onRedrawn={onRedrawn}
      source={source}
      tabStops={tabStops}
      taskComments={blockTextScope(tree)}
      tree={reading}
    />
  );
}

interface RowNames extends RowReferenceNaming {
  readonly deleted: ReadonlySet<string>;
  readonly drawn: string;
  readonly reads: ReactNode;
}

function useRowNames(words: string, issue: string | undefined): RowNames {
  const {
    ambiguous,
    cited,
    deleted: deletions,
    edited,
    lines,
    names: known,
  } = useKnownReferences();
  const { author } = useAgentText(words, issue, cited, deletions);
  const issues = useMemo(() => knownIssueKeys(known), [known]);
  const found = useMemo(() => rowReferences(words, issues, ambiguous), [ambiguous, issues, words]);
  const addresses = useMemo(
    () => [
      ...new Set(
        found
          .filter((one) => documentWord(one.route, issue) === undefined)
          .map((one) => one.reference)
      ),
    ],
    [found, issue]
  );
  const { names: named, reads } = useReferenceNames(addresses, issue);
  const names = useMemo(
    () =>
      rowReferenceNames(
        found,
        { cited, deleted: deletions, lines },
        (reference) => named.get(reference)?.name,
        issue,
        author
      ),
    [author, cited, deletions, found, issue, lines, named]
  );
  const statuses = useMemo(() => {
    const byStatus = new Map<string, string>();
    for (const reference of addresses) {
      const status = named.get(reference)?.status;
      if (status !== undefined) byStatus.set(reference, status);
    }
    return byStatus;
  }, [addresses, named]);
  const deleted = useMemo(
    () => new Set(found.map((one) => one.reference).filter((one) => deletions.has(one))),
    [deletions, found]
  );
  const drawn = useMemo(
    () =>
      found
        .map((one) => {
          const drawn = rowReferenceWords(one, { edited, names, statuses }, issue);
          return drawn.key === undefined
            ? ` ${drawn.words}`
            : `${drawn.key} ${drawn.status} ${drawn.title}`;
        })
        .join("\n"),
    [edited, found, issue, names, statuses]
  );
  return useMemo(
    () => ({ ambiguous, deleted, drawn, edited, issues, names, reads, statuses }),
    [ambiguous, deleted, drawn, edited, issues, names, reads, statuses]
  );
}

function useRedrawn(drawn: string, onRedrawn: (() => void) | undefined): void {
  const first = useRef(true);
  const called = useRef(onRedrawn);
  called.current = onRedrawn;
  // biome-ignore lint/correctness/useExhaustiveDependencies: what changed is `drawn`, and `onRedrawn` is read from its ref.
  useLayoutEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    called.current?.();
  }, [drawn]);
}

const ROW_CHIP = "data-row-chip";

const POST_DELETED = "data-post-deleted";

const DIRECTIVE_LINE = /^[ \t]*:{3,}(?:[a-z_][^\n]*)?[ \t]*$\n?/gmu;

export function withoutDirectiveLines(text: string): string {
  return text.includes(":::") ? text.replace(DIRECTIVE_LINE, "") : text;
}

function dropDirectiveLines(root: HTMLElement): void {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const texts: Text[] = [];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (
      node instanceof Text &&
      node.data.includes(":::") &&
      node.parentElement?.closest("code, pre") == null
    ) {
      texts.push(node);
    }
  }
  for (const text of texts) {
    const kept = withoutDirectiveLines(text.data);
    if (kept === text.data) continue;
    text.data = kept;
    const block = text.parentElement?.closest("p");
    if (block instanceof HTMLElement && (block.textContent ?? "").trim() === "")
      block.hidden = true;
  }
}

function useFollowInPlace(): (event: MouseEvent<HTMLElement>) => void {
  const navigate = useNavigate();
  const here = useLocation();
  const workspace = useContext(AgentWorkspaceNavigation);
  const current = `${here.pathname}${here.search}${here.hash}`;
  return useCallback(
    (event: MouseEvent<HTMLElement>) => {
      if (event.defaultPrevented || !isPlainClick(event.nativeEvent)) return;
      const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
      if (!(anchor instanceof HTMLAnchorElement) || !event.currentTarget.contains(anchor)) return;
      if (!opensInThisTab(anchor)) return;
      const url = new URL(anchor.href, window.location.href);
      if (!dispatchOrigins().includes(url.origin) || SERVER_ROOT.test(url.pathname)) return;
      event.preventDefault();
      if (openStandaloneAgentPath(workspace, anchor, url.pathname, url.search, url.hash)) return;
      const path = `${url.pathname}${url.search}${url.hash}`;
      navigate(path, { replace: path === current });
    },
    [current, navigate, workspace]
  );
}

const SERVER_ROOT = /^\/(?:api|v1|auth|ws|healthz|assets)(?:\/|$)/u;

export const FOCUSABLE = "a[href], area[href], button, input, select, textarea, iframe, [tabindex]";

export function useOutOfTabOrder(
  box: RefObject<HTMLElement | null>,
  out: boolean,
  { rowFocus }: { readonly rowFocus?: RowFocus } = {}
): void {
  const focus = out ? rowFocus : undefined;
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    if (!out) {
      return observeScrollers(element, { mode: "name-only" });
    }
    return observeScrollers(element, {
      mode: "out-of-tab-order",
      onControls: (kept) => {
        for (const control of element.querySelectorAll<HTMLElement>(FOCUSABLE)) {
          if (
            !kept.has(control) &&
            !control.hasAttribute(KEPT_SCROLLER) &&
            control.tabIndex !== -1
          ) {
            control.tabIndex = -1;
          }
        }
      },
      rowFocus: focus,
    });
  }, [box, focus, out]);
}

function rowFocusOf(focused: boolean | undefined): RowFocus | undefined {
  if (focused === undefined) return undefined;
  return focused ? "held" : "elsewhere";
}

function DrawnText({
  focused,
  markdown,
  onRedrawn,
  source,
  tabStops,
  taskComments,
  tree,
}: {
  focused: boolean | undefined;
  markdown: string;
  onRedrawn: (() => void) | undefined;
  source: TextSource | undefined;
  tabStops: boolean;
  taskComments: TaskCommentScope;
  tree: DisplayTree;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const words = useMemo(() => wordsOf(tree), [tree]);
  const issue = source?.issue;
  const rowNames = useRowNames(words, issue);
  const link = useCallback(() => {
    const element = box.current;
    if (element === null) return;
    dropDirectiveLines(element);
    joinSplitLinks(element);
    linkRowReferences(element, rowNames, issue);
    for (const anchor of element.querySelectorAll<HTMLAnchorElement>("a[data-row-reference]")) {
      const reference = anchor.getAttribute("data-row-reference") ?? "";
      const route = parseNodeReference(reference);
      if (route !== undefined && issueOfRoute(route) === undefined) {
        anchor.setAttribute(ROW_CHIP, "");
      }
      if (rowNames.deleted.has(reference)) {
        anchor.classList.add("italic");
        anchor.setAttribute(POST_DELETED, "");
      } else if (anchor.hasAttribute(POST_DELETED)) {
        anchor.classList.remove("italic");
        anchor.removeAttribute(POST_DELETED);
      }
      if (tabStops) anchor.removeAttribute("tabindex");
    }
  }, [issue, rowNames, tabStops]);
  useLayoutEffect(link, [link]);
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    return registerCopiedReferences(element, () => drawnRowReferences(element));
  }, []);
  useRedrawn(rowNames.drawn, onRedrawn);
  useOutOfTabOrder(box, !tabStops, { rowFocus: rowFocusOf(focused) });
  const follow = useFollowInPlace();
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the press is the links' own, followed in place.
    // biome-ignore lint/a11y/useKeyWithClickEvents: a link's Enter is a click, which this follows.
    <div className="min-w-0 break-words" onClick={follow} ref={box} {...authorText}>
      {rowNames.reads}
      <TextAskCard.Provider value={undefined}>
        {}
        <WordedLinksMarked.Provider value={false}>
          <MarkdownBody
            taskComments={taskComments}
            elementTiming="issue-page-row"
            markdown={markdown}
            namesScrollers={false}
            onRendered={link}
            referenceText=""
            source={source}
            surface="node-row-words"
            tree={tree}
          />
        </WordedLinksMarked.Provider>
      </TextAskCard.Provider>
    </div>
  );
}
