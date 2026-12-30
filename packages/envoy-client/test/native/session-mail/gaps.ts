import type { SessionCallRefusal, SessionMailPageGap } from "@legion/contracts/envoy-native";
import type { ServiceState, SessionRecord } from "./types";

export const TRY_AGAIN: SessionCallRefusal = { code: "unavailable", retry_after_ms: 1_000 };
export const RECORD_GAPS = 32;

export interface Loss {
  readonly since: number;
  readonly open_start?: true;
  readonly last_lost?: bigint;
}

function higher(one: bigint | undefined, other: bigint | undefined): bigint | undefined {
  if (one === undefined || (other !== undefined && other > one)) return other;
  return one;
}

export function asOne(first: Loss, ...others: readonly Loss[]): Loss {
  return others.reduce((one, other) => {
    const last_lost = higher(one.last_lost, other.last_lost);
    return {
      since: Math.min(one.since, other.since),
      ...(one.open_start || other.open_start ? { open_start: true as const } : {}),
      ...(last_lost === undefined ? {} : { last_lost }),
    };
  }, first);
}

function newestLost(
  gaps: readonly SessionMailPageGap[],
  mailbox: string
): SessionMailPageGap | undefined {
  return gaps.filter(({ kind, mailbox_id }) => kind === "lost" && mailbox_id === mailbox).at(-1);
}

/** @internal Why a `lost` gap of the session's own mailbox cannot go into its record now. */
export function noteRefusal(
  { settings, mailboxes }: ServiceState,
  gaps: readonly SessionMailPageGap[]
): SessionCallRefusal | undefined {
  if (!settings.canNoteGaps) return TRY_AGAIN;
  return gaps.length < RECORD_GAPS || newestLost(gaps, mailboxes.id) !== undefined
    ? undefined
    : { ...TRY_AGAIN, gaps_full: true };
}

/** @internal A gap `ofList` joins an open `lost` one of its mailbox, and each other gap does so only in a full record. */
export function noteGap(
  state: ServiceState,
  record: SessionRecord,
  gap: Omit<SessionMailPageGap, "gap_id">,
  ofList = false
): SessionMailPageGap {
  const isFull = record.gaps.length >= RECORD_GAPS;
  const open =
    gap.kind === "lost" && (ofList || isFull) ? newestLost(record.gaps, gap.mailbox_id) : undefined;
  if (isFull && open === undefined) throw new Error("the record has no room for a gap");
  const noted = {
    ...gap,
    ...(open === undefined ? {} : asOne(open, gap)),
    gap_id: (++state.gapSerial).toString(16).padStart(32, "0"),
  };
  record.gaps = [...record.gaps.filter((other) => other !== open), noted];
  return noted;
}
