import {
  ENVOY_CATCHUP_PREFIX,
  ENVOY_POSITIONS_BUCKET,
  ENVOY_ROLE_SERVICE_PREFIX,
  FRAME_HEADER,
  NATS_SEQUENCE_HEADER,
} from "@legion/contracts/envoy-native";
import type {
  ConnectionOptions,
  Msg,
  NatsConnection,
  Payload,
  PublishOptions,
  Subscription,
  SubscriptionOptions,
} from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";

/**
 * A gate on a session's own connections, for the rows on the catch-up service, which answers each
 * request at once and cannot be told to hold or lose an answer. It holds or loses a catch-up
 * request before it leaves the connection, so the request is out for the session and the service
 * has not seen it; and it holds or loses what the service sent the session, the answer to a request
 * or a catch-up frame, before the session reads it, as a slow or lossy route would. The service
 * answers each request it gets itself; the gate touches only what crosses the session's connection.
 *
 * It takes a session's other durable acts as it does a catch-up request: a write of a position
 * record is verb `position`, and a request to the role service `role.<verb>`.
 */

/** A request the gate holds: its verb, its subject, the reply subject the session's inbox reads its
 *  answer on, and its body as text, which a row decodes as that verb's request. */
export interface HeldRequest {
  readonly verb: string;
  readonly subject: string;
  readonly reply: string;
  readonly data: string;
  /** Sends the request on `connection` as the session did, as a route that delivers it late does. */
  readonly land: (connection: NatsConnection) => void;
}

/** Which requests of a verb a rule takes: the next `count` whose body `which` takes, each one
 *  where no `which` is given. */
export interface Taken {
  readonly count?: number;
  readonly which?: (body: Uint8Array) => boolean;
}

export interface ConnectionGate {
  /** How the session opens its connection (`SessionStart.connect`): nats.js's node transport,
   *  with the gate on what the connection publishes and what its subscriptions take. */
  connect(options: ConnectionOptions): Promise<NatsConnection>;
  /** Holds each catch-up request of `verb` that `taken` takes, every one until `release` where no
   *  count is given. */
  hold(verb: string, taken?: Taken): void;
  /** Loses each catch-up request of `verb` that `taken` takes, the next one where no count is
   *  given, before the service receives it; `release` cannot send it later. */
  drop(verb: string, taken?: Taken): void;
  /** The requests of `verb` the gate holds now, of every verb where none is given, in the order
   *  the session sent them. */
  held(verb?: string): readonly HeldRequest[];
  /** Stops holding or dropping later requests of `verb`, of any verb where none is given, sends
   *  each request it holds whose connection is still open, in the order the session sent them,
   *  and returns how many it held. */
  release(verb?: string): number;
  /** Holds the answer to each catch-up request of `verb` that `taken` takes, the next one where no
   *  count is given, until `releaseAnswers`. */
  holdAnswer(verb: string, taken?: Taken): void;
  /** Loses the answer to each catch-up request of `verb` that `taken` takes, the next one where no
   *  count is given: the request goes, and its answer never reaches the session. */
  dropAnswer(verb: string, taken?: Taken): void;
  /** Hands on each answer of `verb` the gate holds, of every verb where none is given, whose
   *  subscription is still open, in the order they came, and returns how many it held. */
  releaseAnswers(verb?: string): number;
  /** How many answers of `verb` the gate holds now. */
  heldAnswers(verb: string): number;
  /** How many answers of `verb` the gate lost. */
  droppedAnswers(verb: string): number;
  /** Holds the next catch-up frame (`Envoy-Frame: catchup`) that names stream sequence `seq` in
   *  `Nats-Sequence`, until `releaseFrames`. */
  holdFrame(seq: number): void;
  /** Loses the next catch-up frame that names stream sequence `seq`. */
  dropFrame(seq: number): void;
  /** Hands on each catch-up frame the gate holds whose subscription is still open, in the order
   *  they came, and returns how many it held. */
  releaseFrames(): number;
  /** The sequences of the catch-up frames the gate lost, in order. */
  readonly droppedFrames: readonly number[];
}

type Action = "hold" | "drop";

/** A rule on the requests of one verb, with how many it takes yet. */
interface Rule {
  readonly verb: string;
  readonly action: Action;
  readonly which: (body: Uint8Array) => boolean;
  left: number;
}

/** A message the gate holds, with the call that hands it on. */
interface Held {
  readonly key: string;
  readonly pass: () => void;
}

/** The verb a session request's subject names: `<verb>` of
 *  `envoy.catchup.v1.<verb>.session.<sid>.<ctx>`, `role.<verb>` for the role service's, and
 *  `position` for a write of a position record. */
function sessionVerb(subject: string): string | undefined {
  if (subject.startsWith(`$KV.${ENVOY_POSITIONS_BUCKET}.`)) return "position";
  for (const [prefix, group] of [
    [ENVOY_CATCHUP_PREFIX, ""],
    [ENVOY_ROLE_SERVICE_PREFIX, "role."],
  ] as const) {
    if (!subject.startsWith(prefix)) continue;
    const [verb, kind] = subject.slice(prefix.length).split(".");
    return kind === "session" ? `${group}${verb}` : undefined;
  }
  return undefined;
}

/** The stream sequence a catch-up frame names, undefined for any other message. */
function catchupFrameSeq(message: Msg): number | undefined {
  if (message.headers?.get(FRAME_HEADER) !== "catchup") return undefined;
  return Number(message.headers.get(NATS_SEQUENCE_HEADER));
}

