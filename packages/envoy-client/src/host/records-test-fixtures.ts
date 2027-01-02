import { findRepeat, type HandledIdentity, heldAs } from "./identity";
import {
  type Binding,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  type DeliveryWork,
  type DurableEffect,
  type DurableReceipt,
  type FoundRow,
  type HostRead,
  type HostRecord,
  type HostWrite,
  projectRecords,
  type RowReference,
  sameBinding,
  sameRow,
  type UnconfirmedHostRecords,
} from "./records";

export const BINDING: Binding = { sessionId: "recipient-a", journalId: "journal-a" };
export const T0 = Date.UTC(2026, 11, 27, 12);
export const HOUR = 3_600_000;
export function found<T>(answer: HostRead<T>): T {
  if (answer.kind !== "found") throw new Error(`Expected found, got ${JSON.stringify(answer)}`);
  return answer.value;
}
export const PERSON = {
  sessionId: "recipient-a",
  source: "dispatch",
  eventId: "event-a",
  dedupeKey: "dispatch:comment:comment-a",
  person: {
    resource: "comment" as const,
    id: "019c0000-0000-7000-8000-000000000002",
    target: "session:recipient-a",
    mode: "aside" as const,
    attempt: 1,
    edited_at: "2026-12-27T11:59:00Z",
  },
} satisfies HandledIdentity;
export const ROW = {
  binding: BINDING,
  journal: { journalId: "journal-a", incarnation: "incarnation-a" },
  location: { kind: "entry" as const, entryId: "entry-a", ordinal: 7 },
  person: {
    recipient: "recipient-a",
    resource: "comment" as const,
    id: "019c0000-0000-7000-8000-000000000002",
    target: "session:recipient-a",
    mode: "aside" as const,
    attempt: 1,
    uuid: "019c0000-0000-7000-8000-000000000001",
  },
} satisfies RowReference;
export const RECEIPT: DurableReceipt = {
  binding: BINDING,
  journal: { journalId: "journal-a", incarnation: "incarnation-a" },
  frontier: { kind: "entry", entryId: "entry-a", ordinal: 7 },
  fence: { kind: "keeper", generation: "keeper-7", owner: "opener-a" },
};
export const EFFECT: DurableEffect = {
  kind: "conversation",
  row: ROW,
  receipt: RECEIPT,
  confirmedAt: T0,
};
export const ANSWER = {
  kind: "dispatch-answer",
  resource: "comment",
  id: PERSON.person.id,
  attempt: 1,
  target: "session:recipient-a",
  mode: "aside",
  confirmedAt: T0,
  body: "Answered once",
} as const;
export function completion(
  identity: HandledIdentity,
  outcome: ConfirmedOutcome,
  id = "completion-a"
): HostRecord<"completion"> {
  return {
    format: 1,
    required: true,
    ...BINDING,
    id,
    kind: "completion",
    recordedAt: T0,
    payload: { identity, confirmation: "confirmed", outcome },
  };
}
export function immediate<Outcome>(outcome: Outcome): DeliveryWork<Outcome> {
  return { admitted: Promise.resolve(), effect: Promise.resolve(outcome) };
}
export function retryGate() {
  const blocked = Promise.withResolvers<string>();
  const released = Promise.withResolvers<void>();
  return {
    blocked: blocked.promise,
    release: released.resolve,
    async awaitRetry(reason: string) {
      blocked.resolve(reason);
      await released.promise;
    },
  };
}
export function observeSettlement(promise: Promise<unknown>) {
  let settled = false;
  void promise.then(
    () => {
      settled = true;
    },
    () => {
      settled = true;
    }
  );
  return () => settled;
}

