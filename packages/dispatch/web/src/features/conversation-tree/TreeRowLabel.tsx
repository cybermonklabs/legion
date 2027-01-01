import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { useState } from "react";

import { issueAsksQuery, whoAmIQuery } from "../../api/queries";
import type { Actor, Ask } from "../../api/types";
import { GLYPH_TOKENS, isReader, NODE_STATE_WORDS, sentenceCase } from "../issue-page/page-words";
import {
  askedBy,
  closedOf,
  isAskedBack,
  isOpenQuestion,
  isProposalKind,
  isRemoved,
  type TreeRow as Row,
  type RowKind,
} from "./assemble";
import { RowLabel, type RowLabelKind, type RowLabelPlace, type RowLabelState } from "./RowLabel";
import type { LineKind } from "./tree-lines";
import { useActorName } from "./tree-names";
import { stateWord, TREE_WORDS } from "./tree-words";

const LABEL_PLACE: RowLabelPlace = {
  box: "col-start-1 -col-end-1 row-start-2 flex min-w-0 flex-wrap items-baseline gap-x-2 py-1 text-xs @min-[300px]/tab:col-start-3 @min-[600px]/tree:col-start-4 @min-[600px]/tree:col-end-auto @min-[600px]/tree:row-[1/span_2] @min-[600px]/tree:block @min-[600px]/tree:self-start @min-[600px]/tree:py-0 @min-[600px]/tree:pl-3 @min-[600px]/tree:text-right",
  line: "flex flex-wrap items-baseline gap-x-2 @min-[600px]/tree:min-h-6 @min-[600px]/tree:content-center @min-[600px]/tree:justify-end xl:@min-[600px]/tree:min-h-(--leading-prose)",
  state:
    "flex flex-wrap items-center gap-x-2 font-semibold @min-[600px]/tree:w-0 @min-[600px]/tree:min-w-full @min-[600px]/tree:justify-end",
};

const PERSON_PLACE: RowLabelPlace = { ...LABEL_PLACE, box: `${LABEL_PLACE.box} pl-3` };

const LABEL_MARKS: Readonly<Record<string, string>> = { "data-tree-label": "" };

const KIND_TAGS: Readonly<
  Partial<Record<RowKind, { readonly glyph?: string; readonly tone: RowLabelKind["tone"] }>>
> = {
  check: { glyph: GLYPH_TOKENS.types.check, tone: "check" },
  constraint: { tone: "step" },
  question: { glyph: GLYPH_TOKENS.types.ask, tone: "question" },
  requirement: { glyph: GLYPH_TOKENS.types.requirement, tone: "statement" },
};

const HELD_STATE: RowLabelState = { value: "", word: "\u00a0" };

type ClosedKind = keyof typeof TREE_WORDS.closed;

function kindOf(kind: RowKind, quiet: boolean): RowLabelKind | undefined {
  const tag = KIND_TAGS[kind];
  if (tag === undefined) return undefined;
  return { glyph: tag.glyph, name: TREE_WORDS.kinds[kind], tone: quiet ? "context" : tag.tone };
}

function useReader(): string | undefined {
  return useQuery({ ...whoAmIQuery(), enabled: false, select: (user) => user.login }).data;
}

function useAskedBack(issueKey: string, askId: string | undefined): boolean {
  const asked = useQuery({
    ...issueAsksQuery(issueKey),
    enabled: askId !== undefined,
    select: (asks: readonly Ask[]) => {
      const ask = askId === undefined ? undefined : asks.find((each) => each.id === askId);
      return ask !== undefined && isAskedBack(ask);
    },
  });
  return asked.data === true;
}

type TreeState = Omit<RowLabelState, "by"> & { readonly who?: Actor | undefined };

function byWhen(
  value: string,
  word: string,
  { by, at }: { readonly by?: Actor | undefined; readonly at?: string | undefined }
): TreeState {
  return {
    at,
    tone: "quiet",
    value,
    who: by,
    word: by === undefined ? word : `${word} ${TREE_WORDS.by}`,
  };
}

