import type { Ask } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { issueAsksQuery, whoAmIQuery } from "../../api/queries";
import {
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  sentenceCase,
} from "../issue-page/page-words";
import {
  RowLabelBox,
  type RowLabelKind,
  RowLabelLine,
  type RowLabelPlace,
  RowLabelRoom,
  RowLabelShown,
  RowLabelStack,
  type RowLabelState,
  RowLabelStateLine,
  StateWord,
} from "../issue-page/RowLabel";
import { checkStandingOf, standingState } from "./analyses/check-results";
import {
  askedBy,
  closedOf,
  isAskedBack,
  isOpenQuestion,
  isProposalKind,
  isRemoved,
  type TreeRow as Row,
  type RowKind,
  type RowSign,
} from "./assemble";
import type { LineKind } from "./tree-lines";
import { kindWord, stateWord, TREE_WORDS } from "./tree-words";

const LABEL_PLACE: RowLabelPlace = {
  box: "col-start-1 -col-end-1 row-start-2 flex min-w-0 flex-wrap items-center justify-end gap-x-2 py-1 text-xs @min-[300px]/tab:col-start-3 @min-[600px]/tree:col-start-4 @min-[600px]/tree:col-end-auto @min-[600px]/tree:row-[1/span_2] @min-[600px]/tree:block @min-[600px]/tree:self-start @min-[600px]/tree:py-0 @min-[600px]/tree:pl-3 @min-[600px]/tree:text-right",
  line: "flex flex-wrap items-baseline justify-end gap-x-2 @min-[600px]/tree:min-h-6 @min-[600px]/tree:content-center xl:@min-[600px]/tree:min-h-(--leading-prose)",
  state: "flex items-center justify-end font-semibold",
};

/**
 * A narrow tree draws the Answer button at the right end of the label, over the kind: a question's
 * kind stands last there and is as wide as the button, so the state beside it stays in sight.
 */
const QUESTION_PLACE: RowLabelPlace = {
  ...LABEL_PLACE,
  box: `${LABEL_PLACE.box} @max-[600px]/tree:flex-row-reverse @max-[600px]/tree:justify-start`,
  line: `${LABEL_PLACE.line} @max-[600px]/tree:min-w-23`,
};

const ANSWERING_PLACE: RowLabelPlace = {
  ...QUESTION_PLACE,
  line: `${QUESTION_PLACE.line} @max-[600px]/tree:opacity-0`,
};

function placeOf(kind: LineKind | RowKind, covered: boolean): RowLabelPlace {
  if (covered) return ANSWERING_PLACE;
  return kind === "question" ? QUESTION_PLACE : LABEL_PLACE;
}

const LABEL_MARKS: Readonly<Record<string, string>> = { "data-tree-label": "" };

const { types } = GLYPH_TOKENS;

export const SIGNS: Readonly<Record<string, RowSign>> = {
  artifact: { glyph: types.document, name: NODE_TYPE_NAMES.document },
  ask: { glyph: types.ask, name: TREE_WORDS.kinds.question },
  callout: { glyph: types.callout, name: NODE_TYPE_NAMES.callout },
  check: { glyph: types.check, name: TREE_WORDS.kinds.check },
  constraint: { glyph: types.requirement, name: TREE_WORDS.kinds.constraint },
  criteria: { glyph: types.requirement, name: "criteria" },
  criterion: { glyph: types.requirement, name: "criterion" },
  decision: { glyph: types.decision, name: NODE_TYPE_NAMES.decision },
  finding: { glyph: types.conclusion, name: "finding" },
  issue: { glyph: types.child_issue, name: NODE_TYPE_NAMES.child_issue },
  lens: { glyph: types.reading, name: "lens" },
  plan_task: { glyph: types.plan_task, name: NODE_TYPE_NAMES.plan_task },
  reading: { glyph: types.reading, name: NODE_TYPE_NAMES.reading },
  requirement: { glyph: types.requirement, name: TREE_WORDS.kinds.requirement },
  result: { glyph: types.result, name: NODE_TYPE_NAMES.result },
  risk: { glyph: types.callout, name: "risk" },
};

