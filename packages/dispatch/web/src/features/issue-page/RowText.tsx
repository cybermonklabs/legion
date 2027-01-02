import type { DisplayTree } from "@legion/contracts";
import { type ReactNode, useCallback, useLayoutEffect, useMemo, useRef } from "react";
import { useAgentText } from "../refs/AgentName";
import { registerCopiedReferences } from "../refs/copy-references";
import { MarkdownBody } from "../refs/MarkdownBody";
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
} from "./row-references";
import { titleReading } from "./statement-rules";

export function RowText({
  markdown,
  source,
  tree,
}: {
  markdown: string;
  source?: TextSource;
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
      markdown={markdown}
      source={source}
      taskComments={blockTextScope(tree)}
      tree={reading}
    />
  );
}

interface RowNames extends RowReferenceNaming {
  readonly deleted: ReadonlySet<string>;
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
  return useMemo(
    () => ({ ambiguous, deleted, edited, issues, names, reads, statuses, unread }),
    [ambiguous, deleted, edited, issues, names, reads, statuses, unread]
  );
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

function DrawnText({
  markdown,
  source,
  taskComments,
  tree,
}: {
  markdown: string;
  source: TextSource | undefined;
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
    }
  }, [issue, rowNames]);
  useLayoutEffect(link, [link]);
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    return registerCopiedReferences(element, () => drawnRowReferences(element));
  }, []);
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
