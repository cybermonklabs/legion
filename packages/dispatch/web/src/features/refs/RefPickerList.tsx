import { Icon, Listbox, ListboxRow } from "@legion/design/ui";
import { type ReactNode, type RefObject, useId, useLayoutEffect, useRef } from "react";
import { Timestamp, useRelativeTimeTick } from "../../components/list/age";
import { relativeTimeLabel } from "../../components/list/relative-time";
import { TruncatedText } from "../../components/TruncatedText";
import { useTooltips } from "../../components/tooltips";
import {
  selectedCardBg,
  surfaceMutedHoverBg,
  surfaceRecessedBg,
  textOptionDescription,
  textPrimaryOnSurface,
} from "../../theme/classes";
import { dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { placeInView } from "../doc/readers-place";
import { AgentName } from "./AgentName";
import { RefKindIcon } from "./kind-icons";
import { showInList, useListUnderField } from "./list-under-field";
import { PlainText } from "./plain-text";
import {
  REF_PICKER_DEFAULT_WORDS,
  REF_PICKER_TEXT_MAX,
  type RefPickerAgent,
  type RefPickerInsertion,
  type RefPickerRow,
  type RefPickerWords,
} from "./ref-picker";
import type { AgentStateWords } from "./SessionName";
import type { RefPicker } from "./useRefPicker";

const WRAPPED_LINE = `overflow-hidden text-xs [overflow-wrap:anywhere] ${textOptionDescription}`;

export function RefPickerParties({
  picker,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  picker: RefPicker;
  words?: RefPickerWords;
}): ReactNode {
  if (picker.parties === "listed") return null;
  if (picker.parties === "refilling") {
    return (
      <p
        className={`px-3 py-2 text-sm ${textMutedOnSurface}`}
        data-testid="agent-list-refilling"
        role="status"
      >
        {words.parties.refilling}
      </p>
    );
  }
  const danger = picker.parties === "unreachable";
  return (
    <p
      className={`px-3 py-2 text-sm ${danger ? dangerText : textMutedOnSurface}`}
      data-testid={danger ? "agent-list-unreachable" : "agent-list-loading"}
    >
      {words.parties[picker.parties]}
    </p>
  );
}

export function RefPickerNotes({
  picker,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  picker: RefPicker;
  words?: RefPickerWords;
}): ReactNode {
  const partiesUnknown = picker.parties === "refilling" || picker.parties === "unreachable";
  const state =
    picker.searchFailure !== undefined ||
    picker.state === "rows" ||
    (picker.state === "empty" && (partiesUnknown || picker.instruction !== undefined))
      ? undefined
      : picker.state;
  return (
    <>
      {picker.instruction === undefined ? null : (
        <p
          className={`px-3 py-2 text-xs ${textMutedOnSurface}`}
          data-testid="ref-picker-instruction"
        >
          {picker.instruction}
        </p>
      )}
      {picker.partsNote === undefined ? null : (
        <p className={`px-3 py-2 text-sm ${textMutedOnSurface}`} data-testid="ref-picker-no-parts">
          {picker.partsNote}
        </p>
      )}
      <RefPickerParties picker={picker} words={words} />
      {picker.searchFailure === undefined ? null : (
        <p className={`px-3 py-2 text-sm ${dangerText}`} role="status">
          {picker.searchFailure}
        </p>
      )}
      {state === undefined ? null : state === "unreachable" ? (
        <p className={`px-3 py-2 text-sm ${dangerText}`} data-testid="ref-picker-unreachable">
          {words.states.unreachable}
        </p>
      ) : (
        <p
          className={`px-3 py-2 text-sm ${textMutedOnSurface}`}
          data-testid={`ref-picker-${state}`}
        >
          {words.states[state]}
        </p>
      )}
    </>
  );
}

export function RefPartsControl({
  picker,
  row,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  picker: RefPicker;
  row: RefPickerRow;
  words?: RefPickerWords;
}): ReactNode {
  const tooltips = useTooltips();
  if (row.parts === undefined) return null;
  const { control } = words.parts[row.parts.kind];
  return (
    // biome-ignore lint/plugin/native-control: a second press inside an option of a list, whose words give way to an arrow where half of the option is too narrow for them; no shared button does that
    <button
      className={`relative flex max-w-[calc(50%-1.25rem)] shrink-0 items-center justify-center rounded-md text-xs font-medium any-pointer-coarse:before:absolute any-pointer-coarse:before:inset-x-0 any-pointer-coarse:before:top-1/2 any-pointer-coarse:before:h-11 any-pointer-coarse:before:-translate-y-1/2 ${textOptionDescription}`}
      onClick={(event) => {
        event.stopPropagation();
        picker.openParts(row.id);
      }}
      type="button"
    >
      <span className="relative flex h-6 min-w-0 flex-wrap overflow-hidden">
        <span
          aria-hidden="true"
          className="flex h-6 w-0 grow items-center justify-center overflow-hidden"
          title={tooltips ? control : undefined}
        >
          <Icon name="chevron-right" />
        </span>
        <span className="whitespace-nowrap px-2 py-1">{control}</span>
      </span>
    </button>
  );
}

function RowAgent({
  agent,
  className,
  marks,
}: {
  agent: RefPickerAgent;
  className?: string;
  marks?: AgentStateWords;
}): ReactNode {
  return (
    <span aria-label={agent.words} className={className} role="img">
      <AgentName
        kind="static"
        sessionId={agent.sessionId}
        stateWords={marks}
        storedTitle={agent.storedTitle}
      />
    </span>
  );
}

export function RefRowLabel({
  marks,
  row,
}: {
  marks?: AgentStateWords;
  row: RefPickerRow;
}): ReactNode {
  const className = `truncate font-medium ${textPrimaryOnSurface}`;
  if (row.kind === "agent" && row.agent !== undefined) {
    return <RowAgent agent={row.agent} className={className} marks={marks} />;
  }
  if (row.prose === undefined) return <span className={className}>{row.label}</span>;
  return (
    <PlainText
      markdown={row.prose.markdown}
      max={REF_PICKER_TEXT_MAX}
      source={row.prose.source}
      surface="ref-picker-row-label"
      taskComments={row.prose.taskComments}
      tree={row.prose.tree}
    >
      {(line) => <span className={className}>{line ?? row.label}</span>}
    </PlainText>
  );
}

export function DetailAndSeen({
  children,
  detail,
  now,
  seen,
}: {
  children?: ReactNode;
  detail: string;
  now?: number;
  seen?: string;
}): ReactNode {
  return (
    <>
      {children ?? detail}
      {seen === undefined ? null : (
        <>
          {detail === "" ? null : " · "}
          <Timestamp at={seen} now={now} />
        </>
      )}
    </>
  );
}

export function RefRowDetail({
  className,
  marks,
  row,
}: {
  className?: string;
  marks?: AgentStateWords;
  row: RefPickerRow;
}): ReactNode {
  const tooltips = useTooltips();
  useRelativeTimeTick(row.seen !== undefined);
  if (row.detail === "" && row.seen === undefined) return null;
  const now = Date.now();
  const words = (
    <DetailAndSeen detail={row.detail} now={now} seen={row.seen}>
      {row.kind === "role" && row.agent !== undefined ? (
        <>
          <RowAgent agent={row.agent} marks={marks} />
          {row.detail.slice(row.agent.words.length)}
        </>
      ) : null}
    </DetailAndSeen>
  );
  if (!tooltips) {
    return (
      <span className={className === undefined ? WRAPPED_LINE : `${className} ${WRAPPED_LINE}`}>
        {words}
      </span>
    );
  }
  const look = `text-xs ${textOptionDescription}`;
  return (
    <TruncatedText
      className={className === undefined ? look : `${className} ${look}`}
      title={[
        row.detail,
        row.seen === undefined ? "" : (relativeTimeLabel(new Date(row.seen), now) ?? row.seen),
      ]
        .filter((part) => part !== "")
        .join(" · ")}
    >
      {words}
    </TruncatedText>
  );
}

function sameRowContent(one: RefPickerRow, other: RefPickerRow | undefined): boolean {
  return (
    one === other ||
    (other !== undefined &&
      one.id === other.id &&
      one.kind === other.kind &&
      one.label === other.label &&
      one.detail === other.detail &&
      one.seen === other.seen &&
      one.held === other.held &&
      one.parts?.kind === other.parts?.kind &&
      one.agent?.sessionId === other.agent?.sessionId &&
      one.agent?.storedTitle === other.agent?.storedTitle &&
      one.agent?.words === other.agent?.words &&
      one.prose?.markdown === other.prose?.markdown)
  );
}

function sameRowsThrough(
  rows: readonly RefPickerRow[],
  previous: readonly RefPickerRow[],
  last: number
): boolean {
  for (let index = 0; index <= last; index++) {
    const row = rows[index];
    if (row === undefined || !sameRowContent(row, previous[index])) return false;
  }
  return true;
}

export function RefPickerList({
  field,
  id,
  layoutAbove,
  onTake,
  picker,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  field?: RefObject<HTMLTextAreaElement | null>;
  id?: string;
  layoutAbove?: string;
  onTake: (insertion: RefPickerInsertion) => void;
  picker: RefPicker;
  words?: RefPickerWords;
}): ReactNode {
  const rowIdPrefix = useId();
  const activeOption = useRef<HTMLDivElement | null>(null);
  const list = useRef<HTMLDivElement | null>(null);
  const tooltips = useTooltips();
  const placed = useRef<
    | {
        arrowMoves: number;
        index: number;
        layoutAbove: string | undefined;
        rows: readonly RefPickerRow[];
        words: RefPickerWords;
      }
    | undefined
  >(undefined);
  const activeIndex =
    picker.activeId === undefined ? -1 : picker.rows.findIndex((row) => row.id === picker.activeId);
  const follows = useListUnderField({
    field,
    layoutAbove,
    list,
    open: picker.open,
    option: activeOption,
  });
  useLayoutEffect(() => {
    if (!picker.open || activeIndex === -1) {
      placed.current = undefined;
      return;
    }
    const previous = placed.current;
    const moved = previous !== undefined && previous.arrowMoves !== picker.arrowMoves;
    if (
      previous !== undefined &&
      !moved &&
      previous.layoutAbove === layoutAbove &&
      previous.index === activeIndex &&
      previous.words.parts.blocks.control === words.parts.blocks.control &&
      previous.words.parts.documents.control === words.parts.documents.control &&
      sameRowsThrough(picker.rows, previous.rows, activeIndex)
    ) {
      return;
    }
    placed.current = {
      arrowMoves: picker.arrowMoves,
      index: activeIndex,
      layoutAbove,
      rows: picker.rows,
      words,
    };
    if (activeOption.current === null) return;
    if (follows(moved)) placeInView(activeOption.current, { block: "nearest" });
    else showInList(activeOption.current);
  }, [picker.open, picker.arrowMoves, activeIndex, picker.rows, layoutAbove, follows, words]);
  if (!picker.open) return null;
  const take = (id: string) => {
    const insertion = picker.take(id);
    if (insertion !== undefined) onTake(insertion);
  };
  const sessionOf = (one: RefPickerRow) =>
    one.kind === "agent" ? one.agent?.sessionId : undefined;
  const sessionLineId = (one: RefPickerRow) =>
    !tooltips && sessionOf(one) !== undefined ? `${rowIdPrefix}-${one.id}` : undefined;
  const sessionLine = (one: RefPickerRow) => {
    const id = sessionLineId(one);
    return id === undefined ? null : (
      <span aria-hidden="true" className={WRAPPED_LINE} id={id}>
        {sessionOf(one)}
      </span>
    );
  };
  const row = (one: RefPickerRow) => (
    <ListboxRow
      active={one.id === picker.activeId}
      aria-describedby={sessionLineId(one)}
      aria-disabled={one.held || undefined}
      className={`flex w-full items-center gap-2 rounded-lg px-3 py-1 text-left text-sm ${surfaceMutedHoverBg} ${
        one.id === picker.activeId ? selectedCardBg : ""
      }`}
      id={one.id}
      key={one.id}
      onClick={() => take(one.id)}
      onKeyDown={(event) => {
        if (event.key !== "Enter" && event.key !== " ") return;
        event.preventDefault();
        take(one.id);
      }}
      onMouseDown={(event) => event.preventDefault()}
      onMouseEnter={() => picker.highlight(one.id)}
      ref={one.id === picker.activeId ? activeOption : undefined}
      data-ref-kind={one.kind}
      title={tooltips ? sessionOf(one) : undefined}
    >
      <RefKindIcon kind={one.kind} />
      <span className="flex min-w-0 flex-1 flex-col">
        <RefRowLabel marks={words.marks} row={one} />
        <RefRowDetail marks={words.marks} row={one} />
        {sessionLine(one)}
      </span>
      {one.held ? null : <RefPartsControl picker={picker} row={one} words={words} />}
      {one.kind === "date" ? null : <span className="sr-only"> {words.kinds[one.kind]}</span>}
    </ListboxRow>
  );
  return (
    <Listbox
      aria-label={words.label}
      className={`relative z-(--layer-popup) max-h-[var(--picker-limit,13rem)] overflow-y-auto rounded-lg border p-1 ${surfaceRecessedBg}`}
      data-testid="ref-picker"
      id={id}
      ref={list}
    >
      {picker.rows.map(row)}
      <RefPickerNotes picker={picker} words={words} />
    </Listbox>
  );
}
