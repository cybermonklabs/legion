import type { SessionPlace } from "@legion/contracts/envoy-native";
import type { Client, Place, Row } from "./state";

export function placeFrom(place: SessionPlace): Place {
  return { seq: Number(place.seq), logId: place.log_id, logSeq: Number(place.log_seq) };
}

function isDone({ mail }: Client, { messageId }: Row): boolean {
  return mail.handled.has(messageId) || mail.refused.has(messageId);
}

/** The last copy before the first one that is not done, or how far the pages reach if there is none. */
export function ownPlace(client: Client): Place | undefined {
  const { rows, throughs, gapHolds, gapsSaved, refusals } = client.mail;
  const holds = [
    ...[...refusals.values()].flatMap(({ seq }) => (seq === undefined ? [] : [seq])),
    ...rows.filter((row) => !isDone(client, row)).map(({ seq }) => seq),
    ...gapHolds.filter(({ key }) => !gapsSaved.has(key)).map(({ seq }) => seq),
  ];
  const isAny = client.flaw === "names the highest that is handled";
  const first = isAny ? Number.POSITIVE_INFINITY : Math.min(...holds);
  let place: Place | undefined;
  for (const one of [...throughs, ...rows.filter((row) => isDone(client, row))]) {
    if (one.seq < first && (place === undefined || one.seq > place.seq)) place = one;
  }
  if (place === undefined) return undefined;
  return { seq: place.seq, logId: place.logId, logSeq: place.logSeq };
}

/** Forgets what lies below the place, since nothing of it can hold a receipt any more. */
export function trim(client: Client, below: number): void {
  const { mail } = client;
  mail.rows = mail.rows.filter((row) => row.seq >= below || !isDone(client, row));
  mail.throughs = mail.throughs.filter(({ seq }) => seq >= below);
}
