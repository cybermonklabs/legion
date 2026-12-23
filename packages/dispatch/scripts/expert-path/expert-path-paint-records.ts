import {
  INBOX_AMBIGUOUS_SCROLL,
  INBOX_ENTRY_CHECK,
  INBOX_OPEN_INCOMPLETE,
  INBOX_OPEN_RECORD_LIMIT,
  INBOX_TARGET_CHANGES,
  type InboxAmbiguousScrollLimit,
  type InboxEntryCheck,
  type InboxOpenMissedPaint,
  type InboxOpenMovedIntoView,
  type InboxOpenReaderAct,
  type InboxOpenWatchRecord,
  KEPT_VIEW,
} from "../../web/src/lib/timing-contract";

const missedPaintId = /^[^\r\n]{0,200}$/;
const entryChecks: readonly string[] = Object.values(INBOX_ENTRY_CHECK);
const incompleteChecks: readonly string[] = Object.values(INBOX_OPEN_INCOMPLETE);
const ambiguousLimits: readonly string[] = Object.values(INBOX_AMBIGUOUS_SCROLL);
type MissedPaint = InboxOpenMissedPaint;
/** The elements an Inbox open's element end credited, as its mark names them. */
export type MovedIntoView = Extract<InboxOpenWatchRecord, { moved_into_view: unknown }>;

const record = (value: unknown) =>
  typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
const id = (field: unknown) =>
  typeof field === "string" && missedPaintId.test(field) ? field : undefined;
const count = (field: unknown) =>
  typeof field === "number" && Number.isSafeInteger(field) && field >= 0 ? field : undefined;
const time = (field: unknown) =>
  typeof field === "number" && Number.isFinite(field) ? field : undefined;
const oneOf = <T extends string>(field: unknown, allowed: readonly string[]) =>
  typeof field === "string" && allowed.includes(field) ? (field as T) : undefined;
function list<T>(field: unknown, item: (row: Record<string, unknown>) => T | undefined) {
  if (!Array.isArray(field) || field.length > INBOX_OPEN_RECORD_LIMIT) return;
  const rows: T[] = [];
  for (const each of field) {
    const row = record(each);
    const projected = row === undefined ? undefined : item(row);
    if (projected === undefined) return;
    rows.push(projected);
  }
  return rows;
}
/** A list of identifiers, whole, or none where it is out of its shape. */
function ids(field: unknown): string[] | undefined {
  if (!Array.isArray(field) || field.length > INBOX_OPEN_RECORD_LIMIT) return;
  const listed = field.filter((each): each is string => id(each) !== undefined);
  return listed.length === field.length ? listed : undefined;
}

/** The fields of a missed-paint record other than its lower bound, its end reason and the acts
 *  it names, whole, or none where one is out of its shape. */
function missedPaintFields(
  raw: Record<string, unknown>
):
  | Omit<
      MissedPaint,
      "ambiguous_scroll" | "left" | "lower_bound" | "reader_resize" | "reader_scroll"
    >
  | undefined {
  const entries = list(raw.entries, (row) => {
    const entryId = id(row.id);
    const renderMs = row.render_ms === undefined ? undefined : time(row.render_ms);
    const check = oneOf<InboxEntryCheck>(row.check, entryChecks);
    if (entryId === undefined || check === undefined) return;
    if (renderMs === undefined && (row.render_ms !== undefined || check !== "no_render_time")) {
      return;
    }
    if (row.before_watch !== undefined && row.before_watch !== true) return;
    return {
      ...(row.before_watch === true ? { before_watch: true as const } : {}),
      check,
      id: entryId,
      ...(renderMs === undefined ? {} : { render_ms: renderMs }),
    };
  });
  const changes = list(raw.changes, (row) => {
    const at = time(row.at_ms);
    const change = oneOf<MissedPaint["changes"][number]["change"]>(
      row.change,
      INBOX_TARGET_CHANGES
    );
    const changed = id(row.id);
    if (at === undefined || change === undefined || changed === undefined) return;
    return { at_ms: at, change, id: changed };
  });
  const unpainted = ids(raw.unpainted);
  const movedUnpainted = raw.moved_unpainted === undefined ? [] : ids(raw.moved_unpainted);
  const checks = record(raw.checks);
  const counts = Object.entries(checks ?? {});
  const incomplete = oneOf<MissedPaint["incomplete"]>(raw.incomplete, incompleteChecks);
  const commit = time(raw.commit_ms);
  const checked = time(raw.checked_ms);
  const targets = count(raw.targets);
  const layout = count(raw.layout_changes);
  const mores = ["changes_more", "entries_more", "unpainted_more", "moved_unpainted_more"].map(
    (field) => [field, raw[field] === undefined ? 0 : count(raw[field])] as const
  );
  if (
    entries === undefined ||
    changes === undefined ||
    unpainted === undefined ||
    movedUnpainted === undefined ||
    checks === undefined ||
    !counts.every(([check, n]) => entryChecks.includes(check) && count(n) !== undefined) ||
    incomplete === undefined ||
    commit === undefined ||
    checked === undefined ||
    targets === undefined ||
    layout === undefined ||
    mores.some(([, n]) => n === undefined)
  )
    return;
  return {
    changes,
    checked_ms: checked,
    checks: Object.fromEntries(counts) as MissedPaint["checks"],
    commit_ms: commit,
    entries,
    incomplete,
    layout_changes: layout,
    targets,
    unpainted,
    ...(raw.moved_unpainted === undefined ? {} : { moved_unpainted: movedUnpainted }),
    ...Object.fromEntries(mores.filter(([, n]) => n !== undefined && n > 0)),
  };
}