function removalOf(row: Row): { readonly by?: Actor; readonly at?: string } {
  switch (row.state) {
    case "rejected":
      return { at: row.node.rejected_at, by: row.node.rejected_by };
    case "withdrawn":
      return { at: row.node.withdrawn_at, by: row.node.withdrawn_by };
    case "deleted":
      return { at: row.node.deleted_at, by: row.node.deleted_by };
    default:
      return {};
  }
}

function proposalState(row: Row, waits: boolean): TreeState | undefined {
  if (waits) return { tone: "waiting", value: "waits", word: sentenceCase(TREE_WORDS.waits) };
  const word = stateWord(row.kind, row.state);
  if (word === "") return undefined;
  const tone = row.state === "proposed" ? "waiting" : "quiet";
  return { tone, value: row.state, word: sentenceCase(word) };
}

function questionState(row: Row, askedBack: boolean, reader: string | undefined): TreeState {
  const closed = closedOf(row);
  if (closed !== undefined) {
    const kind: ClosedKind =
      closed.kind === "declined" || closed.kind === "retracted" ? closed.kind : "resolved";
    return {
      ...byWhen(kind, TREE_WORDS.closed[kind], closed),
      glyph: GLYPH_TOKENS.states.ask[kind],
    };
  }
  if (row.node.answer !== undefined) {
    return {
      glyph: GLYPH_TOKENS.states.ask.answered,
      tone: "quiet",
      value: "answered",
      word: NODE_STATE_WORDS.ask.answered,
    };
  }
  return askedBack && row.by?.kind !== "user"
    ? {
        glyph: GLYPH_TOKENS.states.ask.open,
        tone: "quiet",
        value: "asked-back",
        word: sentenceCase(TREE_WORDS.askedBack),
      }
    : {
        glyph: GLYPH_TOKENS.states.ask.open,
        tone: askedBack || askedBy(row, reader) ? "quiet" : "waiting",
        value: "unanswered",
        word: NODE_STATE_WORDS.ask.open,
      };
}

function stateOf(
  row: Row,
  waits: boolean,
  askedBack: boolean,
  reader: string | undefined
): TreeState | undefined {
  if (isRemoved(row.state)) {
    return byWhen(row.state, sentenceCase(stateWord(row.kind, row.state)), removalOf(row));
  }
  if (isProposalKind(row.kind)) return proposalState(row, waits);
  return row.kind === "question" ? questionState(row, askedBack, reader) : undefined;
}

export function TreeRowLabel({
  row,
  issueKey,
  waits,
  personLine,
}: {
  readonly row: Row;
  readonly issueKey: string;
  readonly waits: boolean;
  readonly personLine: boolean;
}): ReactNode {
  const reader = useReader();
  const askedBack = useAskedBack(issueKey, isOpenQuestion(row) ? row.node.id : undefined);
  const { by } = row;
  const { who, ...state } = stateOf(row, waits, askedBack, reader) ?? { value: "", word: "" };
  const name = useActorName(by);
  const stateBy = useActorName(who);
  return (
    <RowLabel
      at={row.at}
      author={
        by === undefined || name === undefined
          ? undefined
          : {
              kind: by.kind === "user" ? "person" : "agent",
              name,
              strong: isReader(by, reader),
            }
      }
      editedAt={row.state === "deleted" ? undefined : row.node.edited_at}
      kind={kindOf(row.kind, isRemoved(row.state))}
      marks={LABEL_MARKS}
      place={personLine ? PERSON_PLACE : LABEL_PLACE}
      state={state.value === "" && state.word === "" ? undefined : { ...state, by: stateBy }}
    />
  );
}

export function TreeLineLabel({ kind }: { readonly kind: LineKind }): ReactNode {
  const reader = useReader();
  const [today] = useState(() => new Date().toISOString());
  return (
    <RowLabel
      at={today}
      author={reader === undefined ? undefined : { kind: "person", name: reader, strong: true }}
      kind={kindOf(kind, false)}
      marks={LABEL_MARKS}
      place={kind === "post" ? PERSON_PLACE : LABEL_PLACE}
      state={kind === "post" ? undefined : HELD_STATE}
    />
  );
}
