import type { DisplayTree } from "@legion/contracts";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
} from "react";
import { KEPT_SCROLLER, observeScrollers, type RowFocus } from "../../components/scroll-box-names";
import { useAgentText } from "../refs/AgentName";
import { registerCopiedReferences } from "../refs/copy-references";
import { MarkdownBody, sourceTableKey } from "../refs/MarkdownBody";
import { TextAskCard } from "../refs/markdown-cards";
import { useLoadedEngine } from "../refs/parsed-references";
import { useReferenceNames } from "../refs/plain-text";
import { WordedLinksMarked } from "../refs/RefLink";
import { useKnownReferences } from "../refs/reference-names";
import { issueOfRoute, parseNodeReference } from "../refs/routes";
import { blockTextScope, type TaskCommentScope } from "../refs/task-comments";
import type { TextSource } from "../refs/text-references";
import { wordsOf } from "../refs/tree-fragment";
import { useFollowInPlace } from "../refs/useFollowInPlace";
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

export function rowTableKey({
  id,
  source,
}: {
  readonly id: string;
  readonly source?: TextSource;
}): string | undefined {
  if (source?.kind === "artifact") return `${sourceTableKey(source)}:row:${id}`;
  if (source?.kind === "ask") return `${sourceTableKey(source)}:question`;
  return undefined;
}

export function RowText({
  focused,
  markdown,
  onRedrawn,
  source,
  tabStops = false,
  tableKey,
  tree,
  variant,
}: {
  focused?: boolean;
  markdown: string;
  onRedrawn?: () => void;
  source?: TextSource;
  tabStops?: boolean;
  tableKey?: string;
  tree?: DisplayTree;
  variant?: "block" | "inline";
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
      tableKey={tableKey}
      taskComments={blockTextScope(tree)}
      tree={reading}
      variant={variant}
    />
  );
}

interface RowNames extends RowReferenceNaming {
  readonly deleted: ReadonlySet<string>;
  readonly drawn: string;
  // biome-ignore lint/plugin/free-element-prop: this is the result of a hook and not a prop; the element draws nothing, it only mounts the name queries beside the caller's text
  readonly reads: ReactNode;
}

function useRowNames(words: string, issue: string | undefined): RowNames {
  const {
    ambiguous,
    cited,
    deleted: deletions,
    edited,
    gone,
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
  const unread = useMemo(
    () =>
      new Set(
        addresses.filter((reference) => named.get(reference) === undefined && !gone.has(reference))
      ),
    [addresses, gone, named]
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
          const drawn = rowReferenceWords(one, { edited, names, statuses, unread }, issue);
          return drawn.key === undefined
            ? ` ${drawn.words}`
            : `${drawn.key} ${drawn.status} ${drawn.title}`;
        })
        .join("\n"),
    [edited, found, issue, names, statuses, unread]
  );
  return useMemo(
    () => ({ ambiguous, deleted, drawn, edited, issues, names, reads, statuses, unread }),
    [ambiguous, deleted, drawn, edited, issues, names, reads, statuses, unread]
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

export const FOCUSABLE =
  "a[href], area[href], button, input, select, summary, textarea, iframe, [tabindex]";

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
            control.getAttribute("tabindex") !== "-1"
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
  tableKey,
  taskComments,
  tree,
  variant,
}: {
  focused: boolean | undefined;
  markdown: string;
  onRedrawn: (() => void) | undefined;
  source: TextSource | undefined;
  tabStops: boolean;
  tableKey: string | undefined;
  taskComments: TaskCommentScope;
  tree: DisplayTree;
  variant: "block" | "inline" | undefined;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const words = useMemo(() => wordsOf(tree), [tree]);
  const issue = source?.issue;
  const rowNames = useRowNames(words, issue);
  const link = useCallback(() => {
    const element = box.current;
    if (element === null) return;
    if (variant !== "inline") dropDirectiveLines(element);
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
  }, [issue, rowNames, tabStops, variant]);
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
            tableKey={tableKey}
            tree={tree}
            variant={variant}
          />
        </WordedLinksMarked.Provider>
      </TextAskCard.Provider>
    </div>
  );
}
