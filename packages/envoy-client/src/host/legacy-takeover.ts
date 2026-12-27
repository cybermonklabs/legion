import { createHash } from "node:crypto";
import { readInboundCard } from "../inbound-card";
import type { HandledIdentity } from "./identity";
import { attemptKey, commandKey, decideDelivery, eventIdentityKeys } from "./identity";
import type {
  Binding,
  CommandPayload,
  DurableEffect,
  HostRead,
  HostRecord,
  HostRecordPayloads,
  LegacyEvidence,
  RecordView,
  TakeoverCheckpoint,
} from "./records";
import { sameBinding } from "./records";

const EXTERNAL_CARD_SOURCES: Readonly<Record<string, true>> = {
  github: true,
  slack: true,
  whatsapp: true,
  ghostwispr: true,
  human: true,
  "dispatch-repair": true,
  "legion-daemon": true,
};

export function identityFromCard(binding: Binding, content: string): HandledIdentity | undefined {
  const card = readInboundCard(content);
  if (card?.id === undefined) return undefined;
  if (card.dispatch) return { sessionId: binding.sessionId, source: "dispatch", eventId: card.id };
  if (card.from === undefined) return undefined;
  if (Object.hasOwn(EXTERNAL_CARD_SOURCES, card.from)) {
    return { sessionId: binding.sessionId, source: card.from, eventId: card.id };
  }
  if (card.words === undefined) return undefined;
  return {
    sessionId: binding.sessionId,
    source: "agent",
    sessionMail: true,
    eventId: card.id,
    sender: card.sessionId ?? card.from,
    words: card.words.text,
  };
}

export function needsLegacyTakeover(view: RecordView, current: TakeoverCheckpoint): boolean {
  const previous = view.initialization?.checkpoint;
  if (previous === undefined) return true;
  if (current.unfencedWrite !== undefined && current.unfencedWrite !== previous.unfencedWrite)
    return true;
  const bySource = new Map(previous.sources.map((source) => [source.source, source]));
  return current.sources.some((source) => {
    if (source.host_records === true) return false;
    const old = bySource.get(source.source);
    if (old === undefined || old.incarnation !== source.incarnation) return true;
    if (source.fingerprint !== undefined && source.fingerprint !== old.fingerprint) return true;
    return (
      source.position !== undefined &&
      (old.position === undefined || source.position > old.position)
    );
  });
}

export type LegacyTakeoverInput = {
  readonly binding: Binding;
  readonly view: RecordView;
  readonly now: number;
  readonly checkpoint: TakeoverCheckpoint;
  readonly follows:
    | { readonly kind: "replace"; readonly topics: readonly string[]; readonly source?: string }
    | { readonly kind: "retain" }
    | { readonly kind: "unavailable"; readonly reason: string };
  readonly rows: Iterable<{ readonly content: string; readonly effect: DurableEffect }>;
  readonly people: Iterable<{
    readonly identity: HandledIdentity;
    readonly evidence?: LegacyEvidence;
    readonly source?: string;
  }>;
  readonly commands: Iterable<CommandPayload & { readonly source?: string }>;
};

export function computeLegacyTakeover(input: LegacyTakeoverInput): HostRead<readonly HostRecord[]> {
  const { binding, view, now, checkpoint } = input;
  if (!sameBinding(binding, view.binding))
    return { kind: "unavailable", reason: "Takeover view belongs to another binding" };
  if (!needsLegacyTakeover(view, checkpoint)) return { kind: "found", value: [] };
  if (input.follows.kind === "unavailable") return input.follows;
  const records: HostRecord[] = [];
  const imported = new Set<string>();
  const marked = new Set(
    checkpoint.sources
      .filter((source) => source.host_records === true)
      .map((source) => source.source)
  );
  const make = <K extends HostRecord["kind"]>(
    kind: K,
    payload: HostRecordPayloads[K]
  ): HostRecord<K> => {
    const id = `legacy-${createHash("sha256")
      .update(JSON.stringify([binding, kind, payload]))
      .digest("hex")}`;
    return {
      format: 1,
      required: true,
      ...binding,
      id,
      recordedAt: now,
      kind,
      payload,
    } as HostRecord<K>;
  };
  const addEvidence = (identity: HandledIdentity, evidence: LegacyEvidence) => {
    const exact = attemptKey(identity) ?? eventIdentityKeys(identity)[0];
    if (exact === undefined || imported.has(exact)) return;
    if (decideDelivery(view, identity, undefined, now).kind === "handled") return;
    imported.add(exact);
    records.push(
      make("completion", {
        identity,
        confirmation: "confirmed",
        outcome: { kind: "legacy-unknown", shown: "unknown", evidence },
      })
    );
  };
  for (const row of input.rows) {
    if (!sameBinding(binding, row.effect.row.binding))
      return { kind: "unavailable", reason: "Imported row belongs to another binding" };
    const identity = identityFromCard(binding, row.content);
    if (identity !== undefined) addEvidence(identity, { kind: "conversation", effect: row.effect });
  }
  for (const person of input.people) {
    if (person.source !== undefined && marked.has(person.source)) continue;
    if (person.identity.person === undefined)
      return { kind: "unavailable", reason: "Legacy person evidence has no exact attribution" };
    if (person.evidence === undefined) {
      records.push(make("acceptance-attempt", { identity: person.identity, acceptedAt: now }));
    } else {
      addEvidence(person.identity, person.evidence);
    }
  }
  for (const command of input.commands) {
    if (command.source !== undefined && marked.has(command.source)) continue;
    records.push(
      make(
        "command-state",
        command.state === "queued" ? { ...command, state: "result-not-known" } : command
      )
    );
  }
  if (
    input.follows.kind === "replace" &&
    (input.follows.source === undefined || !marked.has(input.follows.source))
  )
    records.push(
      make("follow-change", {
        operation: "replace",
        topics: [...new Set(input.follows.topics)],
      })
    );
  const priorSources = new Map(
    view.initialization?.checkpoint.sources.map((source) => [source.source, source])
  );
  for (const source of checkpoint.sources)
    if (source.host_records !== true) priorSources.set(source.source, source);
  records.push(
    make("initialization", {
      firstUpgradedAt: now,
      checkpoint: {
        ...view.initialization?.checkpoint,
        ...checkpoint,
        sources: [...priorSources.values()],
      },
    })
  );
  return { kind: "found", value: records };
}

export type CommandDecision =
  | { readonly kind: "launch" }
  | { readonly kind: "answered"; readonly command: Extract<CommandPayload, { state: "answered" }> }
  | { readonly kind: "result-not-known"; readonly command?: CommandPayload };

export function decideCommand(
  view: RecordView,
  identity: HandledIdentity,
  authoritativeCreatedAt: number | undefined
): CommandDecision {
  const key = commandKey(identity);
  const command = key === undefined ? undefined : view.commands.get(key);
  if (command?.state === "answered") return { kind: "answered", command };
  if (command !== undefined && command.state !== "queued")
    return { kind: "result-not-known", command };
  const boundary = view.initialization?.firstUpgradedAt;
  if (
    boundary === undefined ||
    authoritativeCreatedAt === undefined ||
    !Number.isFinite(authoritativeCreatedAt) ||
    authoritativeCreatedAt <= boundary
  )
    return { kind: "result-not-known", ...(command === undefined ? {} : { command }) };
  return { kind: "launch" };
}