type Operation = "read" | "findRow" | "confirmRow" | "append";
export function deterministicStore(seed = true) {
  const raw: string[] = [];
  const copied: HostRecord[] = [];
  const rows: {
    identity: HandledIdentity;
    row: RowReference;
    at: number;
    confirmed: boolean;
    active: boolean;
  }[] = seed ? [{ identity: PERSON, row: ROW, at: T0, confirmed: true, active: true }] : [];
  let outage: Operation | undefined;
  let binding = BINDING;
  let next = 8;
  const calls: string[] = [];
  const addressed = (requested: Binding) => sameBinding(binding, requested);
  const search = async (
    activeOnly: boolean,
    requested: Binding,
    identity: HandledIdentity,
    at: number
  ): Promise<FoundRow> => {
    calls.push("findRow");
    if (!addressed(requested) || outage === "findRow")
      return { kind: "unavailable", reason: "transcript unavailable" };
    const row = findRepeat(
      rows.filter((candidate) => !activeOnly || candidate.active),
      (candidate) => heldAs(candidate.identity, candidate.at),
      identity,
      at
    );
    return row === undefined
      ? { kind: "absent" }
      : { kind: "found", value: row.row, seenAt: row.at };
  };
  const listed = (requested: Binding): readonly (string | HostRecord)[] => [
    ...copied.filter((record) => sameBinding(requested, record)),
    ...raw,
  ];
  const reader = (activeOnly: boolean) => ({
    async read(requested: Binding) {
      calls.push("read");
      if (!addressed(requested) || outage === "read")
        return { kind: "unavailable" as const, reason: "record store unavailable" };
      return raw.length === 0
        ? { kind: "absent" as const }
        : projectRecords(requested, listed(requested));
    },
    findRow: (requested: Binding, identity: HandledIdentity) =>
      search(activeOnly, requested, identity, Infinity),
    findRepeat: (requested: Binding, identity: HandledIdentity, at: number) =>
      search(activeOnly, requested, identity, at),
  });
  const effectFor = (row: RowReference): DurableEffect => ({
    kind: "conversation",
    row,
    receipt: {
      ...RECEIPT,
      binding: row.binding,
      journal: row.journal,
      frontier: row.location.kind === "entry" ? row.location : { ...row.location },
    },
    confirmedAt: T0,
  });
  const append = async (requested: Binding, records: readonly HostRecord[]): Promise<HostWrite> => {
    calls.push("append");
    if (!addressed(requested) || outage === "append")
      return { kind: "unavailable", reason: "record append not confirmed" };
    const encoded = records.map((record) => JSON.stringify(record));
    const projected = projectRecords(requested, [...listed(requested), ...encoded]);
    if (projected.kind !== "found") return { kind: "unavailable", reason: "invalid record batch" };
    raw.push(...encoded);
    return { kind: "committed", receipt: RECEIPT };
  };
  const open = (activeOnly = false): ConfirmedHostRecords => ({
    capability: "confirmed",
    ...reader(activeOnly),
    async confirmRow(requested, reference) {
      calls.push("confirmRow");
      if (!addressed(requested) || outage === "confirmRow")
        return { kind: "unavailable", reason: "save confirmation unavailable" };
      const row = rows.find((candidate) => sameRow(candidate.row, reference));
      if (row === undefined) return { kind: "absent" };
      if (!row.confirmed) return { kind: "unavailable", reason: "row not saved" };
      return { kind: "found", value: { ...effectFor(row.row), seenAt: row.at } };
    },
    append,
    async appendIf(requested, records, may) {
      calls.push("read");
      const view = projectRecords(requested, listed(requested));
      if (outage === "read" || view.kind !== "found")
        return { kind: "unavailable", reason: "record store unavailable" };
      return may(view.value) ? await append(requested, records) : { kind: "refused" };
    },
  });
  const openUnconfirmed = (): UnconfirmedHostRecords => ({
    capability: "unconfirmed-host",
    ...reader(false),
    async append(requested, records) {
      const result = await append(requested, records);
      return result.kind === "unavailable" ? result : { kind: "written" };
    },
    async appendIf(...start) {
      const result = await open().appendIf(...start);
      return result.kind === "committed" ? { kind: "written" } : result;
    },
  });
  return {
    open,
    openUnconfirmed,
    raw,
    copied,
    rows,
    calls,
    setOutage(operation?: Operation) {
      outage = operation;
    },
    rebind(value: Binding) {
      binding = value;
    },
    show(identity: HandledIdentity, confirmed = true, at = T0) {
      const ordinal = next++;
      const row: RowReference = {
        binding,
        journal: { journalId: binding.journalId, incarnation: "incarnation-a" },
        location: { kind: "entry", entryId: `entry-${ordinal}`, ordinal },
      };
      rows.push({ identity, row, at, confirmed, active: true });
      return { row };
    },
  };
}