/** Takes a request of `verb` whose body is `body` by the first of `rules` that takes it, and
 *  returns that rule. */
function take(rules: Rule[], verb: string, body: Uint8Array): Rule | undefined {
  const rule = rules.find((each) => each.verb === verb && each.which(body));
  if (rule === undefined) return undefined;
  rule.left -= 1;
  if (rule.left <= 0) rules.splice(rules.indexOf(rule), 1);
  return rule;
}

/** Hands on each of `held` whose `key` is `key`, each where none is given, and returns how many
 *  there were. */
function pass(held: Held[], key?: string): number {
  const due = held.filter((each) => key === undefined || each.key === key);
  for (const each of due) {
    held.splice(held.indexOf(each), 1);
    each.pass();
  }
  return due.length;
}

export function connectionGate(): ConnectionGate {
  const requestRules: Rule[] = [];
  const answerRules: Rule[] = [];
  const requestsHeld: (HeldRequest & Held)[] = [];
  /** The action on each answer a rule took, by its request's reply subject, with the verb. */
  const replies = new Map<string, { readonly verb: string; readonly action: Action }>();
  const answersHeld: Held[] = [];
  const dropped = new Map<string, number>();
  const frameRules: { readonly seq: number; readonly action: Action }[] = [];
  const framesHeld: Held[] = [];
  const droppedFrames: number[] = [];

  const addRule = (rules: Rule[], verb: string, action: Action, taken: Taken, count: number) => {
    rules.push({ verb, action, which: taken.which ?? (() => true), left: taken.count ?? count });
  };

  /** Whether a rule takes `message`, which `next` hands on: an answer to a request a rule took,
   *  or a catch-up frame of a sequence one named. */
  const ruled = (message: Msg, next: () => void): boolean => {
    const answer = replies.get(message.subject);
    if (answer !== undefined) {
      replies.delete(message.subject);
      if (answer.action === "hold") answersHeld.push({ key: answer.verb, pass: next });
      else dropped.set(answer.verb, (dropped.get(answer.verb) ?? 0) + 1);
      return true;
    }
    const seq = catchupFrameSeq(message);
    const frame = frameRules.find((each) => each.seq === seq);
    if (seq === undefined || frame === undefined) return false;
    frameRules.splice(frameRules.indexOf(frame), 1);
    if (frame.action === "hold") framesHeld.push({ key: String(seq), pass: next });
    else droppedFrames.push(seq);
    return true;
  };

  return {
    async connect(options) {
      const connection = await connect(options);
      const publish = connection.publish.bind(connection);
      const subscribe = connection.subscribe.bind(connection);
      connection.publish = (subject: string, payload?: Payload, options?: PublishOptions) => {
        const verb = sessionVerb(subject);
        const reply = options?.reply;
        if (verb === undefined || reply === undefined) return publish(subject, payload, options);
        const body =
          (typeof payload === "string" ? new TextEncoder().encode(payload) : payload) ??
          new Uint8Array();
        const answer = take(answerRules, verb, body);
        if (answer !== undefined) replies.set(reply, { verb, action: answer.action });
        const request = take(requestRules, verb, body);
        if (request === undefined) return publish(subject, payload, options);
        if (request.action === "drop") {
          replies.delete(reply);
          return;
        }
        requestsHeld.push({
          verb,
          subject,
          reply,
          data: new TextDecoder().decode(body),
          land: (other) => {
            const headers = options?.headers;
            other.publish(subject, body, { reply, ...(headers === undefined ? {} : { headers }) });
          },
          key: verb,
          pass: () => {
            if (!connection.isClosed()) publish(subject, payload, options);
          },
        });
      };
      connection.subscribe = (subject: string, options?: SubscriptionOptions) => {
        const callback = options?.callback;
        if (callback === undefined) return subscribe(subject, options);
        const subscription: Subscription = subscribe(subject, {
          ...options,
          callback: (error: Error | null, message: Msg) => {
            const next = () => {
              if (!subscription.isClosed()) callback(null, message);
            };
            if (error === null && ruled(message, next)) return;
            callback(error, message);
          },
        });
        return subscription;
      };
      return connection;
    },
    hold: (verb, taken = {}) =>
      addRule(requestRules, verb, "hold", taken, Number.POSITIVE_INFINITY),
    drop: (verb, taken = {}) => addRule(requestRules, verb, "drop", taken, 1),
    held: (verb) =>
      requestsHeld
        .filter((request) => verb === undefined || request.verb === verb)
        .map((request) => ({
          verb: request.verb,
          subject: request.subject,
          reply: request.reply,
          data: request.data,
          land: request.land,
        })),
    release(verb) {
      const kept = requestRules.filter((each) => verb !== undefined && each.verb !== verb);
      requestRules.splice(0, requestRules.length, ...kept);
      return pass(requestsHeld, verb);
    },
    holdAnswer: (verb, taken = {}) => addRule(answerRules, verb, "hold", taken, 1),
    dropAnswer: (verb, taken = {}) => addRule(answerRules, verb, "drop", taken, 1),
    releaseAnswers: (verb) => pass(answersHeld, verb),
    heldAnswers: (verb) => answersHeld.filter((each) => each.key === verb).length,
    droppedAnswers: (verb) => dropped.get(verb) ?? 0,
    holdFrame(seq) {
      frameRules.push({ seq, action: "hold" });
    },
    dropFrame(seq) {
      frameRules.push({ seq, action: "drop" });
    },
    releaseFrames: () => pass(framesHeld),
    droppedFrames,
  };
}