/** An act a missed-paint record names, whole: its time, and its mark where the page made it
 *  before Chromium's out-of-view paint, which can only be `true`; none where it is out of shape. */
function readerAct(value: unknown): InboxOpenReaderAct | undefined {
  const raw = record(value);
  const at = time(raw?.at_ms);
  if (at === undefined || (raw?.before_paint !== undefined && raw.before_paint !== true)) return;
  return { at_ms: at, ...(raw?.before_paint === true ? { before_paint: true as const } : {}) };
}

/** A page's record of why an Inbox open ended at a frame estimate, whole and as the page wrote
 *  it, or none: a record with any field out of its shape names nothing. Its lower bound's
 *  `kept_view` is its hold's (`KEPT_VIEW`), and the bound lies at or after the press and, where
 *  the caller has the mark's time from the press (`pressToMark`), at or before the mark. A `left`
 *  that says a hold still held names one of the completion holds in its bound: a pass that got
 *  past every hold (`target_unpainted`, `nothing_in_view`) held nothing back, and such an open
 *  would leave the population. */
export function projectMissedPaint(value: unknown, pressToMark?: number): MissedPaint | undefined {
  const raw = record(value);
  if (raw === undefined) return;
  const fields = missedPaintFields(raw);
  const bound = record(raw.lower_bound);
  const ms = time(bound?.ms);
  const hold = oneOf<MissedPaint["lower_bound"]["hold"]>(bound?.hold, incompleteChecks);
  const keptView = bound?.kept_view;
  const holding = record(raw.left)?.holding;
  const scroll = readerAct(raw.reader_scroll);
  const resize = readerAct(raw.reader_resize);
  const ambiguous = readerAct(raw.ambiguous_scroll);
  const limit = oneOf<InboxAmbiguousScrollLimit>(
    record(raw.ambiguous_scroll)?.limit,
    ambiguousLimits
  );
  if (
    fields === undefined ||
    ms === undefined ||
    hold === undefined ||
    keptView !== KEPT_VIEW[hold] ||
    ms < 0 ||
    // The page rounds the record's times to a tenth of a millisecond, and not the mark's.
    (pressToMark !== undefined && ms > Math.round(pressToMark * 10) / 10) ||
    (raw.left !== undefined && typeof holding !== "boolean") ||
    (holding === true &&
      (hold === INBOX_OPEN_INCOMPLETE.targetUnpainted ||
        hold === INBOX_OPEN_INCOMPLETE.nothingInView)) ||
    (raw.reader_scroll !== undefined && scroll === undefined) ||
    (raw.reader_resize !== undefined && resize === undefined) ||
    (raw.ambiguous_scroll !== undefined && (ambiguous === undefined || limit === undefined))
  )
    return;
  return {
    ...fields,
    ...(ambiguous === undefined || limit === undefined
      ? {}
      : { ambiguous_scroll: { ...ambiguous, limit } }),
    ...(typeof holding === "boolean" ? { left: { holding } } : {}),
    lower_bound: { hold, kept_view: KEPT_VIEW[hold], ms },
    ...(resize === undefined ? {} : { reader_resize: resize }),
    ...(scroll === undefined ? {} : { reader_scroll: scroll }),
  };
}

/** A page's record of the elements an Inbox open's element end credited (`moved_into_view` and
 *  its `moved_into_view_more`), whole and as the page wrote it, or none: a record with no item, or
 *  with any field out of its shape, names nothing. */
export function projectMovedIntoView(value: {
  moved_into_view?: unknown;
  moved_into_view_more?: unknown;
}): MovedIntoView | undefined {
  const items = list(value.moved_into_view, (row): InboxOpenMovedIntoView | undefined => {
    const moved = id(row.id);
    const paint = id(row.paint_id);
    const entered = time(row.entered_ms);
    const render = time(row.render_ms);
    if (moved === undefined || paint === undefined || entered === undefined) return;
    if (render === undefined) return;
    return { entered_ms: entered, id: moved, paint_id: paint, render_ms: render };
  });
  const more = value.moved_into_view_more === undefined ? 0 : count(value.moved_into_view_more);
  if (items === undefined || items.length === 0 || more === undefined) return;
  return { moved_into_view: items, ...(more > 0 ? { moved_into_view_more: more } : {}) };
}
