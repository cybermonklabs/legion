import { Button } from "@legion/design/ui";
import { memo, type ReactNode, useLayoutEffect, useRef } from "react";

import type { Actor } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { type NearCards, useCardNear } from "../../lib/near-cards";
import { AgentName } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { isProposalKind, type TreeRow as Row, type RowKind } from "./assemble";
import { checkFields, fieldLabel } from "./check-fields";
import { TREE_WORDS } from "./tree-words";

export type RowAct = "accept" | "edit" | "reject";

export interface RowHands {
  act(id: string, act: RowAct): void;
  draft(id: string, text: string): void;
  leave(id: string): void;
}

export interface ServedRow {
  readonly id: string;
  readonly words: string;
}

export interface TreeRowProps {
  readonly row: Row;
  readonly issueKey: string;
  readonly selected: boolean;
  readonly folded: boolean;
  readonly tabStop: boolean;
  readonly mayWrite: boolean;
  readonly maySettle: boolean;
  readonly pending: boolean;
  readonly note: string | undefined;
  readonly editing: boolean;
  readonly draft: string;
  readonly serves: readonly ServedRow[];
  readonly hands: RowHands;
  readonly near: NearCards;
  readonly position: number;
  readonly siblings: number;
}

export const ROW_ATTRIBUTE = "data-tree-row";

export function rowDomId(id: string): string {
  return `tree-row-${id.replaceAll("/", "-")}`;
}

const BULLET: Record<RowKind, string> = {
  answer: "rounded-full",
  check: "rotate-45 rounded-xs",
  constraint: "rounded-xs",
  post: "rounded-full",
  question: "rounded-full",
  requirement: "rounded-xs",
};

function bulletColour(row: Row): { fill: string; ring: string } {
  if (row.state === "gone") return { fill: "bg-page-bullet", ring: "border-page-bullet" };
  switch (row.kind) {
    case "question":
      return { fill: "bg-page-question", ring: "border-page-question" };
    case "requirement":
      return { fill: "bg-page-statement", ring: "border-page-statement" };
    case "check":
      return { fill: "bg-page-check", ring: "border-page-check" };
    case "constraint":
      return { fill: "bg-page-step", ring: "border-page-step" };
    default:
      return row.person
        ? { fill: "bg-page-person", ring: "border-page-person" }
        : { fill: "bg-page-bullet", ring: "border-page-bullet" };
  }
}

const MARGIN_COLOUR: Partial<Record<RowKind, string>> = {
  check: "text-page-check",
  constraint: "text-page-step",
  question: "text-page-question",
  requirement: "text-page-statement",
};

function rowTint(row: Row, selected: boolean): string {
  if (selected) return "bg-page-mark";
  if (row.state === "gone") return "";
  if (row.kind === "requirement") return "bg-page-statement-tint";
  if (row.kind === "check") return "bg-page-check-tint";
  return "";
}

function Field({
  name,
  status = false,
  children,
}: {
  readonly name: string;
  readonly status?: boolean;
  readonly children: ReactNode;
}): ReactNode {
  return (
    <div className="contents" data-tree-field={name}>
      <span
        className={`flex items-center gap-2 whitespace-nowrap text-xs text-page-quiet ${status ? "h-9 md:h-7 @max-[340px]/fields:hidden" : "py-1"}`}
      >
        <span aria-hidden className="size-1 shrink-0 bg-page-bullet" />
        {name}
      </span>
      <span
        className={`min-w-0 text-xs text-page-muted ${status ? "@max-[340px]/fields:col-span-2" : "py-1"}`}
      >
        {children}
      </span>
    </div>
  );
}

function Who({ actor }: { readonly actor: Actor }): ReactNode {
  return actor.kind === "user" ? (
    <span className="font-semibold text-page-ink">{actor.id}</span>
  ) : (
    <AgentName actor={actor} kind="static" />
  );
}

function ByLine({ row }: { readonly row: Row }): ReactNode {
  if (row.by === undefined && row.at === null) return null;
  return (
    <Field name={TREE_WORDS.fields.by}>
      {row.by === undefined ? null : <Who actor={row.by} />}
      {row.by !== undefined && row.at !== null ? " · " : null}
      {row.at === null ? null : <Timestamp at={row.at} />}
      {row.kind === "question" && row.children.every((child) => !child.endsWith("/answer")) ? (
        <span className="text-page-waiting-text"> · {TREE_WORDS.unanswered}</span>
      ) : null}
    </Field>
  );
}

