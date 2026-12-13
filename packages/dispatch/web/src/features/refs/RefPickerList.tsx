import { Button, Listbox, ListOption, Tooltip } from "@legion/design";
import { POPUP_SURFACE_CLASS } from "@legion/design/components/recipes";
import { useTooltips } from "@legion/design/components/surface";
import { VirtualOptionTooltips } from "@legion/design/components/Tooltip";
import { placeInView } from "@legion/design/shell/readers-place";
import {
  selectedCardBg,
  surfaceMutedHoverBg,
  textOptionDescription,
  textPrimaryOnSurface,
} from "@legion/design/theme/classes";
import { dangerText, textMutedOnSurface } from "@legion/design/theme/shell-classes";
import { Fragment, type ReactNode, type RefObject, useId, useLayoutEffect, useRef } from "react";
import { AgentName } from "./AgentName";
import { useAgentRegistry } from "./agent-registry";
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
import {
  type AgentStateWords,
  agentStateReading,
  resolveAgent,
  sessionIdTooltip,
} from "./SessionName";
import { fullTimeLabel, Timestamp, useRelativeTimeTick } from "./Timestamp";
import type { RefPicker } from "./useRefPicker";

/** A line a picker row draws whole where its surface draws no tooltips (the issue page), in the
 *  stronger muted role: it breaks anywhere, since nothing on that surface could give back what an
 *  ellipsis cut. */
const WRAPPED_LINE = `overflow-hidden type-meta [overflow-wrap:anywhere] ${textOptionDescription}`;

