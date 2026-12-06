import { type ReactNode, useId } from "react";

import {
  PickerGrid,
  PickerGridNote,
  PickerGridRow,
  PickerGridRows,
} from "../../components/PickerGrid";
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
import { Timestamp, useRelativeTimeTick } from "./Timestamp";
import type { RefPicker } from "./useRefPicker";

/** A line a picker row draws whole where its surface draws no tooltips (the issue page), in the
 *  stronger muted role: it breaks anywhere, since nothing on that surface could give back what an
 *  ellipsis cut. */
const WRAPPED_LINE = `overflow-hidden text-xs [overflow-wrap:anywhere] ${textOptionDescription}`;

/**
 * What the agent and role rows' own source is, where those rows would be: the refilling notice
 * every view of the agent list says (`data-testid="agent-list-refilling"`, as `AgentListRefilling`
 * draws it), the list still loading, or the listener unreachable, in `words`. Every view that
 * reads the agent list says which holds rather than letting a missing row read as an absence, and
 * the picker lists those rows, so it says it too - in both the hosts that draw the picker's own
 * chrome. It is a line of the picker's grid that offers no choice (`PickerGridNote`).
 */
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
      <PickerGridNote>
        <p
          className={`px-3 py-2 text-sm ${textMutedOnSurface}`}
          data-testid="agent-list-refilling"
          role="status"
        >
          {words.parties.refilling}
        </p>
      </PickerGridNote>
    );
  }
  const danger = picker.parties === "unreachable";
  return (
    <PickerGridNote>
      <p
        className={`px-3 py-2 text-sm ${danger ? dangerText : textMutedOnSurface}`}
        data-testid={danger ? "agent-list-unreachable" : "agent-list-loading"}
      >
        {words.parties[picker.parties]}
      </p>
    </PickerGridNote>
  );
}

/**
 * What the picker says below its rows, in both the hosts that draw its chrome, in `words`: what
 * the next two letters will add while the reader has typed too little for the search (the
 * instruction), that the row the reader opened holds no parts, where the agent and role rows' own
 * source stands (`RefPickerParties`), and the words of whichever listing state holds where there
 * are no rows. One component, so the shared field's list and the live composer's popover cannot
 * say it two ways. Each line is a line of the picker's grid that offers no choice
 * (`PickerGridNote`).
 */