function StatusLine({
  row,
  maySettle,
  mayWrite,
  pending,
  hands,
}: {
  readonly row: Row;
  readonly maySettle: boolean;
  readonly mayWrite: boolean;
  readonly pending: boolean;
  readonly hands: RowHands;
}): ReactNode {
  const waits = row.state === "proposed" && maySettle;
  return (
    <Field name={TREE_WORDS.fields.status} status>
      <span className="flex h-9 min-w-0 flex-nowrap items-center gap-2 whitespace-nowrap md:h-7">
        {waits ? (
          <span
            className="shrink-0 rounded-md bg-page-waiting-tint px-2 text-xs font-semibold text-page-waiting-text @max-[460px]/fields:size-2 @max-[460px]/fields:rounded-full @max-[460px]/fields:bg-page-waiting @max-[460px]/fields:p-0"
            data-tree-state="proposed"
          >
            <span className="@max-[460px]/fields:sr-only">{TREE_WORDS.waits}</span>
          </span>
        ) : (
          <span
            className={`shrink-0 text-xs ${row.state === "proposed" ? "font-semibold text-page-waiting-text" : "text-page-quiet"}`}
            data-tree-state={row.state}
          >
            {TREE_WORDS.states[row.state]}
          </span>
        )}
        {waits ? (
          <span className="flex shrink-0 items-center gap-1">
            <Button
              onClick={() => hands.act(row.id, "accept")}
              pending={pending}
              tabIndex={-1}
              variant="secondary"
            >
              {TREE_WORDS.acts.accept}
            </Button>
            {mayWrite ? (
              <Button
                onClick={() => hands.act(row.id, "edit")}
                pending={pending}
                tabIndex={-1}
                variant="ghost"
              >
                {TREE_WORDS.acts.edit}
              </Button>
            ) : null}
            <Button
              onClick={() => hands.act(row.id, "reject")}
              pending={pending}
              tabIndex={-1}
              variant="ghost"
            >
              {TREE_WORDS.acts.reject}
            </Button>
          </span>
        ) : null}
      </span>
    </Field>
  );
}

function CheckLines({
  row,
  serves,
}: {
  readonly row: Row;
  readonly serves: readonly ServedRow[];
}): ReactNode {
  const lines = checkFields(row.node.attributes);
  return (
    <>
      {serves.length === 0 ? null : (
        <Field name={fieldLabel("serves")}>
          {serves.map((served, index) => (
            <span key={served.id}>
              {index === 0 ? null : "; "}
              <a
                className="text-page-muted underline decoration-page-hair"
                data-tree-select={served.id}
                href={`#${rowDomId(served.id)}`}
              >
                {served.words}
              </a>
            </span>
          ))}
        </Field>
      )}
      {lines.map((line) => (
        <Field key={line.name} name={line.label}>
          <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">{line.value}</span>
        </Field>
      ))}
    </>
  );
}

function Editor({
  id,
  draft,
  hands,
}: {
  readonly id: string;
  readonly draft: string;
  readonly hands: RowHands;
}): ReactNode {
  const box = useRef<HTMLTextAreaElement>(null);
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    element.style.height = "auto";
    element.style.height = `${element.scrollHeight}px`;
  });
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    element.focus({ preventScroll: true });
    element.setSelectionRange(element.value.length, element.value.length);
  }, []);
  return (
    // biome-ignore lint/plugin/native-control: the design Textarea always draws a border and a visible label; editing in place needs the words' own place, with only a caret
    <textarea
      aria-label={TREE_WORDS.editLabel}
      className="block w-full resize-none overflow-hidden border-0 bg-transparent p-0 text-sm leading-prose text-page-ink outline-none"
      data-tree-editor={id}
      onBlur={() => hands.leave(id)}
      onChange={(event) => hands.draft(id, event.target.value)}
      ref={box}
      rows={1}
      value={draft}
    />
  );
}

function Words({
  row,
  issueKey,
  near,
}: {
  readonly row: Row;
  readonly issueKey: string;
  readonly near: boolean;
}): ReactNode {
  const quiet = row.state === "gone";
  const tone = quiet
    ? "text-page-quiet line-through decoration-page-quiet"
    : row.person
      ? "text-page-ink"
      : "text-page-words";
  if (row.text === "") return null;
  const source =
    row.kind === "answer"
      ? undefined
      : textSourceOf(textSourceKind(row.node.kind), row.node.id, issueKey, null);
  return (
    <div className={`min-w-0 text-sm leading-prose [overflow-wrap:anywhere] ${tone}`}>
      {near ? (
        <MarkdownBody
          markdown={row.text}
          source={source}
          taskComments={WHOLE_TEXT}
          tree={row.tree}
        />
      ) : (
        <span className="whitespace-pre-wrap">{row.text}</span>
      )}
    </div>
  );
}