/**
 * What the agent and role rows' own source is, where those rows would be: the refilling notice
 * every view of the agent list says (`data-testid="agent-list-refilling"`, as `AgentListRefilling`
 * draws it), the list still loading, or the listener unreachable, in `words`. Every view that
 * reads the agent list says which holds rather than letting a missing row read as an absence, and
 * the picker lists those rows, so it says it too - in both the hosts that draw the picker's own
 * chrome.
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
      <p
        className={`px-3 py-2 type-body ${textMutedOnSurface}`}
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
      className={`px-3 py-2 type-body ${danger ? dangerText : textMutedOnSurface}`}
      data-testid={danger ? "agent-list-unreachable" : "agent-list-loading"}
    >
      {words.parties[picker.parties]}
    </p>
  );
}

/**
 * What the picker says below its rows, in both the hosts that draw its chrome, in `words`: what
 * the next two letters will add while the reader has typed too little for the search (the
 * instruction), that the row the reader opened holds no parts, where the agent and role rows' own
 * source stands (`RefPickerParties`), and the words of whichever listing state holds where there
 * are no rows. One component, so the shared field's list and the live composer's popover cannot
 * say it two ways.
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
    <>
      {picker.instruction === undefined ? null : (
        <p
          className={`px-3 py-2 type-meta ${textMutedOnSurface}`}
          data-testid="ref-picker-instruction"
        >
          {picker.instruction}
        </p>
      )}
      {picker.partsNote === undefined ? null : (
        <p
          className={`px-3 py-2 type-body ${textMutedOnSurface}`}
          data-testid="ref-picker-no-parts"
        >
          {picker.partsNote}
        </p>
      )}
      <RefPickerParties picker={picker} words={words} />
      {picker.searchFailure === undefined ? null : (
        <p className={`px-3 py-2 type-body ${dangerText}`} role="status">
          {picker.searchFailure}
        </p>
      )}
      {state === undefined ? null : state === "unreachable" ? (
        <p className={`px-3 py-2 type-body ${dangerText}`} data-testid="ref-picker-unreachable">
          {words.states.unreachable}
        </p>
      ) : (
        <p
          className={`px-3 py-2 type-body ${textMutedOnSurface}`}
          data-testid={`ref-picker-${state}`}
        >
          {words.states[state]}
        </p>
      )}
    </>
  );
}

/**
 * The control on a row that holds parts of its own - a node's blocks, an agent's conversation's
 * documents - which lists them beside the row, in both the hosts that draw the picker's chrome:
 * one control, so the shared field's list and the live composer's popover open a row's parts
 * the same way and by the same words (`words`). Pressing it is not a pick of its row.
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
    <Button
      variant="ghost"
      className={`shrink-0 ${textOptionDescription}`}
      onClick={(event) => {
        event.stopPropagation();
        picker.openParts(row.id);
      }}
    >
      {words.parts[row.parts.kind].control}
    </Button>
  );
}

/**
 * The agent a party's row names (`RefPickerAgent`), drawn through `AgentName` with its running
 * state and no link, because a row is an option and a listbox owns only options. To assistive
 * technology it is one image named by the row's own words for the agent, whose state mark is no
 * part of it: that mark would otherwise put the state into the row's accessible name, before the
 * agent's name.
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
 * into (`PlainText`), since a row is an option the reader takes, which holds no link: its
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

function refRowDetailReading(row: RefPickerRow, now: number): string {
  return [
    row.detail,
    row.seen === undefined ? "" : (relativeTimeLabel(new Date(row.seen), now) ?? row.seen),
  ]
    .filter((part) => part !== "")
    .join(" · ");
}

function RefRowFacts({
  id,
  marks,
  now,
  row,
}: {
  id: string;
  marks: AgentStateWords | undefined;
  now: number;
  row: RefPickerRow;
}): ReactNode {
  const agent =
    row.kind === "agent" || (row.kind === "role" && (row.detail !== "" || row.seen !== undefined))
      ? row.agent
      : undefined;
  const registry = useAgentRegistry(agent !== undefined);
  const named =
    agent === undefined
      ? undefined
      : resolveAgent(
          {
            sessionId: agent.sessionId,
            storedTitle: agent.storedTitle,
          },
          registry
        );
  const date = row.seen === undefined ? undefined : new Date(row.seen);
  const facts: readonly [string, string | undefined][] = [
    [
      "features/refs/RefPickerList.tsx::RefPickerList",
      row.kind === "agent" ? row.agent?.sessionId : undefined,
    ],
    [
      "features/refs/SessionName.tsx::AgentStateMark",
      agent === undefined
        ? undefined
        : agentStateReading(
            registry.state(agent.sessionId),
            registry.lastSeen(agent.sessionId),
            marks,
            now
          ),
    ],
    [
      "features/refs/SessionName.tsx::SessionSpan",
      named === undefined || agent === undefined
        ? undefined
        : sessionIdTooltip(named.name, agent.sessionId),
    ],
    [
      "features/refs/Timestamp.tsx::Timestamp",
      date === undefined || Number.isNaN(date.getTime()) ? undefined : fullTimeLabel(date),
    ],
  ];
  return (
    <span aria-hidden="true" className={`${WRAPPED_LINE} flex flex-col`} id={id}>
      {facts.map(([contributorId, reading]) =>
        reading === undefined || reading.trim() === "" ? null : (
          <Fragment key={contributorId}>
            <span data-tooltip-contributor={contributorId}>{reading}</span>{" "}
          </Fragment>
        )
      )}
    </span>
  );
}

/** A row's detail follows the timestamp's shared tick so its tooltip and visible age agree.
 *  Tooltip-free surfaces wrap the whole detail instead of cutting words they cannot recover. */
