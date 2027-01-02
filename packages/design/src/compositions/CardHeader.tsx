import { type RefObject, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { Button } from "../ui/Button";
import { PaletteScope } from "../ui/PaletteScope";
import { ActionsPlace } from "./card-head-actions";
import type { CardHeaderMarks, CardHeaderNote, CardHeaderProps, Palette } from "./card-head-data";
import type { Drawn, MovedPart } from "./card-head-drawn";
import {
  KindPlace,
  PriorityPlace,
  RepliedPlace,
  StatusPlace,
  UrgencyPlace,
} from "./card-head-facts";
import { type KindParts, watchCompactKind } from "./card-head-fit";
import { IssuePlace, MarkPlace } from "./card-head-issue";
import { useHeadNote } from "./card-head-note";

const HEAD_GROUND = "bg-page-mark";
const STUCK_LINE = "sticky top-0 z-10 rounded-t-lg";
const PRESS_BELOW =
  "any-pointer-coarse:[&_button:not([role=checkbox])]:before:top-[calc(50%+4px)] any-pointer-coarse:[&_button:not([role=checkbox])]:before:z-(--layer-rail-overlap)";
const PHONE = "(width < 48rem)";

function subscribeToPhone(changed: () => void) {
  const media = matchMedia(PHONE);
  media.addEventListener("change", changed);
  return () => media.removeEventListener("change", changed);
}

const CARD_KIND_PARTS: KindParts = {
  glyph: "[data-kind-mark]",
  issue: '[data-place="issue"]',
  key: "[data-card-issue-key]",
  kind: '[data-place="kind"]',
  word: "[data-kind-word]",
};

function ControlsPlace({
  controls,
  drawn,
}: {
  readonly controls: RefObject<HTMLSpanElement | null>;
  readonly drawn: Drawn;
}) {
  const { actions, flow, issue, issueWaits, mark, marks, moved, phone, priority, stacked } = drawn;
  const place = `${phone ? PRESS_BELOW : ""} ${stacked ? "col-span-2 row-start-2" : ""}`;
  return (
    <span
      {...marks.controls}
      className={
        flow === "wrap"
          ? `flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 @max-card-head-tight/cardhead:gap-x-1 pointer-coarse:gap-y-2 md:@min-[24rem]/cardhead:flex-nowrap ${place}`
          : `flex min-w-0 items-center gap-2 @max-card-head-tight/cardhead:gap-x-1 md:@max-[24rem]/cardhead:flex-wrap md:@max-[24rem]/cardhead:gap-y-1 ${place}`
      }
      data-place="controls"
      ref={controls}
    >
      {stacked ? null : <MarkPlace mark={mark} marks={marks} moved={moved} />}
      {priority === undefined ? null : (
        <PriorityPlace
          afterMark={mark !== undefined && !stacked}
          marks={marks}
          palette={drawn.palette}
          priority={priority}
        />
      )}
      <UrgencyPlace marks={marks} urgency={drawn.urgency} />
      <StatusPlace marks={marks} status={drawn.status} />
      <RepliedPlace marks={marks} replied={drawn.replied} />
      {stacked || issueWaits === true ? null : (
        <IssuePlace inLine issue={issue} mark={mark} marks={marks} moved={moved} />
      )}
      {actions === undefined ? null : (
        <ActionsPlace
          actions={actions}
          flow={flow}
          marks={marks}
          palette={drawn.palette}
          place={drawn.place}
        />
      )}
    </span>
  );
}

function NoteWords({
  marks,
  note,
  palette,
}: {
  readonly marks: CardHeaderMarks;
  readonly note: CardHeaderNote;
  readonly palette: Palette;
}) {
  const failed = palette === undefined ? "text-danger" : "text-page-failed";
  if (note.kind === "uncopied") {
    return (
      <span
        aria-live="polite"
        className={`text-xs font-medium wrap-anywhere ${failed}`}
        data-copy-status="failed"
      >
        {"Copy failed - "}
        <code className="max-w-full font-mono wrap-anywhere select-all">{note.text}</code>
      </span>
    );
  }
  const { discard, retry } = note;
  const role = note.alert ? "alert" : undefined;
  return (
    <PaletteScope name={palette ?? null}>
      <div
        className="flex min-w-0 flex-wrap items-center gap-3 text-sm"
        role={palette === undefined ? role : undefined}
      >
        <p
          className={`min-w-0 wrap-anywhere whitespace-pre-line ${failed}`}
          role={palette === undefined ? undefined : role}
        >
          {note.words}
        </p>
        <span className="flex shrink-0 items-center gap-3 any-pointer-coarse:min-h-11">
          {retry === undefined ? null : (
            <Button
              {...marks.noteRetry}
              onClick={retry.onPress}
              pending={retry.held ?? false}
              variant="link"
            >
              {retry.label}
            </Button>
          )}
          {discard === undefined ? null : (
            <Button onClick={discard.onPress} variant="link">
              {discard.label}
            </Button>
          )}
        </span>
      </div>
    </PaletteScope>
  );
}

function NotePlace({
  host,
  marks,
  notes,
  palette,
}: Pick<Drawn, "marks" | "notes" | "palette"> & {
  readonly host: RefObject<HTMLSpanElement | null>;
}) {
  return (
    <span
      {...marks.note}
      className="absolute z-20 flex flex-col overflow-y-auto rounded-md border border-page-hair bg-page-paper px-2 py-1 *:my-auto empty:hidden"
      data-place="note"
      ref={host}
    >
      {notes?.map((note) => (
        <NoteWords key={note.id} marks={marks} note={note} palette={palette} />
      ))}
    </span>
  );
}

function useCompactKind(
  band: RefObject<HTMLDivElement | null>,
  controls: RefObject<HTMLSpanElement | null>,
  measures: boolean,
  title: string | undefined
): boolean {
  const [compact, setCompact] = useState(false);
  useLayoutEffect(() => {
    if (!measures || band.current === null || controls.current === null) return;
    return watchCompactKind(band.current, controls.current, CARD_KIND_PARTS, title, setCompact);
  });
  return measures && compact;
}

export function CardHeader({
  flow = "line",
  marks = {},
  place = "card",
  ...values
}: CardHeaderProps) {
  const { issue, kind, noteOver, notes, onLineResize, palette } = values;
  const phone = useSyncExternalStore(
    subscribeToPhone,
    () => matchMedia(PHONE).matches,
    () => false
  );
  const stacked = phone && issue !== undefined;
  const band = useRef<HTMLDivElement>(null);
  const controls = useRef<HTMLSpanElement>(null);
  const line = useRef<HTMLDivElement>(null);
  const note = useRef<HTMLSpanElement>(null);
  const moved = useRef<MovedPart | null>(null);
  const title = issue?.kind === "issue" ? issue.title : undefined;
  const compactKind = useCompactKind(band, controls, phone && kind !== undefined, title);
  useHeadNote(band, note, noteOver, place);
  useLayoutEffect(() => {
    const element = line.current;
    if (element === null || onLineResize === undefined) return;
    onLineResize(element);
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => onLineResize(element));
    observer.observe(element);
    return () => observer.disconnect();
  }, [onLineResize]);
  const drawn: Drawn = { ...values, compactKind, flow, marks, moved, phone, place, stacked };
  const issuePlace = <IssuePlace issue={issue} mark={values.mark} marks={marks} moved={moved} />;
  const kindPlace = <KindPlace {...drawn} />;
  const notePlace = <NotePlace host={note} marks={marks} notes={notes} palette={palette} />;
  const controlsPlace = <ControlsPlace controls={controls} drawn={drawn} />;
  if (place === "pane") {
    return (
      <div
        {...marks.head}
        className={
          phone
            ? "contents"
            : `${STUCK_LINE} @container/cardhead grid grid-cols-[minmax(0,1fr)_auto] gap-x-2 ${HEAD_GROUND}`
        }
        data-card-head=""
      >
        <div
          {...marks.line}
          className={phone ? STUCK_LINE : "col-span-full row-start-1 grid grid-cols-subgrid"}
          ref={line}
        >
          <div
            className={`relative grid items-center gap-x-2 px-4 py-2 max-md:px-3 ${phone ? `@container/cardhead grid-cols-[minmax(0,1fr)_auto] rounded-t-lg ${HEAD_GROUND}` : "col-span-full grid-cols-subgrid"}`}
            data-card-head-line=""
            ref={band}
          >
            {stacked ? issuePlace : <span />}
            {kindPlace}
            {notePlace}
          </div>
        </div>
        <div
          {...(phone ? marks.second : undefined)}
          className={
            phone
              ? `@container/cardhead relative px-4 pb-2 max-md:px-3 ${HEAD_GROUND}`
              : "relative col-start-1 row-start-1 min-w-0 self-center py-2 pl-4"
          }
        >
          {controlsPlace}
        </div>
      </div>
    );
  }
  const wraps = flow === "wrap";
  const lines = stacked ? `gap-y-1 ${wraps ? "pointer-coarse:pt-1 pointer-coarse:pb-0" : ""}` : "";
  const reading = place === "reading";
  return (
    <div className="@container/cardhead relative">
      <div
        {...marks.head}
        className={`relative grid grid-cols-[minmax(0,1fr)_auto] ${wraps || reading ? "items-start" : "items-center"} gap-x-2 rounded-t-lg px-4 py-2 max-md:px-3 ${lines} ${reading ? "min-h-9 max-md:py-0" : ""} ${HEAD_GROUND}`}
        data-card-head=""
        data-card-head-line=""
        ref={band}
      >
        {stacked ? issuePlace : null}
        {controlsPlace}
        {kindPlace}
        {notePlace}
      </div>
    </div>
  );
}
