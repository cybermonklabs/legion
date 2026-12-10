import {
  memo,
  type ReactNode,
  type RefObject,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { PositionalSlots, TextLeaf, useKept, useTextLeaf, whileShown } from "../../components/kept";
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
import { PlainText } from "./plain-text";
import {
  REF_PICKER_DEFAULT_WORDS,
  REF_PICKER_TEXT_MAX,
  type RefPickerAgent,
  type RefPickerInsertion,
  type RefPickerRow,
  type RefPickerWords,
} from "./ref-picker";
import { relativeTimeLabel } from "./relative-time";
import type { AgentStateWords } from "./SessionName";
import { KeptTimestamp, Timestamp, useRelativeTimeTick } from "./Timestamp";
import type { RefPicker } from "./useRefPicker";

/** A line a picker row draws whole where its surface draws no tooltips (the issue page), in the
 *  stronger muted role: it breaks anywhere, since nothing on that surface could give back what an
 *  ellipsis cut. */
const WRAPPED_LINE = `overflow-hidden text-xs [overflow-wrap:anywhere] ${textOptionDescription}`;

/** The rows a closed list draws: none. */
const NO_ROWS: readonly RefPickerRow[] = [];

/** One note of the picker's, kept from the first time it says something while its list is mounted
 *  (`components/kept.tsx`): `text` is what it says, and while it says nothing (`text` undefined)
 *  it is hidden, with no words and no test id. Its role never changes, so a live region stays the
 *  one it was. */
function PickerNote({
  className,
  role,
  testId,
  text,
}: {
  className: string;
  role?: "status";
  testId?: string;
  text: string | undefined;
}): ReactNode {
  const note = useKept(text === undefined ? undefined : true);
  const leaf = useTextLeaf<HTMLParagraphElement>(text ?? "");
  return note === undefined ? null : (
    <p
      className={className}
      hidden={note.hidden}
      ref={leaf}
      role={role}
      {...whileShown(note, { "data-testid": testId })}
    />
  );
}

/**
 * What the agent and role rows' own source is, where those rows would be: the refilling notice
 * every view of the agent list says (`data-testid="agent-list-refilling"`, as `AgentListRefilling`
 * draws it), the list still loading, or the listener unreachable, in `words`. Every view that
 * reads the agent list says which holds rather than letting a missing row read as an absence, and
 * the picker lists those rows, so it says it too - in both the hosts that draw the picker's own
 * chrome. Each note is kept while the list is mounted, hidden while it says nothing
 * (`PickerNote`), and a list that is not `shown` says none of them.
 */
export function RefPickerParties({
  picker,
  shown,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  picker: RefPicker;
  /** Whether the list these notes are in is showing; a closed list says nothing. */
  shown: boolean;
  words?: RefPickerWords;
}): ReactNode {
  const parties = shown ? picker.parties : "listed";
  const unreachable = parties === "unreachable";
  return (
    <>
      <PickerNote
        className={`px-3 py-2 text-sm ${textMutedOnSurface}`}
        role="status"
        testId="agent-list-refilling"
        text={parties === "refilling" ? words.parties.refilling : undefined}
      />
      <PickerNote
        className={`px-3 py-2 text-sm ${unreachable ? dangerText : textMutedOnSurface}`}
        testId={unreachable ? "agent-list-unreachable" : "agent-list-loading"}
        text={parties === "loading" || unreachable ? words.parties[parties] : undefined}
      />
    </>
  );
}

/**
 * What the picker says below its rows, in both the hosts that draw its chrome, in `words`: what
 * the next two letters will add while the reader has typed too little for the search (the
 * instruction), that the row the reader opened holds no parts, where the agent and role rows' own
 * source stands (`RefPickerParties`), and the words of whichever listing state holds where there
 * are no rows. One component, so the shared field's list and the live composer's popover cannot
 * say it two ways. Every note is kept while the list is mounted and hidden while it says nothing
 * (`PickerNote`), so a note that comes or goes removes no node; a list that is not `shown` says
 * none of them.
 */
export function RefPickerNotes({
  picker,
  shown,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  picker: RefPicker;
  /** Whether the list these notes are in is showing; a closed list says nothing. */
  shown: boolean;
  words?: RefPickerWords;
}): ReactNode {
  // A failed registry cannot answer whether a party matches.
  const partiesUnknown = picker.parties === "refilling" || picker.parties === "unreachable";
  const state =
    !shown ||
    picker.searchFailure !== undefined ||
    picker.state === "rows" ||
    (picker.state === "empty" && (partiesUnknown || picker.instruction !== undefined))
      ? undefined
      : picker.state;
  return (
    <>
      <PickerNote
        className={`px-3 py-2 text-xs ${textMutedOnSurface}`}
        testId="ref-picker-instruction"
        text={shown ? picker.instruction : undefined}
      />
      <PickerNote
        className={`px-3 py-2 text-sm ${textMutedOnSurface}`}
        testId="ref-picker-no-parts"
        text={shown ? picker.partsNote : undefined}
      />
      <RefPickerParties picker={picker} shown={shown} words={words} />
      <PickerNote
        className={`px-3 py-2 text-sm ${dangerText}`}
        role="status"
        text={shown ? picker.searchFailure : undefined}
      />
      <PickerNote
        className={`px-3 py-2 text-sm ${state === "unreachable" ? dangerText : textMutedOnSurface}`}
        testId={state === undefined ? undefined : `ref-picker-${state}`}
        text={state === undefined ? undefined : words.states[state]}
      />
    </>
  );
}

/**
 * The control on a row that holds parts of its own - a node's blocks, an agent's conversation's
 * documents - which lists them beside the row, in both the hosts that draw the picker's chrome:
 * one control, so the shared field's list and the live composer's popover open a row's parts
 * the same way and by the same words (`words`). Pressing it is not a pick of its row. It is kept
 * on the row's slot from the first row with parts (`components/kept.tsx`), hidden with no words
 * where the row holds no parts or the slot draws no row (`row` undefined); a host that offers no
 * parts on a row hands it none.
 */
export function RefPartsControl({
  picker,
  row,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  picker: RefPicker;
  row: RefPickerRow | undefined;
  words?: RefPickerWords;
}): ReactNode {
  const parts = row?.parts;
  const control = useKept(parts === undefined ? undefined : true);
  const leaf = useTextLeaf<HTMLButtonElement>(
    parts === undefined ? "" : words.parts[parts.kind].control
  );
  return control === undefined ? null : (
    <button
      className={`shrink-0 rounded px-2 py-1 text-xs font-medium ${textOptionDescription}`}
      hidden={control.hidden}
      onClick={(event) => {
        event.stopPropagation();
        if (row !== undefined && parts !== undefined) picker.openParts(row.id);
      }}
      ref={leaf}
      type="button"
    />
  );
}

/**
 * The agent a party's row names (`RefPickerAgent`), drawn through `AgentName` with its running
 * state and no link, because a row is an option and a listbox owns only options. To assistive
 * technology it is one image named by the row's own words for the agent, whose state mark is no
 * part of it: that mark would otherwise put the state into the row's accessible name, before the
 * agent's name. It is kept on the row's slot (`components/kept.tsx`): hidden while the slot's row
 * names no agent here (`agent` undefined), with its `AgentName` mounted for the first agent the
 * slot draws and keeping the last one it drew, hidden too, while it is hidden.
 */
function RowAgent({
  agent,
  marks,
}: {
  agent: RefPickerAgent | undefined;
  /** The words the agent's state mark says (`RefPickerWords.marks`); with none, its own. */
  marks?: AgentStateWords;
}): ReactNode {
  const kept = useKept(agent);
  return kept === undefined ? null : (
    <span
      hidden={kept.hidden}
      {...whileShown(kept, { "aria-label": kept.value.words, role: "img" })}
    >
      <AgentName
        kept={kept}
        kind="static"
        sessionId={kept.value.sessionId}
        stateWords={marks}
        storedTitle={kept.value.storedTitle}
      />
    </span>
  );
}

/** The line a row's prose was last read as (`RefRowLabel`), with the row it was read for. */
interface ProseLine {
  readonly id: string;
  readonly text: string | undefined;
}

/** Hands the line `PlainText` read for row `id` to the label that draws it, and draws nothing:
 *  the reads keyed by row come and go with no node of the page. */
function ProseReport({
  id,
  line,
  onLine,
}: {
  id: string;
  line: string | undefined;
  onLine: (line: ProseLine) => void;
}): null {
  useLayoutEffect(() => onLine({ id, text: line }), [id, line, onLine]);
  return null;
}

/**
 * A row's words, in both the hosts that draw the picker's rows. A session's row is its session,
 * drawn as an agent (`RowAgent`). A row worded with a record's own text - a hit's matched words,
 * the head of a block - draws that text's plain-text projection from the tree the server read it
 * into (`PlainText`), since a row is an option the reader takes, which holds no link: its
 * formatting gone and each reference read as its target's name, never the Markdown it is written
 * in. Until the reader's engine answers, and for a row the server sent no tree for, it draws
 * `label` (`RefPickerRow.label`), which `headRefs` cut where no reference crosses the cut.
 *
 * The words and the agent are both kept on the row's slot (`components/kept.tsx`), one shown and
 * the other hidden, and a slot that draws no row (`row` undefined) shows neither. The projection is
 * read for each row anew (`key`), so a slot never draws a line read for the row it drew before;
 * the read draws nothing, and hands its line up (`ProseReport`).
 */
export function RefRowLabel({
  marks,
  row,
}: {
  marks?: AgentStateWords;
  row: RefPickerRow | undefined;
}): ReactNode {
  const [line, setLine] = useState<ProseLine | undefined>(undefined);
  const agent = row?.kind === "agent" ? row.agent : undefined;
  const prose = agent === undefined ? row?.prose : undefined;
  const rowId = row?.id;
  const read = line !== undefined && line.id === rowId ? line.text : undefined;
  const words =
    row === undefined || agent !== undefined
      ? ""
      : prose === undefined
        ? row.label
        : (read ?? row.label);
  // The words, from the first row worded with them, hidden while the row is an agent's.
  const worded = useKept(agent === undefined ? true : undefined);
  return (
    <span className={`truncate font-medium ${textPrimaryOnSurface}`}>
      {rowId === undefined || prose === undefined ? null : (
        <PlainText
          key={rowId}
          markdown={prose.markdown}
          max={REF_PICKER_TEXT_MAX}
          source={prose.source}
          surface="ref-picker-row-label"
          tree={prose.tree}
        >
          {(text) => <ProseReport id={rowId} line={text} onLine={setLine} />}
        </PlainText>
      )}
      {worded === undefined ? null : <TextLeaf hidden={worded.hidden} text={words} />}
      <RowAgent agent={agent} marks={marks} />
    </span>
  );
}

/**
 * A party's detail, then when its session was last seen as the `<Timestamp>` every other relative
 * time on the page is, after a ` · ` unless the detail is empty: the line New thread's chooser
 * draws under a party (`issue-page/threads/NewThread.tsx`), and a picker row's detail line kept
 * on its slot (`KeptDetailAndSeen`). `children` draws the detail where it is more than its words;
 * `now` is the clock reading a host's own text of the same time is measured from
 * (`TimestampProps.now`).
 */
export function DetailAndSeen({
  children,
  detail,
  now,
  seen,
}: {
  children?: ReactNode;
  detail: string;
  now?: number;
  /** When the session was last seen, ISO; a line with none draws the detail alone. */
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

/** `DetailAndSeen` for a picker row's slot (`components/kept.tsx`): `children`, the detail as the
 *  row draws and keeps it, as a role's row draws its holder as an agent, then the ` · ` and the
 *  time, which stay mounted whatever the row says from the first time it has a time, the time
 *  hidden while there is none (`KeptTimestamp`). */
function KeptDetailAndSeen({
  children,
  detail,
  now,
  seen,
}: {
  children: ReactNode;
  detail: string;
  now: number;
  /** When the session was last seen, ISO; undefined while the row has no time. */
  seen: string | undefined;
}): ReactNode {
  const seenLine = useKept(seen === undefined ? undefined : true);
  return (
    <>
      {children}
      {seenLine === undefined ? null : (
        <span hidden={seenLine.hidden}>
          <TextLeaf text={seenLine.hidden || detail === "" ? "" : " · "} />
          <KeptTimestamp at={seen} now={now} />
        </span>
      )}
    </>
  );
}

/**
 * A row's detail line, in both the hosts that draw the picker's rows: cut to the row's width,
 * with what it reads whole on its `title` for a pointer reader to hover for what was cut. A
 * surface with no tooltips (the issue page) carries no `title` for it (`useTooltips`), so there
 * the line is drawn whole (`WRAPPED_LINE`). A role's row starts its line with the session that
 * holds the role, which it draws as an agent (`RowAgent`), its state mark in `marks`. A party's
 * row ends it with when that session was last seen (`RefPickerRow.seen`), in either form, drawn
 * as the `<Timestamp>` every other relative time on the page is: the relative words, the exact
 * time on its `title` (`DetailAndSeen`). Where the line has a `title`, it ends in the same
 * relative words, so the line follows the tick `<Timestamp>` follows (`useRelativeTimeTick`)
 * and hands its `<Timestamp>` the clock reading the line's `title` is measured from: the two say
 * the same thing, on one subscription. A row with no detail draws its time alone, and one with
 * neither draws no line: the line is kept on the row's slot from the first time it draws one
 * (`components/kept.tsx`), hidden then, and hidden while the slot draws no row (`row` undefined).
 */
export function RefRowDetail({
  className,
  marks,
  row,
}: {
  /** The host's own classes for the line, before the look every host gives it. */
  className?: string;
  /** The words the agent's state mark says (`RefPickerWords.marks`); with none, its own. */
  marks?: AgentStateWords;
  row: RefPickerRow | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const seen = row?.seen;
  useRelativeTimeTick(seen !== undefined);
  const detail = row?.detail ?? "";
  const drawn = useKept(
    row !== undefined && (detail !== "" || seen !== undefined) ? true : undefined
  );
  const holder = row?.kind === "role" ? row.agent : undefined;
  const now = Date.now();
  if (drawn === undefined) return null;
  const words = (
    <KeptDetailAndSeen detail={detail} now={now} seen={seen}>
      <RowAgent agent={holder} marks={marks} />
      <TextLeaf text={holder === undefined ? detail : detail.slice(holder.words.length)} />
    </KeptDetailAndSeen>
  );
  if (!tooltips) {
    return (
      <span
        className={className === undefined ? WRAPPED_LINE : `${className} ${WRAPPED_LINE}`}
        hidden={drawn.hidden}
      >
        {words}
      </span>
    );
  }
  // The stronger muted role, which clears AA over the sky fill a highlighted row wears as well as
  // over `RefPickerList`'s own recessed surface.
  const look = `text-xs ${textOptionDescription}`;
  const seenWords = seen === undefined ? "" : (relativeTimeLabel(new Date(seen), now) ?? seen);
  const title = [detail, seenWords].filter((part) => part !== "").join(" · ");
  return (
    // The wrapper only hides the line: `contents` leaves the line itself the column's item, where
    // it is cut to the row's width.
    <span className="contents" hidden={drawn.hidden}>
      <TruncatedText
        className={className === undefined ? look : `${className} ${look}`}
        {...whileShown(drawn, { title })}
      >
        {words}
      </TruncatedText>
    </span>
  );
}

/** The row content that can change its height or the width available to its wrapped detail.
 *  Compare values, not row identity: filtering and search can rebuild unchanged rows. */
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

/**
 * One slot of the flat list (`PositionalSlots`), which draws `row`, the list's row at the slot's
 * place. While the list has no row there the slot is hidden, with no option role, no id, no
 * selection and no action (`components/kept.tsx`).
 *
 * The row's groups, in this order: the kind's icon; the row's words - its label, its detail line,
 * and on a surface with no tooltips the session's full id; the control that lists its parts,
 * which a held row does not offer; and the kind's name, for assistive technology alone.
 */
function RefPickerSlotView({
  active,
  activeOption,
  lineId,
  onTake,
  picker,
  row,
  tooltips,
  words,
}: {
  /** Whether `row` is the highlighted row. */
  active: boolean;
  /** What the list reads the highlighted row's element through, to place it in view
   *  (`RefPickerList`): the slot hands it its element while it draws that row. */
  activeOption: RefObject<HTMLDivElement | null>;
  /** The id of the line that draws the session's full id under the row, where it draws one. */
  lineId: string | undefined;
  onTake: (id: string) => void;
  picker: RefPicker;
  row: RefPickerRow | undefined;
  tooltips: boolean;
  words: RefPickerWords;
}): ReactNode {
  const session = row?.kind === "agent" ? row.agent?.sessionId : undefined;
  const slot = useKept(row === undefined ? undefined : true);
  const sessionLine = useKept(lineId);
  // A slot is first drawn for a row (`PositionalSlots`), so it always keeps one.
  if (slot === undefined) return null;
  return (
    // A row is a `div`, not a `button`: a row that holds parts carries the control that lists
    // them, and a button inside a button is no button at all. A session's row has the session's
    // full id as its title, which is its tooltip and, beside the words that name the row, its
    // accessible description: its name can be the short form `session:<8>…`, which two sessions
    // may share.
    // That holds where the surface draws tooltips. Where it draws none (the issue page), the row
    // carries no title. It draws the full id on screen instead, as a line under its detail
    // (`lineId`), and that line is its description.
    // biome-ignore lint/a11y/noStaticElementInteractions: the slot is an option while it draws a row, and its role, selection and actions follow that row; a slot that draws none is hidden with no role, so nothing reads or picks it.
    <div
      aria-describedby={lineId}
      className={`flex min-h-11 w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-sm ${surfaceMutedHoverBg} ${
        active ? selectedCardBg : ""
      }`}
      hidden={slot.hidden}
      onClick={() => {
        if (row !== undefined) onTake(row.id);
      }}
      onKeyDown={(event) => {
        if (row === undefined || (event.key !== "Enter" && event.key !== " ")) return;
        event.preventDefault();
        onTake(row.id);
      }}
      onMouseDown={(event) => event.preventDefault()}
      onMouseEnter={() => {
        if (row !== undefined) picker.highlight(row.id);
      }}
      ref={active ? activeOption : undefined}
      tabIndex={-1}
      {...whileShown(slot, {
        "aria-disabled": row?.held || undefined,
        "aria-selected": active,
        "data-ref-kind": row?.kind,
        id: row?.id,
        role: "option",
        title: tooltips ? session : undefined,
      })}
    >
      <RefKindIcon kept kind={row?.kind} />
      <span className="flex min-w-0 flex-1 flex-col">
        <RefRowLabel marks={words.marks} row={row} />
        <RefRowDetail marks={words.marks} row={row} />
        {sessionLine === undefined ? null : (
          // The session's full id, quiet and wrapped whole, hidden from assistive technology so
          // its words are no part of the row's name: the row names it in `aria-describedby`,
          // which reads a line it names even when that line is hidden.
          <TextLeaf
            aria-hidden="true"
            className={WRAPPED_LINE}
            hidden={sessionLine.hidden}
            text={sessionLine.hidden ? "" : (session ?? "")}
            {...whileShown(sessionLine, { id: sessionLine.value })}
          />
        )}
      </span>
      <RefPartsControl
        picker={picker}
        row={row === undefined || row.held === true ? undefined : row}
        words={words}
      />
      <TextLeaf className="sr-only" text={row === undefined ? "" : ` ${words.kinds[row.kind]}`} />
    </div>
  );
}

/** `RefPickerSlotView`, drawn again on a key only where what it draws can change. A slot that
 *  draws no row is handed no `active` and no `lineId`, which the list derives from the row, and
 *  reads nothing of the picker, of `onTake` or of `activeOption`, whose every use asks for a row
 *  first; so while it draws none it is drawn again only for other words or tooltips. */
const RefPickerSlot = memo(
  RefPickerSlotView,
  (before, after) =>
    before.row === undefined &&
    after.row === undefined &&
    before.tooltips === after.tooltips &&
    before.words === after.words
);

/**
 * The reference picker's flat list. The host owns the field and applies each insertion. Until
 * it first opens the list draws nothing, so a box whose list never opens holds no hidden list.
 * From its first opening it stays mounted with the box, drawn in slots that stay too
 * (`components/kept.tsx`): a key that filters, reranks or empties the rows, closes the list or
 * opens it again changes what the slots and notes say, and the closed list is hidden. The first
 * opening only adds nodes.
 */
export function RefPickerList({
  id,
  layoutAbove,
  onTake,
  picker,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  /** What the box that opened it points `aria-controls` at, so the two are one widget to a
   *  reader who cannot see them. */
  id?: string;
  /** What the host draws above this list in the page's flow, as one value that changes whenever
   *  that content can change height: a field's fitted height and the target chips under it. A
   *  change places the active row again; equal values need no geometry read to check for a move. */
  layoutAbove?: string;
  /** Applies the pick to the host's own draft: the picker decides what to write and where, and
   *  the host writes it. */
  onTake: (insertion: RefPickerInsertion) => void;
  picker: RefPicker;
  /** The words the list draws - its accessible name, its states, its rows' parts controls - as
   *  the host's picker was given them (`RefPickerOptions.words`). */
  words?: RefPickerWords;
}): ReactNode {
  const rowIdPrefix = useId();
  // The element of the slot that draws the active row (`RefPickerSlotView`); none while the list
  // is closed, since a closed list draws no row.
  const activeOption = useRef<HTMLDivElement | null>(null);
  // A row's detail wraps on surfaces with no tooltips, and a session's full id adds a line.
  const tooltips = useTooltips();
  const placed = useRef<
    | {
        index: number;
        layoutAbove: string | undefined;
        rows: readonly RefPickerRow[];
        words: RefPickerWords;
      }
    | undefined
  >(undefined);
  const activeIndex =
    picker.activeId === undefined ? -1 : picker.rows.findIndex((row) => row.id === picker.activeId);
  // A composer draws this list in the page's flow. Record its moves through `placeInView` so
  // landing corrections can distinguish them from the reader's own scroll.
  // Content above the list or a refresh can move the active row without changing its id or index.
  // Compare the host's layout value and the ordered prefix, without measuring unchanged typing.
  useLayoutEffect(() => {
    if (!picker.open || activeIndex === -1) {
      placed.current = undefined;
      return;
    }
    const previous = placed.current;
    if (
      previous !== undefined &&
      previous.layoutAbove === layoutAbove &&
      previous.index === activeIndex &&
      previous.words.parts.blocks.control === words.parts.blocks.control &&
      previous.words.parts.documents.control === words.parts.documents.control &&
      sameRowsThrough(picker.rows, previous.rows, activeIndex)
    ) {
      return;
    }
    placed.current = {
      index: activeIndex,
      layoutAbove,
      rows: picker.rows,
      words,
    };
    if (activeOption.current !== null) {
      placeInView(activeOption.current, { block: "nearest" });
    }
  }, [picker.open, activeIndex, picker.rows, layoutAbove, words]);
  // The list from its first opening, hidden while it is closed.
  const opened = useKept(picker.open ? true : undefined);
  if (opened === undefined) return null;
  const rows = opened.hidden ? NO_ROWS : picker.rows;
  const take = (rowId: string) => {
    const insertion = picker.take(rowId);
    if (insertion !== undefined) onTake(insertion);
  };
  return (
    <div
      className={`max-h-52 overflow-y-auto rounded-lg border p-1 ${surfaceRecessedBg}`}
      hidden={opened.hidden}
      {...whileShown(opened, {
        "aria-label": words.label,
        "data-testid": "ref-picker",
        id,
        role: "listbox",
      })}
    >
      {/* The slots' own box, so a slot the list adds is appended after the last one. */}
      <div>
        <PositionalSlots
          count={rows.length}
          slot={(index) => {
            const row: RefPickerRow | undefined = rows[index];
            return (
              <RefPickerSlot
                active={row !== undefined && row.id === picker.activeId}
                activeOption={activeOption}
                // A session's row on a surface with no tooltips draws the session's full id as a
                // line of its own, under its detail, which is the row's description.
                lineId={
                  !tooltips && row?.kind === "agent" && row.agent !== undefined
                    ? `${rowIdPrefix}-${row.id}`
                    : undefined
                }
                onTake={take}
                picker={picker}
                row={row}
                tooltips={tooltips}
                words={words}
              />
            );
          }}
        />
      </div>
      <RefPickerNotes picker={picker} shown={!opened.hidden} words={words} />
    </div>
  );
}
