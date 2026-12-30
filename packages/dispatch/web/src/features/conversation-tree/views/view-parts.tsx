import { createContext, type ReactNode, useContext } from "react";

import type { Actor } from "../../../api/types";
import { Timestamp } from "../../../components/list/age";
import { MarkdownBody } from "../../refs/MarkdownBody";
import { WHOLE_TEXT } from "../../refs/task-comments";
import { textSourceKind, textSourceOf } from "../../refs/text-references";
import { type AssembledTree, firstLineIn, isProposalKind, type TreeRow } from "../assemble";
import { BULLET, rowDomId } from "../TreeRow";
import { NodeActor } from "../tree-names";
import { stands } from "./tree-views";
import { VIEW_WORDS } from "./view-words";

export interface ViewHands {
  readonly tree: AssembledTree;
  readonly issueKey: string;
  readonly maySettle: boolean;
  readonly onOpen: (rowId: string) => void;
  readonly hrefOf?: (rowId: string) => string;
}

const ViewContext = createContext<ViewHands | null>(null);

export const ViewProvider = ViewContext.Provider;

export function useView(): ViewHands {
  const hands = useContext(ViewContext);
  if (hands === null) throw new Error("a tree view part is drawn outside TreeView");
  return hands;
}

const PAIR_BASE =
  "grid min-w-0 gap-y-2 border-t border-page-line py-4 first:border-t-0 @min-[960px]/view:gap-x-8";

/** One entry of a view: at a wide view its two parts stand side by side, the first narrower; else the second stands under the first, one bullet step in. */
export const PAIR = `${PAIR_BASE} @min-[960px]/view:grid-cols-[minmax(0,2fr)_minmax(0,3fr)]`;

/** As PAIR, with the first part wider. */
export const PAIR_WIDE_FIRST = `${PAIR_BASE} @min-[960px]/view:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]`;

export const PAIR_SECOND = "flex min-w-0 flex-col gap-3 pl-6 @min-[960px]/view:pl-0";

export const INLINE_LINK = "dispatch-inline-link underline decoration-page-hair";

export function OpenLink({
  id,
  label,
  className,
  children,
}: {
  readonly id: string;
  readonly label?: string;
  readonly className: string;
  readonly children: ReactNode;
}): ReactNode {
  const { onOpen, hrefOf } = useView();
  return (
    <a
      aria-label={label}
      className={className}
      data-view-open={id}
      href={hrefOf?.(id) ?? `#${rowDomId(id)}`}
      onClick={(event) => {
        if (
          event.button !== 0 ||
          event.metaKey ||
          event.ctrlKey ||
          event.shiftKey ||
          event.altKey
        ) {
          return;
        }
        event.preventDefault();
        onOpen(id);
      }}
    >
      {children}
    </a>
  );
}

type BulletTone =
  | "requirement"
  | "check"
  | "question"
  | "decision"
  | "constraint"
  | "person"
  | "agent";

const BULLET_FILL: Record<BulletTone, { readonly fill: string; readonly ring: string }> = {
  agent: { fill: "bg-page-bullet", ring: "border-page-bullet" },
  check: { fill: "bg-page-check", ring: "border-page-check" },
  constraint: { fill: "bg-page-step", ring: "border-page-step" },
  decision: { fill: "bg-page-decision", ring: "border-page-decision" },
  person: { fill: "bg-page-person", ring: "border-page-person" },
  question: { fill: "bg-page-question", ring: "border-page-question" },
  requirement: { fill: "bg-page-statement", ring: "border-page-statement" },
};

function toneOf(row: TreeRow): BulletTone {
  switch (row.kind) {
    case "requirement":
    case "check":
    case "constraint":
      return row.kind;
    case "question":
      return row.node.answer === undefined ? "question" : "decision";
    default:
      return row.person ? "person" : "agent";
  }
}

function BulletMark({
  row,
  hollow,
  tone,
}: {
  readonly row: TreeRow;
  readonly hollow: boolean;
  readonly tone: BulletTone;
}): ReactNode {
  const colour = BULLET_FILL[tone];
  const shape = tone === "decision" ? "rotate-45 rounded-xs" : BULLET[row.kind];
  return (
    <span
      aria-hidden
      className={`block size-[7px] ${shape} ${hollow ? `border-2 ${colour.ring}` : colour.fill}`}
    />
  );
}

