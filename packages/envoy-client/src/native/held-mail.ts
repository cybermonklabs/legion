import { GITHUB_TOPIC_PREFIX, legacyAgentSubject, topicForms } from "@legion/contracts";
import {
  AGENT_INPUT_IN_FAMILY,
  AGENT_INPUT_MALFORMED,
  DISPATCH_AGENT_PREFIX,
  ENVOY_BROKER_WAKE_PREFIX,
  ENVOY_NOTICE_PREFIX,
  parseAgentInputSubject,
  parseMergeStateSubject,
  type TokenAnswer,
  tokenAnswerScopePermits,
} from "@legion/contracts/envoy-native";
import { subjectsOverlap } from "../stream-topics";
import { type AcceptedFrame, isAcceptedCopy } from "./frame-acceptance";

/**
 * The session mail a context accepted and has not finished, once its queue no longer holds it: at
 * a change of scope, where the new context takes it, and at a new start of the context's own view.
 * The stream normally brings each item again, and that one takes the held one's place. An item the
 * stream no longer has reaches the host from here alone.
 */

/** One accepted item, a copy or a gap marker, and the context that accepted it, whose access
 *  permitted it. */
export interface HeldItem {
  readonly accepted: AcceptedFrame;
  readonly context: string;
}

/** What decides whether a context's view admits an item. */
export interface HeldView {
  readonly session: string;
  readonly context: string;
  /** The context's own mailbox. */
  readonly mailbox: string;
  readonly tokenAnswer: TokenAnswer;
  /** The topics the context's registration accepts. */
  readonly acceptedTopics: readonly string[];
}

/** Whether `a` and `b` are one message: one publication digest, whichever mailboxes hold it, or one
 *  stored item. */
export function sameItem(a: AcceptedFrame, b: AcceptedFrame): boolean {
  if (
    isAcceptedCopy(a) &&
    isAcceptedCopy(b) &&
    a.frame.item.copy.publication_digest === b.frame.item.copy.publication_digest
  ) {
    return true;
  }
  return (
    a.frame.mailbox_stream_id === b.frame.mailbox_stream_id &&
    a.frame.subject === b.frame.subject &&
    a.frame.sequence === b.frame.sequence
  );
}

/** The per-session forms that name a project before the session. */
const PROJECT_LANES = [ENVOY_NOTICE_PREFIX, DISPATCH_AGENT_PREFIX];

/** What `subject` names as the one session whose own mail it is, undefined where it is no session's
 *  alone. A subject under a per-session prefix that is not well formed names no session's id. */
function laneSession(subject: string): string | undefined {
  const input = parseAgentInputSubject(subject);
  if (input.class === AGENT_INPUT_IN_FAMILY) return input.input.session;
  if (input.class === AGENT_INPUT_MALFORMED) return "";
  if (subject.startsWith(ENVOY_BROKER_WAKE_PREFIX)) {
    return subject.slice(ENVOY_BROKER_WAKE_PREFIX.length);
  }
  const prefix = PROJECT_LANES.find((each) => subject.startsWith(each));
  if (prefix === undefined) return parseMergeStateSubject(subject)?.sid;
  const [, ...session] = subject.slice(prefix.length).split(".");
  return session.join(".");
}

/**
 * Whether `view` admits held item `item`, by the rule catch-up reads its stored twin with. The
 * access of the context that accepted it stands for the view's own where they are one context.
 * Otherwise the view's token decides, and a copy whose access the library cannot tell counts as not
 * permitted: a GitHub copy, whose repository only catch-up can look up, and a copy of a project
 * outside the token whose visibility it does not know. A permitted copy is admitted from the
 * context's own mailbox, and from another where it is the own mail of the mailbox's session, names
 * the context or matches a topic the registration accepts. The own mail of another session is never
 * admitted, whatever topic matches it, and an ended session's mailbox gives direct mail alone.
 */
export function viewAdmits({ accepted, context }: HeldItem, view: HeldView): boolean {
  if (!isAcceptedCopy(accepted)) return true;
  const { frame } = accepted;
  const { origin_subject, origin_project, session_contexts } = frame.item.copy;
  const permitted =
    context === view.context ||
    (!origin_subject.startsWith(GITHUB_TOPIC_PREFIX) &&
      tokenAnswerScopePermits(view.tokenAnswer, origin_project, origin_subject, "unknown"));
  if (!permitted) return false;
  if (frame.subject === view.mailbox) return true;
  const owner = frame.mailbox_session ?? view.session;
  const lane = laneSession(origin_subject);
  if (lane !== undefined) return lane === owner;
  if (topicForms(origin_subject).includes(legacyAgentSubject(owner))) return true;
  return (
    owner === view.session &&
    (session_contexts?.includes(view.context) === true ||
      view.acceptedTopics.some((topic) =>
        topicForms(topic).some((form) => subjectsOverlap(form, origin_subject))
      ))
  );
}

/** The held items of one context, in stored order within each mailbox stream, an earlier stream's
 *  first. */
export class HeldMail {
  private items: readonly HeldItem[] = [];

  /** Holds each of `items` that no held one already is. */
  keep(items: readonly HeldItem[]): void {
    const kept = [...this.items];
    for (const item of items) {
      if (!kept.some((held) => sameItem(held.accepted, item.accepted))) kept.push(item);
    }
    const streams = [...new Set(kept.map(({ accepted }) => accepted.frame.mailbox_stream_id))];
    this.items = streams.flatMap((stream) =>
      kept
        .filter(({ accepted }) => accepted.frame.mailbox_stream_id === stream)
        .sort((a, b) => Number(a.accepted.frame.sequence - b.accepted.frame.sequence))
    );
  }

  /** The stream brought `accepted`, which takes the place of the held item it is. */
  brought(accepted: AcceptedFrame): void {
    this.items = this.items.filter((held) => !sameItem(held.accepted, accepted));
  }

  /** Gives up, in order, each held item that `which` takes. */
  take(which: (accepted: AcceptedFrame) => boolean): readonly HeldItem[] {
    const taken = this.items.filter(({ accepted }) => which(accepted));
    this.items = this.items.filter((item) => !taken.includes(item));
    return taken;
  }
}
