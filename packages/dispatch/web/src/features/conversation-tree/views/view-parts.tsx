import { createContext, type ReactNode, useContext } from "react";

import type { Actor, DisplayTree } from "../../../api/types";
import { Timestamp } from "../../../components/list/age";
import { plainHeadlineText, useMarkdownHeadline } from "../../refs/markdown-engine";
import { WHOLE_TEXT } from "../../refs/task-comments";
import type { TextSource } from "../../refs/text-references";
import type { StepTaskRows } from "../../steps/steps-model";
import { type AssembledTree, firstLineIn, isProposalKind, type TreeRow } from "../assemble";
import { BULLET, rowDomId, TreeRowMarkdown } from "../TreeRow";
import { NodeActor } from "../tree-names";
import { type PlanEntry, type PlanStep, stands } from "./tree-views";
import { VIEW_WORDS } from "./view-words";

export interface ViewStep extends PlanStep {
  readonly runs: StepTaskRows | undefined;
  readonly source: TextSource | undefined;
  readonly text: string;
  readonly tree: DisplayTree | undefined;
}

export interface PlanHands {
  readonly hrefOf: (stepId: string) => string;
  readonly onOpen: (stepId: string) => void;
}

export interface ViewHands {
  readonly tree: AssembledTree;
  readonly issueKey: string;
  readonly maySettle: boolean;
  readonly onOpen: (rowId: string) => void;
  readonly hrefOf?: (rowId: string) => string;
  readonly plan?: PlanHands;
  readonly planEntries: readonly PlanEntry<ViewStep>[];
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

export const PAIR = `${PAIR_BASE} @min-[960px]/view:grid-cols-[minmax(0,2fr)_minmax(0,3fr)]`;

export const PAIR_WIDE_FIRST = `${PAIR_BASE} @min-[960px]/view:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]`;

export const PAIR_SECOND = "flex min-w-0 flex-col gap-3 pl-6 @min-[960px]/view:pl-0";

export const INLINE_LINK = "dispatch-inline-link underline decoration-page-hair";

type DataPart = Readonly<Record<`data-view-${string}`, string>>;

interface LinkProps {
  readonly label?: string;
  readonly className: string;
  readonly children: ReactNode;
}

export function PressLink({
  href,
  onPress,
  label,
  className,
  children,
  ...part
}: LinkProps & {
  readonly href: string;
  readonly onPress: () => void;
} & DataPart): ReactNode {
  return (
    <a
      aria-label={label}
      className={className}
      href={href}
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
        onPress();
      }}
      {...part}
    >
      {children}
    </a>
  );
}

export function OpenLink({ id, ...link }: LinkProps & { readonly id: string }): ReactNode {
  const { onOpen, hrefOf } = useView();
  return (
    <PressLink
      data-view-open={id}
      href={hrefOf?.(id) ?? `#${rowDomId(id)}`}
      onPress={() => onOpen(id)}
      {...link}
    />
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

const BULLET_LINK = "grid h-[22px] w-5 place-items-center rounded-full hover:bg-page-guide";

function Line({
  bullet,
  children,
  ...part
}: {
  readonly bullet: ReactNode;
  readonly children: ReactNode;
} & DataPart): ReactNode {
  return (
    <div className="grid min-w-0 grid-cols-[20px_minmax(0,1fr)] gap-x-1" {...part}>
      {bullet}
      <div className="min-w-0">{children}</div>
    </div>
  );
}

export function Item({
  row,
  children,
  ...part
}: {
  readonly row: TreeRow;
  readonly children: ReactNode;
} & DataPart): ReactNode {
  const { tree } = useView();
  const bullet = (
    <OpenLink
      className={BULLET_LINK}
      id={row.id}
      label={VIEW_WORDS.open(firstLineIn(tree, row.text || row.chosen.join(", "), 60))}
    >
      <BulletMark
        hollow={isProposalKind(row.kind) && row.state === "proposed"}
        row={row}
        tone={toneOf(row)}
      />
    </OpenLink>
  );
  return (
    <Line bullet={bullet} {...part}>
      {children}
    </Line>
  );
}

export function StepItem({
  step,
  children,
}: {
  readonly step: ViewStep;
  readonly children: ReactNode;
}): ReactNode {
  const { plan } = useView();
  const words = plainHeadlineText(useMarkdownHeadline(step.tree, 60, WHOLE_TEXT, step.text));
  if (plan === undefined) return null;
  const bullet = (
    <PressLink
      className={BULLET_LINK}
      data-view-open-step={step.id}
      href={plan.hrefOf(step.id)}
      label={VIEW_WORDS.openStep(words || step.id)}
      onPress={() => plan.onOpen(step.id)}
    >
      <span aria-hidden className="block size-[7px] rounded-xs bg-page-step" />
    </PressLink>
  );
  return (
    <Line bullet={bullet} data-view-step={step.id}>
      {children}
    </Line>
  );
}

const NOTHING_SHAPE = {
  check: "rotate-45 rounded-xs",
  step: "rounded-xs",
} as const;

export function NothingYet({
  of,
  words,
  ...part
}: {
  readonly of: keyof typeof NOTHING_SHAPE;
  readonly words: string;
} & DataPart): ReactNode {
  return (
    <div className="grid grid-cols-[20px_minmax(0,1fr)] gap-x-1">
      <span aria-hidden className="grid h-[22px] w-5 place-items-center">
        <span className={`block size-[7px] border-2 border-page-bullet ${NOTHING_SHAPE[of]}`} />
      </span>
      <span className="text-sm leading-prose text-page-waiting-text" {...part}>
        {words}
      </span>
    </div>
  );
}

const WORD_SIZE = {
  body: "text-sm leading-prose",
  source: "text-xs @min-[960px]/view:text-sm @min-[960px]/view:leading-prose",
} as const;

export const STRUCK = "text-page-quiet line-through decoration-page-quiet";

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
  return (
    <div
      className={`min-w-0 [overflow-wrap:anywhere] ${WORD_SIZE[size]} ${stands(tree, row) ? tone : STRUCK}`}
    >
      <TreeRowMarkdown issueKey={issueKey} row={row} />
    </div>
  );
}

function Who({ actor }: { readonly actor: Actor }): ReactNode {
  return (
    <NodeActor actor={actor} className={actor.kind === "user" ? "font-semibold" : undefined} />
  );
}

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

export function WaitMark({ row }: { readonly row: TreeRow }): ReactNode {
  const { maySettle } = useView();
  if (row.state !== "proposed") return null;
  return (
    <span className="text-page-waiting-text" data-view-waits="">
      {maySettle ? VIEW_WORDS.waits : VIEW_WORDS.proposed}
    </span>
  );
}

export function WaitLine({ row }: { readonly row: TreeRow }): ReactNode {
  if (row.state !== "proposed") return null;
  return (
    <div className="mt-1 text-xs">
      <WaitMark row={row} />
    </div>
  );
}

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
