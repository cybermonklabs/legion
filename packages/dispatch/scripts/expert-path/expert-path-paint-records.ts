import {
  INBOX_AMBIGUOUS_SCROLL,
  INBOX_ENTRY_CHECK,
  INBOX_OPEN_INCOMPLETE,
  INBOX_OPEN_RECORD_LIMIT,
  INBOX_TARGET_CHANGES,
  type InboxAmbiguousScrollLimit,
  type InboxEntryCheck,
  type InboxOpenMissedPaint,
  type InboxOpenReaderAct,
} from "../../web/src/lib/timing-contract";

const missedPaintId = /^[^\r\n]{0,200}$/;
const entryChecks: readonly string[] = Object.values(INBOX_ENTRY_CHECK);
const incompleteChecks: readonly string[] = Object.values(INBOX_OPEN_INCOMPLETE);
const ambiguousLimits: readonly string[] = Object.values(INBOX_AMBIGUOUS_SCROLL);
type MissedPaint = InboxOpenMissedPaint;
// A record's event evidence can hold the shape a page wrote when an open renewed its bodies:
// `before_renewal` for an entry painted before its element's last renewal, and each renewal's
// reason and outcome. No page writes that shape.
const renewedEntryChecks = [
  ...entryChecks.filter((check) => check !== INBOX_ENTRY_CHECK.beforeInsertion),
  "before_renewal",
];
const renewalReasons = ["complete", "ready", "clipped", "unreported", "rescan"];
const renewalOutcomes = [
  "moved",
  "retained",
  "wrapped",
  "no_target",
  "unchanged",
  "detached",
  "not_current",
];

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

/** The fields every shape of a missed-paint record holds, whole, or none where one is out of its
 *  shape: each entry checked by one of `allowed`, and a `_more` count for each list and `lists`. */
function missedPaintFields(
  raw: Record<string, unknown>,
  allowed: readonly string[],
  lists: readonly string[]
):
  | Omit<MissedPaint, "ambiguous_scroll" | "lower_bound" | "reader_resize" | "reader_scroll">
  | undefined {
  const entries = list(raw.entries, (row) => {
    const entryId = id(row.id);
    const renderMs = row.render_ms === undefined ? undefined : time(row.render_ms);
    const check = oneOf<InboxEntryCheck>(row.check, allowed);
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
  const listed = Array.isArray(raw.unpainted) ? raw.unpainted : [];
  const unpainted = listed.filter((each): each is string => id(each) !== undefined);
  const checks = record(raw.checks);
  const counts = Object.entries(checks ?? {});
  const incomplete = oneOf<MissedPaint["incomplete"]>(raw.incomplete, incompleteChecks);
  const commit = time(raw.commit_ms);
  const checked = time(raw.checked_ms);
  const targets = count(raw.targets);
  const layout = count(raw.layout_changes);
  const mores = ["changes_more", "entries_more", "unpainted_more", ...lists].map(
    (field) => [field, raw[field] === undefined ? 0 : count(raw[field])] as const
  );
  if (
    entries === undefined ||
    changes === undefined ||
    !Array.isArray(raw.unpainted) ||
    unpainted.length !== listed.length ||
    unpainted.length > INBOX_OPEN_RECORD_LIMIT ||
    checks === undefined ||
    !counts.every(([check, n]) => allowed.includes(check) && count(n) !== undefined) ||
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
 *  it, or none: a record with any field out of its shape names nothing. */
export function projectMissedPaint(value: unknown): MissedPaint | undefined {
  const raw = record(value);
  if (raw === undefined) return;
  const fields = missedPaintFields(raw, entryChecks, []);
  const bound = record(raw.lower_bound);
  const ms = time(bound?.ms);
  const hold = oneOf<MissedPaint["lower_bound"]["hold"]>(bound?.hold, incompleteChecks);
  const keptView = bound?.kept_view;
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
    typeof keptView !== "boolean" ||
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
    lower_bound: { hold, kept_view: keptView, ms },
    ...(resize === undefined ? {} : { reader_resize: resize }),
    ...(scroll === undefined ? {} : { reader_scroll: scroll }),
  };
}

/** Whether `value` is, whole, a missed-paint record of the shape a page wrote when an open renewed
 *  its bodies: each renewal and recovery request, and no lower bound. */
export function isRenewedMissedPaint(value: unknown): boolean {
  const raw = record(value);
  if (
    raw === undefined ||
    raw.lower_bound !== undefined ||
    raw.reader_scroll !== undefined ||
    raw.reader_resize !== undefined ||
    raw.ambiguous_scroll !== undefined
  )
    return false;
  const renewals = list(raw.renewals, (row) =>
    time(row.at_ms) === undefined ||
    id(row.id) === undefined ||
    oneOf(row.outcome, renewalOutcomes) === undefined ||
    oneOf(row.reason, renewalReasons) === undefined
      ? undefined
      : row
  );
  const recover = record(raw.recover);
  return (
    renewals !== undefined &&
    [recover?.bodies, recover?.clipped, recover?.unreported].every((n) => count(n) !== undefined) &&
    missedPaintFields(raw, renewedEntryChecks, ["renewals_more"]) !== undefined
  );
}