/** The acts' box: a settled or rejected row keeps the room they took, so nothing moves. */
export const ACT_BOX =
  "shrink-0 rounded-md border px-[9px] py-px text-xs leading-5 font-medium whitespace-nowrap";

type ClosedKind = keyof typeof TREE_WORDS.closed;

const ASK_GLYPHS = GLYPH_TOKENS.states.ask;

const QUESTION_WORDS: readonly string[] = [
  NODE_STATE_WORDS.ask.open,
  NODE_STATE_WORDS.ask.answered,
  sentenceCase(TREE_WORDS.askedBack),
  ...Object.values(TREE_WORDS.closed),
];

const PROPOSAL_WORDS: readonly string[] = [
  TREE_WORDS.states.proposed,
  TREE_WORDS.states.settled,
  TREE_WORDS.states.rejected,
  TREE_WORDS.states.overtaken,
  TREE_WORDS.states.withdrawn,
].map(sentenceCase);

function glyphOf(kind: RowKind): string | undefined {
  if (kind === "constraint") return undefined;
  return SIGNS[kind === "question" ? "ask" : kind]?.glyph;
}

function kindOf(kind: RowKind, sign?: RowSign): RowLabelKind | undefined {
  if (kind === "post" || kind === "answer") return undefined;
  return {
    glyph: sign?.glyph ?? glyphOf(kind),
    glyphUnnamed: true,
    name: kindWord({ kind, sign }),
    plain: true,
    tone: "context",
  };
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

export function closedKind(kind: string): ClosedKind {
  return kind === "declined" || kind === "retracted" ? kind : "resolved";
}

function questionState(row: Row, askedBack: boolean, reader: string | undefined): RowLabelState {
  const closed = closedOf(row);
  if (closed !== undefined) {
    const kind = closedKind(closed.kind);
    return { glyph: ASK_GLYPHS[kind], tone: "quiet", value: kind, word: TREE_WORDS.closed[kind] };
  }
  if (row.node.answer !== undefined) {
    return {
      glyph: ASK_GLYPHS.answered,
      tone: "quiet",
      value: "answered",
      word: NODE_STATE_WORDS.ask.answered,
    };
  }
  if (askedBack && row.by?.kind !== "user") {
    return {
      glyph: ASK_GLYPHS.open,
      tone: "quiet",
      value: "asked-back",
      word: sentenceCase(TREE_WORDS.askedBack),
    };
  }
  return {
    glyph: ASK_GLYPHS.open,
    tone: askedBack || askedBy(row, reader) ? "quiet" : "waiting",
    value: "unanswered",
    word: NODE_STATE_WORDS.ask.open,
  };
}

function stateOf(
  row: Row,
  askedBack: boolean,
  reader: string | undefined
): RowLabelState | undefined {
  if (row.kind === "question" && !isRemoved(row.state))
    return questionState(row, askedBack, reader);
  const standing = isRemoved(row.state) ? undefined : checkStandingOf(row.node);
  if (standing !== undefined) return standingState(standing);
  const word = stateWord(row.kind, row.state);
  if (word === "") return undefined;
  const tone = row.state === "proposed" ? "waiting" : "quiet";
  return { tone, value: row.state, word: sentenceCase(word) };
}

function RoomWord({ word, glyph }: { readonly word: string; readonly glyph: boolean }): ReactNode {
  return (
    <span className="col-start-1 row-start-1 inline-flex items-baseline gap-1">
      {glyph ? <span className="size-3 shrink-0 self-center" /> : null}
      <span className="before:content-[attr(data-room)]" data-room={word} />
    </span>
  );
}

/**
 * Room for every state an act of the reader's own can put the row in: the acts themselves while
 * the row waits for the reader, and each word that can take their place. It is drawn invisible
 * under the state, and its words are generated content, so no reader and no search finds them.
 */
function stateRoom(kind: LineKind | RowKind, acts: boolean): ReactNode {
  const question = kind === "question";
  if (!question && !(acts && isProposalKind(kind))) return undefined;
  return (
    <>
      {(question ? QUESTION_WORDS : PROPOSAL_WORDS).map((word) => (
        <RoomWord glyph={question} key={word} word={word} />
      ))}
      {question ? null : (
        <span className="col-start-1 row-start-1 flex items-center gap-1">
          {Object.values(TREE_WORDS.acts).map((word) => (
            <span
              className={`${ACT_BOX} before:content-[attr(data-room)]`}
              data-room={word}
              key={word}
            />
          ))}
        </span>
      )}
    </>
  );
}

const ANSWER_ROOM =
  "invisible col-start-4 row-start-1 hidden h-0 self-start overflow-hidden pl-3 text-right text-xs @min-[600px]/tree:block";

/**
 * An answer draws no label, but where the label stands at the right it keeps the width of its
 * question's label, drawn invisible and no higher than nothing: its words then end where its
 * question's choices end, so the answer field and the answer it becomes are cut at the same
 * right edge.
 */
function AnswerRoom(): ReactNode {
  return (
    <div aria-hidden className={ANSWER_ROOM} data-tree-label-room="">
      <div className={LABEL_PLACE.line}>
        <RoomWord glyph word={TREE_WORDS.kinds.question} />
      </div>
      <div className={LABEL_PLACE.state}>
        <RowLabelStack>{stateRoom("question", false)}</RowLabelStack>
      </div>
    </div>
  );
}

/**
 * The tree's label of a row or of the line being written: the kind on its first line and, under
 * it, what `children` hold (the state, or the acts while they wait for the reader), in front of
 * the room every state an act can bring needs.
 */
function TreeLabel({
  kind,
  sign,
  maySettle,
  covered = false,
  children,
}: {
  readonly kind: LineKind | RowKind;
  readonly sign?: RowSign | undefined;
  readonly maySettle: boolean;
  /** The Answer button stands over the kind in a narrow tree. */
  readonly covered?: boolean;
  readonly children?: ReactNode;
}): ReactNode {
  const room = stateRoom(kind, maySettle);
  const shown = children ?? null;
  const place = placeOf(kind, covered);
  return (
    <RowLabelBox marks={LABEL_MARKS} place={place}>
      <RowLabelLine kind={kindOf(kind, sign)} place={place} />
      {room === undefined && shown === null ? null : (
        <RowLabelStateLine place={place}>
          {room === undefined ? (
            shown
          ) : (
            <RowLabelStack>
              <RowLabelRoom>{room}</RowLabelRoom>
              {shown === null ? null : <RowLabelShown>{shown}</RowLabelShown>}
            </RowLabelStack>
          )}
        </RowLabelStateLine>
      )}
    </RowLabelBox>
  );
}

/** A row's label. `children` are the acts, which stand where the state stands while they wait. */
export function TreeRowLabel({
  row,
  issueKey,
  maySettle,
  answering = false,
  children,
}: {
  readonly row: Row;
  readonly issueKey: string;
  readonly maySettle: boolean;
  /** The person answers the row's question, and its Answer button stands over a narrow label's kind. */
  readonly answering?: boolean;
  readonly children?: ReactNode;
}): ReactNode {
  const reader = useReader();
  const askedBack = useAskedBack(issueKey, isOpenQuestion(row) ? row.node.id : undefined);
  const state = children == null ? stateOf(row, askedBack, reader) : undefined;
  if (kindOf(row.kind) === undefined && state === undefined && children == null) {
    return row.kind === "answer" ? <AnswerRoom /> : null;
  }
  return (
    <TreeLabel covered={answering} kind={row.kind} maySettle={maySettle} sign={row.sign}>
      {children ??
        (state === undefined ? null : <StateWord state={{ ...state, glyphUnnamed: true }} />)}
    </TreeLabel>
  );
}

export function TreeLineLabel({
  kind,
  maySettle,
}: {
  readonly kind: LineKind;
  readonly maySettle: boolean;
}): ReactNode {
  if (kindOf(kind) === undefined) return null;
  return <TreeLabel kind={kind} maySettle={maySettle} />;
}