function TreeRowView({
  row,
  issueKey,
  selected,
  folded,
  tabStop,
  mayWrite,
  maySettle,
  pending,
  note,
  editing,
  draft,
  serves,
  hands,
  near,
  position,
  siblings,
}: TreeRowProps): ReactNode {
  const isNear = useCardNear(near, row.id, selected || editing);
  const hasChildren = row.children.length > 0;
  const colour = bulletColour(row);
  const hollow = isProposalKind(row.kind) && row.state === "proposed";
  const personLine = (row.kind === "answer" || row.kind === "post") && row.person;
  const margin = MARGIN_COLOUR[row.kind];
  return (
    <div
      aria-expanded={hasChildren ? !folded : undefined}
      aria-level={row.depth + 1}
      aria-posinset={position}
      aria-selected={selected}
      aria-setsize={siblings}
      className={`relative grid grid-cols-[20px_minmax(0,1fr)] gap-x-1 rounded-md py-2 pr-2 outline-none [contain-intrinsic-size:auto_64px] [content-visibility:auto] ${rowTint(row, selected)}`}
      data-tree-kind={row.kind}
      data-tree-state={row.state}
      id={rowDomId(row.id)}
      role="treeitem"
      style={{
        backgroundImage:
          row.depth === 0
            ? undefined
            : "repeating-linear-gradient(to right, transparent 0 calc(var(--tree-step) / 2 - 1px), var(--color-page-guide) calc(var(--tree-step) / 2 - 1px) calc(var(--tree-step) / 2), transparent calc(var(--tree-step) / 2) var(--tree-step))",
        backgroundRepeat: "no-repeat",
        backgroundSize: `calc(var(--tree-step) * ${row.depth}) 100%`,
        paddingLeft: `calc(var(--tree-step) * ${row.depth} + 4px)`,
      }}
      tabIndex={tabStop ? 0 : -1}
      {...{ [ROW_ATTRIBUTE]: row.id }}
    >
      <span
        aria-hidden
        className={`col-start-1 grid h-[22px] w-5 place-items-center ${hasChildren ? "cursor-pointer" : ""}`}
        data-fold-mark={hasChildren ? row.id : undefined}
      >
        <span
          className={`grid size-4 place-items-center rounded-full ${folded ? "bg-page-guide" : ""}`}
        >
          <span
            className={`block size-[7px] ${BULLET[row.kind]} ${hollow ? `border-2 ${colour.ring}` : colour.fill}`}
          />
        </span>
      </span>
      <div className="col-start-2 min-w-0">
        <div className={personLine ? "border-l-2 border-page-person pl-3" : ""}>
          {row.kind === "answer" && row.chosen.length > 0 ? (
            <div className="text-sm leading-prose font-semibold text-page-decision">
              {row.chosen.join(", ")}
            </div>
          ) : null}
          {editing ? (
            <Editor draft={draft} hands={hands} id={row.id} />
          ) : (
            <Words issueKey={issueKey} near={isNear} row={row} />
          )}
        </div>
        <div className={`@container/fields mt-1 ${personLine ? "pl-3" : ""}`}>
          <div className="grid grid-cols-[max-content_minmax(0,1fr)] items-start gap-x-3">
            {isProposalKind(row.kind) ? (
              <StatusLine
                hands={hands}
                maySettle={maySettle}
                mayWrite={mayWrite}
                pending={pending}
                row={row}
              />
            ) : (
              <ByLine row={row} />
            )}
            {row.kind === "check" ? <CheckLines row={row} serves={serves} /> : null}
            {note === undefined ? null : (
              <div
                className="col-span-2 py-1 text-xs text-page-failed"
                data-tree-note={row.id}
                role="status"
              >
                {note}
              </div>
            )}
          </div>
        </div>
      </div>
      {margin === undefined ? null : (
        <span
          aria-hidden
          className={`absolute top-2 left-[calc(100%+12px)] hidden whitespace-nowrap text-xs leading-prose font-semibold @min-[980px]/tree:block ${row.state === "gone" ? "text-page-quiet" : margin}`}
        >
          {TREE_WORDS.kinds[row.kind]}
        </span>
      )}
    </div>
  );
}

export const TreeRowItem = memo(TreeRowView);
