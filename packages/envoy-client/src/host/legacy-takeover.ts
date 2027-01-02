import { dedupeKeyNamesItsEvent } from "@legion/contracts";
import { readInboundCard } from "../inbound-card";
import type { HandledIdentity } from "./identity";
import {
  commandKey,
  decideDelivery,
  digestOfWords,
  isSameAttempt,
  namesOf,
  postOf,
  wordsKey,
} from "./identity";
import type {
  Binding,
  CommandPayload,
  CommandProcess,
  DurableEffect,
  HostRead,
  HostRecord,
  HostRecordPayloads,
  LegacyEvidence,
  ProjectedCompletion,
  RecordView,
  TakeoverCheckpoint,
} from "./records";
import { hostRecord, sameBinding } from "./records";

export function identityFromCard(binding: Binding, content: string): HandledIdentity | undefined {
  const card = readInboundCard(content);
  if (card?.id === undefined) return undefined;
  if (card.dispatch) {
    const { id: eventId, postId } = card;
    const identity = { sessionId: binding.sessionId, source: "dispatch", eventId };
    return postId === undefined ? identity : { ...identity, postId };
  }
  if (card.from === undefined) return undefined;
  if (card.sessionId === undefined && card.from !== "agent" && card.from !== "envoy") {
    return { sessionId: binding.sessionId, source: card.from, eventId: card.id };
  }
  if (card.said === undefined) return undefined;
  return {
    sessionId: binding.sessionId,
    source: "agent",
    sessionMail: true,
    eventId: card.id,
    sender: card.sessionId ?? card.from,
    wordsDigest: digestOfWords(card.said),
  };
}

export function legacyCardIdentity(
  identity: HandledIdentity,
  dedupeKey: string | undefined
): HandledIdentity {
  if (dedupeKey === undefined) return identity;
  if (identity.source !== "github" && identity.source !== "slack") {
    return { ...identity, dedupeKey };
  }
  const sourceEventId = identity.sourceEventId ?? dedupeKey.slice(dedupeKey.indexOf(".") + 1);
  return {
    ...identity,
    dedupeKey,
    ...(dedupeKeyNamesItsEvent({
      source: identity.source,
      source_event_id: sourceEventId,
      dedupe_key: dedupeKey,
    })
      ? { sourceEventId }
      : {}),
  };
}

export type LegacyEnd<Row> =
  | { readonly kind: "shown"; readonly row?: Row | undefined }
  | { readonly kind: "stopped"; readonly at: number };

export type LegacyTrace<Row> =
  | { readonly kind: "noted"; readonly attempt: number }
  | LegacyEnd<Row>;

export function legacyAttempts<Row>(
  traces: Iterable<LegacyTrace<Row>>
): ReadonlyMap<number, LegacyEnd<Row> | undefined> {
  const ends = new Map<number, LegacyEnd<Row> | undefined>();
  const open: number[] = [];
  for (const trace of traces) {
    if (trace.kind === "noted") {
      if (ends.has(trace.attempt)) continue;
      ends.set(trace.attempt, undefined);
      open.push(trace.attempt);
      continue;
    }
    const ended = trace.kind === "shown" ? [open.shift() ?? 1] : open.splice(0);
    for (const attempt of ended) ends.set(attempt, trace);
  }
  return ends;
}