export function RefRowDetail({
  className,
  id,
  now: reading,
  marks,
  row,
}: {
  /** The host's own classes for the line, before the look every host gives it. */
  className?: string;
  id?: string;
  now?: number;
  /** The words the agent's state mark says (`RefPickerWords.marks`); with none, its own. */
  marks?: AgentStateWords;
  row: RefPickerRow;
}): ReactNode {
  const tooltips = useTooltips();
  useRelativeTimeTick(row.seen !== undefined && reading === undefined);
  if (row.detail === "" && row.seen === undefined) return null;
  const now = reading ?? Date.now();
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
      <span
        className={className === undefined ? WRAPPED_LINE : `${className} ${WRAPPED_LINE}`}
        data-tooltip-contributor="features/refs/RefPickerList.tsx::RefRowDetail"
        id={id}
      >
        {words}
      </span>
    );
  }
  // The stronger muted role, which clears AA over the sky fill a highlighted row wears as well as
  // over `RefPickerList`'s own recessed surface.
  const look = `type-meta ${textOptionDescription}`;
  return (
    <Tooltip
      content={refRowDetailReading(row, now)}
      contributorId="features/refs/RefPickerList.tsx::RefRowDetail"
    >
      <span className={`truncate ${className === undefined ? look : `${className} ${look}`}`}>
        {words}
      </span>
    </Tooltip>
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
 * The reference picker's flat list. The host owns the field and applies each insertion.
 */
export function RefPickerList({
  id,
  keyboardOwner,
  layoutAbove,
  onTake,
  picker,
  words = REF_PICKER_DEFAULT_WORDS,
}: {
  /** What the box that opened it points `aria-controls` at, so the two are one widget to a
   *  reader who cannot see them. */
  id?: string;
  keyboardOwner?: HTMLElement | RefObject<HTMLElement | null> | null;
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
  const activeOption = useRef<HTMLDivElement | null>(null);
  const optionRefs = useRef(new Map<string, { current: HTMLDivElement | null }>());
  const optionRefOf = (rowId: string) => {
    let ref = optionRefs.current.get(rowId);
    if (ref === undefined) {
      ref = { current: null };
      optionRefs.current.set(rowId, ref);
    }
    return ref;
  };
  // A row's detail wraps on surfaces with no tooltips, and a session's full id adds a line.
  const tooltips = useTooltips();
  useRelativeTimeTick(
    picker.open &&
      !tooltips &&
      picker.rows.some((row) => row.seen !== undefined || row.agent !== undefined)
  );
  const now = Date.now();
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
  if (!picker.open) return null;
  const take = (id: string) => {
    const insertion = picker.take(id);
    if (insertion !== undefined) onTake(insertion);
  };
  const sessionOf = (one: RefPickerRow) =>
    one.kind === "agent" ? one.agent?.sessionId : undefined;
  const row = (one: RefPickerRow) => {
    const optionRef = optionRefOf(one.id);
    const detailId =
      !tooltips && (one.detail !== "" || one.seen !== undefined)
        ? `${rowIdPrefix}-${one.id}-detail`
        : undefined;
    const factsId =
      !tooltips &&
      (one.agent !== undefined ||
        (one.seen !== undefined && !Number.isNaN(new Date(one.seen).getTime())))
        ? `${rowIdPrefix}-${one.id}`
        : undefined;
    return (
      <VirtualOptionTooltips
        active={one.id === picker.activeId}
        keyboardOwner={keyboardOwner ?? null}
        key={one.id}
        option={optionRef}
      >
        <Tooltip
          content={sessionOf(one)}
          contributorId="features/refs/RefPickerList.tsx::RefPickerList"
          keepTrigger
        >
          <ListOption
            aria-describedby={[detailId, factsId].filter(Boolean).join(" ") || undefined}
            aria-disabled={one.held || undefined}
            aria-selected={one.id === picker.activeId}
            className={`flex min-h-[var(--size-control-coarse)] w-full items-center gap-2 rounded-control px-3 py-2 text-left type-body ${surfaceMutedHoverBg} ${
              one.id === picker.activeId ? selectedCardBg : ""
            }`}
            id={one.id}
            onClick={() => take(one.id)}
            onKeyDown={(event) => {
              if (event.key !== "Enter" && event.key !== " ") return;
              event.preventDefault();
              take(one.id);
            }}
            onMouseDown={(event) => event.preventDefault()}
            onMouseEnter={() => picker.highlight(one.id)}
            ref={(node) => {
              optionRef.current = node;
              if (one.id === picker.activeId) activeOption.current = node;
            }}
            data-ref-kind={one.kind}
            tabIndex={-1}
          >
            <RefKindIcon kind={one.kind} />
            <span className="flex min-w-0 flex-1 flex-col">
              <RefRowLabel marks={words.marks} row={one} />
              <RefRowDetail
                id={detailId}
                marks={words.marks}
                now={tooltips ? undefined : now}
                row={one}
              />
              {factsId === undefined ? null : (
                <RefRowFacts id={factsId} marks={words.marks} now={now} row={one} />
              )}
            </span>
            {one.held ? null : <RefPartsControl picker={picker} row={one} words={words} />}
            <span className="sr-only"> {words.kinds[one.kind]}</span>
          </ListOption>
        </Tooltip>
      </VirtualOptionTooltips>
    );
  };
  return (
    <Listbox
      aria-label={words.label}
      className={`max-h-52 overflow-y-auto ${POPUP_SURFACE_CLASS}`}
      data-testid="ref-picker"
      id={id}
    >
      {picker.rows.map(row)}
      <RefPickerNotes picker={picker} words={words} />
    </Listbox>
  );
}