export function RefPickerNotes({
  picker,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  picker: RefPicker;
  words?: RefPickerWords;
}): ReactNode {
  // A failed registry cannot answer whether a party matches.
  const partiesUnknown = picker.parties === "refilling" || picker.parties === "unreachable";
  const state =
    picker.searchFailure !== undefined ||
    picker.state === "rows" ||
    (picker.state === "empty" && (partiesUnknown || picker.instruction !== undefined))
      ? undefined
      : picker.state;
  return (
    <PickerGridRows>
      {picker.instruction === undefined ? null : (
        <PickerGridNote>
          <p
            className={`px-3 py-2 text-xs ${textMutedOnSurface}`}
            data-testid="ref-picker-instruction"
          >
            {picker.instruction}
          </p>
        </PickerGridNote>
      )}
      {picker.partsNote === undefined ? null : (
        <PickerGridNote>
          <p
            className={`px-3 py-2 text-sm ${textMutedOnSurface}`}
            data-testid="ref-picker-no-parts"
          >
            {picker.partsNote}
          </p>
        </PickerGridNote>
      )}
      <RefPickerParties picker={picker} words={words} />
      {picker.searchFailure === undefined ? null : (
        <PickerGridNote>
          <p className={`px-3 py-2 text-sm ${dangerText}`} role="status">
            {picker.searchFailure}
          </p>
        </PickerGridNote>
      )}
      {state === undefined ? null : (
        <PickerGridNote>
          {state === "unreachable" ? (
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
        </PickerGridNote>
      )}
    </PickerGridRows>
  );
}

/**
 * The control on a row that holds parts of its own - a node's blocks, an agent's conversation's
 * documents - which lists them beside the row, in both the hosts that draw the picker's chrome:
 * one control, so the shared field's list and the live composer's popover open a row's parts
 * the same way and by the same words (`words`). Each host draws it in the row's second cell
 * (`PickerGridRow`'s `action`). Pressing it is not a pick of its row.
 */
export function RefPartsControl({
  picker,
  row,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  picker: RefPicker;
  row: RefPickerRow;
  words?: RefPickerWords;
}): ReactNode {
  if (row.parts === undefined) return null;
  return (
    <button
      className={`shrink-0 rounded px-2 py-1 text-xs font-medium ${textOptionDescription}`}
      onClick={(event) => {
        event.stopPropagation();
        picker.openParts(row.id);
      }}
      type="button"
    >
      {words.parts[row.parts.kind].control}
    </button>
  );
}

/**
 * The agent a party's row names (`RefPickerAgent`), drawn through `AgentName` with its running
 * state and no link, because a row is a choice the reader takes: a press on it picks the row, so
 * a link inside it would be a second action under the same press. To assistive technology it is
 * one image named by the row's own words for the agent, whose state mark is no part of it: that
 * mark would otherwise put the state into the row's accessible name, before the agent's name.
 */
function RowAgent({
  agent,
  className,
  marks,
}: {
  agent: RefPickerAgent;
  className?: string;
  /** The words the agent's state mark says (`RefPickerWords.marks`); with none, its own. */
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

/**
 * A row's words, in both the hosts that draw the picker's rows. A session's row is its session,
 * drawn as an agent (`RowAgent`). A row worded with a record's own text - a hit's matched words,
 * the head of a block - draws that text's plain-text projection from the tree the server read it
 * into (`PlainText`), since a row is a choice the reader takes, which holds no link: its
 * formatting gone and each reference read as its target's name, never the Markdown it is written
 * in. Until the reader's engine answers, and for a row the server sent no tree for, it draws
 * `label` (`RefPickerRow.label`), which `headRefs` cut where no reference crosses the cut.
 */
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
      tree={row.prose.tree}
    >
      {(line) => <span className={className}>{line ?? row.label}</span>}
    </PlainText>
  );
}

/**
 * A party's detail, then when its session was last seen as the `<Timestamp>` every other relative
 * time on the page is, after a ` · ` unless the detail is empty: a picker row's detail line
 * (`RefRowDetail`) and the line New thread's chooser draws under a party
 * (`issue-page/threads/NewThread.tsx`). `children` draws the detail where it is more than its
 * words, as a role's row draws its holder as an agent; `now` is the clock reading a host's own
 * text of the same time is measured from (`TimestampProps.now`).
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
 * neither draws no line.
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
  // The stronger muted role, which clears AA over the sky fill a highlighted row wears as well as
  // over `RefPickerList`'s own recessed surface.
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

/**
 * The reference picker's flat list, drawn as the shared picker grid (`PickerGrid`): a row for
 * each choice, then the picker's notes as lines that offer no choice (`RefPickerNotes`). The host
 * owns the field and applies each insertion.
 */
export function RefPickerList({
  id,
  onTake,
  picker,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  /** What the box that opened it points `aria-controls` at, so the two are one widget to a
   *  reader who cannot see them: the grid's id. */
  id?: string;
  /** Applies the pick to the host's own draft: the picker decides what to write and where, and
   *  the host writes it. */
  onTake: (insertion: RefPickerInsertion) => void;
  picker: RefPicker;
  /** The words the list draws - its accessible name, its states, its rows' parts controls - as
   *  the host's picker was given them (`RefPickerOptions.words`). */
  words?: RefPickerWords;
}): ReactNode {
  const rowIdPrefix = useId();
  // A row's detail is cut to one line, and its `title` gives the whole detail back. A surface
  // with no tooltips (the issue page) carries no `title` (`useTooltips`), so there the detail is
  // drawn whole (`RefRowDetail`), and a session's row draws its full id as a line (below).
  const tooltips = useTooltips();
  if (!picker.open) return null;
  const take = (id: string) => {
    const insertion = picker.take(id);
    if (insertion !== undefined) onTake(insertion);
  };
  const sessionOf = (one: RefPickerRow) =>
    one.kind === "agent" ? one.agent?.sessionId : undefined;
  // A session's row on a surface with no tooltips draws the session's full id as a line of its
  // own, under its detail, quiet and wrapped whole: no tooltip on that surface could give back
  // what an ellipsis cut. The line is hidden from assistive technology, so its words are no part
  // of the row's name. The row names it in `aria-describedby`, which reads a line it names even
  // when that line is hidden, so the id is still the row's description.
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
    // A row is a grid row (`PickerGridRow`): its words in the first cell, and the control that
    // lists its parts, where it holds any, in a cell of its own. A session's row has the session's
    // full id as its title, which is its tooltip and, beside the words that name the row, its
    // accessible description: its name can be the short form `session:<8>…`, which two sessions
    // may share.
    // That holds where the surface draws tooltips. Where it draws none (the issue page), the row
    // carries no title. It draws the full id on screen instead, as a line under its detail
    // (`sessionLine`), and that line is its description.
    <PickerGridRow
      action={
        one.held || one.parts === undefined ? undefined : (
          <RefPartsControl picker={picker} row={one} words={words} />
        )
      }
      aria-describedby={sessionLineId(one)}
      aria-disabled={one.held || undefined}
      aria-selected={one.id === picker.activeId}
      className={`flex min-h-11 w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-sm ${surfaceMutedHoverBg} ${
        one.id === picker.activeId ? selectedCardBg : ""
      }`}
      id={one.id}
      key={one.id}
      onClick={() => take(one.id)}
      onKeyDown={(event) => {
        if (event.target !== event.currentTarget || (event.key !== "Enter" && event.key !== " "))
          return;
        event.preventDefault();
        take(one.id);
      }}
      onMouseDown={(event) => event.preventDefault()}
      onMouseEnter={() => picker.highlight(one.id)}
      // The active row is kept in view through the call that records the move (`placeInView`,
      // `features/doc/readers-place.ts`): a composer draws this list in the page's own flow, so a
      // row near the list's edge can move the page or the Inbox's reading column, which a landing
      // correction watches.
      ref={
        one.id === picker.activeId
          ? (element) => {
              if (element !== null) placeInView(element, { block: "nearest" });
            }
          : undefined
      }
      data-ref-kind={one.kind}
      tabIndex={-1}
      title={tooltips ? sessionOf(one) : undefined}
    >
      <RefKindIcon kind={one.kind} />
      <span className="flex min-w-0 flex-1 flex-col">
        <RefRowLabel marks={words.marks} row={one} />
        <RefRowDetail marks={words.marks} row={one} />
        {sessionLine(one)}
      </span>
      <span className="sr-only"> {words.kinds[one.kind]}</span>
    </PickerGridRow>
  );
  return (
    <PickerGrid
      aria-label={words.label}
      className={`max-h-52 overflow-y-auto rounded-lg border p-1 ${surfaceRecessedBg}`}
      data-testid="ref-picker"
      id={id}
    >
      <PickerGridRows>{picker.rows.map(row)}</PickerGridRows>
      <RefPickerNotes picker={picker} words={words} />
    </PickerGrid>
  );
}