/** A node drawn as in the outline: its bullet, which opens its place in the conversation, and its parts beside it. */
export function Item({
  row,
  children,
  ...part
}: {
  readonly row: TreeRow;
  readonly children: ReactNode;
} & Readonly<Record<`data-view-${string}`, string>>): ReactNode {
  const { tree } = useView();
  return (
    <div className="grid min-w-0 grid-cols-[20px_minmax(0,1fr)] gap-x-1" {...part}>
      <OpenLink
        className="grid h-[22px] w-5 place-items-center rounded-full hover:bg-page-guide"
        id={row.id}
        label={VIEW_WORDS.open(firstLineIn(tree, row.text || row.chosen.join(", "), 60))}
      >
        <BulletMark
          hollow={isProposalKind(row.kind) && row.state === "proposed"}
          row={row}
          tone={toneOf(row)}
        />
      </OpenLink>
      <div className="min-w-0">{children}</div>
    </div>
  );
}

/** Body words, or a source's: small under what it caused, body size where it stands beside it. */
const WORD_SIZE = {
  body: "text-sm leading-prose",
  source: "text-xs @min-[960px]/view:text-sm @min-[960px]/view:leading-prose",
} as const;

/** The words of a node that no longer stands, rejected, withdrawn, overtaken, gone or deleted, struck through as the outline strikes them. */
export const STRUCK = "text-page-quiet line-through decoration-page-quiet";

/** A node's words whole, drawn as the outline draws them, struck through where the node no longer stands. */
export function Words({
  row,
  tone,
  size = "body",
}: {
  readonly row: TreeRow;
  readonly tone: string;
  readonly size?: keyof typeof WORD_SIZE;
}): ReactNode {
  const { issueKey, tree } = useView();
  if (row.text === "") return null;
  const source =
    row.kind === "answer"
      ? undefined
      : textSourceOf(textSourceKind(row.node.kind), row.node.id, issueKey, null);
  return (
    <div
      className={`min-w-0 [overflow-wrap:anywhere] ${WORD_SIZE[size]} ${stands(tree, row) ? tone : STRUCK}`}
    >
      <MarkdownBody markdown={row.text} source={source} taskComments={WHOLE_TEXT} tree={row.tree} />
    </div>
  );
}

function Who({ actor }: { readonly actor: Actor }): ReactNode {
  return (
    <NodeActor actor={actor} className={actor.kind === "user" ? "font-semibold" : undefined} />
  );
}

/** Who wrote a node and when, as the link to its place. */
export function Byline({ row }: { readonly row: TreeRow }): ReactNode {
  if (row.by === undefined && row.at === null) return null;
  return (
    <div className="mt-1 text-xs text-page-quiet">
      <OpenLink className={INLINE_LINK} id={row.id}>
        {row.by === undefined ? null : <Who actor={row.by} />}
        {row.by !== undefined && row.at !== null ? " · " : null}
        {row.at === null ? null : <Timestamp at={row.at} />}
      </OpenLink>
    </div>
  );
}

/** The quiet word on a proposal that waits, inside a line of facts. */
export function WaitMark({ row }: { readonly row: TreeRow }): ReactNode {
  const { maySettle } = useView();
  if (row.state !== "proposed") return null;
  return (
    <span className="text-page-waiting-text" data-view-waits="">
      {maySettle ? VIEW_WORDS.waits : VIEW_WORDS.proposed}
    </span>
  );
}

/** The quiet word on a proposal that waits, as its own line under the words. */
export function WaitLine({ row }: { readonly row: TreeRow }): ReactNode {
  if (row.state !== "proposed") return null;
  return (
    <div className="mt-1 text-xs">
      <WaitMark row={row} />
    </div>
  );
}

/** A person's words, or an answer's choice and words, with the person's line beside them as in the outline. Quiet words stand beside what they caused. */
export function SaidWords({
  row,
  quiet = false,
  size = "body",
}: {
  readonly row: TreeRow;
  readonly quiet?: boolean;
  readonly size?: keyof typeof WORD_SIZE;
}): ReactNode {
  const line =
    size === "body"
      ? "border-l-2 border-page-person pl-2.5"
      : "border-l-2 border-page-person pl-2 @min-[960px]/view:pl-2.5";
  return (
    <div className={row.person ? line : ""}>
      {row.chosen.length === 0 ? null : (
        <div className={`${WORD_SIZE[size]} font-semibold text-page-decision`} data-view-chosen="">
          {row.chosen.join(", ")}
        </div>
      )}
      <Words
        row={row}
        size={size}
        tone={quiet ? "text-page-muted" : row.person ? "text-page-ink" : "text-page-words"}
      />
    </div>
  );
}

export function Empty({ words }: { readonly words: string }): ReactNode {
  return <p className="py-4 text-sm leading-prose text-page-quiet">{words}</p>;
}