export function needsLegacyTakeover(view: RecordView, current: TakeoverCheckpoint): boolean {
  const previous = view.initialization?.checkpoint;
  if (previous === undefined) return true;
  if (current.unfencedWrite !== undefined && current.unfencedWrite !== previous.unfencedWrite)
    return true;
  const bySource = new Map(previous.sources.map((source) => [source.source, source]));
  return current.sources.some((source) => {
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
    | {
        readonly kind: "replace";
        readonly topics: readonly string[];
        readonly asked?: readonly string[] | undefined;
        readonly unfollowed?: readonly string[];
        readonly unreleasedShortKeys?: readonly string[];
        readonly rowTaken?: true | undefined;
      }
    | { readonly kind: "retain" }
    | { readonly kind: "unavailable"; readonly reason: string };
  readonly rows: Iterable<
    { readonly effect: DurableEffect } & (
      | { readonly content: string }
      | { readonly identity: HandledIdentity }
    )
  >;
  readonly people: Iterable<{
    readonly identity: HandledIdentity;
    readonly evidence?: LegacyEvidence;
    readonly takenAt?: number | undefined;
  }>;
  readonly commands: Iterable<CommandPayload>;
};

function unfinishedTakeover(view: RecordView): readonly HostRecord<"completion">[] {
  let since: HostRecord<"completion">[] = [];
  for (const { record } of view.records) {
    if (record?.kind === "initialization") since = [];
    else if (record?.kind === "completion" && record.payload.outcome.kind === "legacy-unknown") {
      since.push(record);
    }
  }
  return since;
}

function withoutCompletions(view: RecordView, ids: ReadonlySet<string>): RecordView {
  if (ids.size === 0) return view;
  const completionsByName = new Map<string, readonly ProjectedCompletion[]>();
  for (const [name, completions] of view.completionsByName) {
    const kept = completions.filter(({ id }) => !ids.has(id));
    if (kept.length > 0) completionsByName.set(name, kept);
  }
  return {
    ...view,
    completions: view.completions.filter(({ id }) => !ids.has(id)),
    completionById: new Map([...view.completionById].filter(([id]) => !ids.has(id))),
    completionsByName,
  };
}

export function computeLegacyTakeover(input: LegacyTakeoverInput): HostRead<readonly HostRecord[]> {
  const steps = legacyTakeoverSteps(input);
  for (;;) {
    const step = steps.next();
    if (step.done === true) return step.value;
  }
}

export function* legacyTakeoverSteps(
  input: LegacyTakeoverInput
): Generator<void, HostRead<readonly HostRecord[]>> {
  const { binding, view, checkpoint } = input;
  if (!sameBinding(binding, view.binding))
    return { kind: "unavailable", reason: "Takeover view belongs to another binding" };
  if (!needsLegacyTakeover(view, checkpoint)) return { kind: "found", value: [] };
  if (input.follows.kind === "unavailable") return input.follows;
  const records: HostRecord[] = [];
  const unfinished = unfinishedTakeover(view);
  const now = unfinished.reduce((at, { recordedAt }) => Math.min(at, recordedAt), input.now);
  const before = withoutCompletions(view, new Set(unfinished.map(({ id }) => id)));
  const imported = new Set(
    unfinished.map(({ payload }) =>
      namesOf(payload.identity)
        .map(({ text }) => text)
        .join("\n")
    )
  );
  const make = <K extends HostRecord["kind"]>(
    kind: K,
    payload: HostRecordPayloads[K]
  ): HostRecord<K> => hostRecord(binding, kind, payload, now);
  const addEvidence = (identity: HandledIdentity, evidence: LegacyEvidence) => {
    const names = namesOf(identity).map(({ text }) => text);
    const exact = names.join("\n");
    if (names.length === 0 || imported.has(exact)) return;
    if (decideDelivery(before, identity, undefined, now).kind === "handled") return;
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
    yield;
    if (!sameBinding(binding, row.effect.row.binding))
      return { kind: "unavailable", reason: "Imported row belongs to another binding" };
    const identity = "identity" in row ? row.identity : identityFromCard(binding, row.content);
    if (identity !== undefined && identity.sessionId !== binding.sessionId)
      return { kind: "unavailable", reason: "Imported identity belongs to another binding" };
    if (identity !== undefined) addEvidence(identity, { kind: "conversation", effect: row.effect });
  }
  for (const person of input.people) {
    yield;
    if (person.identity.person === undefined)
      return { kind: "unavailable", reason: "Legacy person evidence has no exact attribution" };
    if (person.evidence === undefined) {
      const { identity, takenAt } = person;
      records.push(make("acceptance-attempt", { identity, acceptedAt: now, takenAt }));
    } else {
      addEvidence(person.identity, person.evidence);
    }
  }
  for (const command of input.commands) {
    records.push(
      make(
        "command-state",
        command.state === "queued" ? { ...command, state: "result-not-known" } : command
      )
    );
  }
  if (input.follows.kind === "replace")
    records.push(
      make("follow-change", {
        operation: "replace",
        topics: [...new Set(input.follows.topics)],
        ...(input.follows.asked === undefined ? {} : { asked: [...new Set(input.follows.asked)] }),
        ...(input.follows.unfollowed === undefined
          ? {}
          : { unfollowed: [...new Set(input.follows.unfollowed)] }),
        ...(input.follows.unreleasedShortKeys === undefined
          ? {}
          : { unreleasedShortKeys: [...new Set(input.follows.unreleasedShortKeys)] }),
        ...(input.follows.rowTaken ? { rowTaken: true } : {}),
      })
    );
  const priorSources = new Map(
    view.initialization?.checkpoint.sources.map((source) => [source.source, source])
  );
  for (const source of checkpoint.sources) priorSources.set(source.source, source);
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

function startedCopy(
  view: RecordView,
  identity: HandledIdentity,
  attempt: number | undefined
): CommandPayload | undefined {
  const post = postOf(identity);
  if (post === undefined) return undefined;
  for (const command of view.commands.values()) {
    const started = postOf(command.identity);
    if (
      command.state !== "queued" &&
      started?.id === post.id &&
      (attempt === undefined || started.attempt === attempt)
    )
      return command;
  }
  return undefined;
}

export function hasStarted(view: RecordView, identity: HandledIdentity): boolean {
  return startedCopy(view, identity, undefined) !== undefined;
}

export function starterOf(view: RecordView, identity: HandledIdentity): CommandProcess | undefined {
  const command = startedCopy(view, identity, undefined);
  return command?.state === "started" ? command.process : undefined;
}

export function queuedCommand(
  view: RecordView,
  identity: HandledIdentity
): CommandPayload | undefined {
  const words = wordsKey(identity);
  if (words === undefined) return undefined;
  for (const command of view.commands.values()) {
    if (command.state === "queued" && wordsKey(command.identity) === words) return command;
  }
  return undefined;
}

export function wasTakenBack(
  view: RecordView | undefined,
  waiting: Iterable<HandledIdentity>,
  identity: HandledIdentity
): boolean {
  for (const copy of waiting) {
    if (isSameAttempt(copy, identity)) return true;
  }
  for (const completion of view?.completions ?? []) {
    if (
      (completion.outcome.kind === "withdrawn" || completion.outcome.kind === "stop-not-known") &&
      isSameAttempt(completion.identity, identity)
    )
      return true;
  }
  return false;
}

export function decideCommand(
  view: RecordView,
  identity: HandledIdentity,
  authoritativeCreatedAt: number | undefined
): CommandDecision {
  const commandAt = (key: string | undefined): CommandPayload | undefined =>
    key === undefined ? undefined : view.commands.get(key);
  const command = commandAt(commandKey(view.commandsByName, identity));
  if (command?.state === "answered") return { kind: "answered", command };
  if (command !== undefined && command.state !== "queued")
    return { kind: "result-not-known", command };
  const hasSameKey = namesOf(identity).some(({ rule, text }) => {
    if (rule !== "attempt" && rule !== "later-attempt") return false;
    const taken = commandAt(view.commandsByName.get(text)?.key);
    return taken !== undefined && taken.state !== "queued";
  });
  const hasAttemptStarted = startedCopy(view, identity, postOf(identity)?.attempt) !== undefined;
  if (hasSameKey || hasAttemptStarted) return { kind: "result-not-known" };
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
