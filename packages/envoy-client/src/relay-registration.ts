import type { ConsumerDelivery } from "./consumer-delivery";
import { envoyNoticeText } from "./delivery-ledger";
import type { InboundUnavailable } from "./inbound-outage";
import { registrationTopics } from "./stream-topics";
import { type DeliveryRequest, EnvoyApiError, expandSubscriptionTopics } from "./transport";

export type RegisteringRelay = Pick<ConsumerDelivery, "setFollowed" | "unfollow" | "registration">;

export interface RelayRegistration<Result> {
  readonly relay: RegisteringRelay | undefined;
  readonly relayMissing?: string;
  readonly ownAgentSubject: string;
  readonly followed: () => Iterable<string>;
  readonly subagentTopics?: () => Iterable<string>;
  readonly roles?: readonly string[];
  readonly outage: InboundUnavailable;
  readonly counts: () => boolean;
  readonly send: (topics: readonly string[], delivery: DeliveryRequest) => Promise<Result>;
  readonly answered: (result: Result) => void;
  readonly drop: (topics: readonly string[], reason: string) => void;
  readonly log: (line: string) => void;
  readonly stopping?: () => boolean;
}

const GITHUB_NOT_SERVED = "github_not_served";

export function refusedTopicsWhy(reason: string): string {
  return reason === GITHUB_NOT_SERVED
    ? "because it serves no GitHub topic to this session"
    : "for this session's projects";
}

export function refusedTopicsNoticeText(topics: readonly string[], reason: string): string {
  return envoyNoticeText({
    notice: "Envoy topics refused",
    topics: topics.join(", "),
    reason,
    detail:
      reason === GITHUB_NOT_SERVED
        ? "The edge listener serves no GitHub topics. This session stops following the refused topics and keeps following the rest."
        : "The listener delivers to this session only the topics of its token's projects, so it refused these, and this session no longer follows them. Every other topic it follows stays followed and goes on being delivered.",
  });
}

const TOPIC_REFUSALS = [
  "topic_not_in_project",
  "repository_not_in_project",
  GITHUB_NOT_SERVED,
] as const;

function refusedTopicsOf(
  error: unknown,
  topics: readonly string[],
  ownAgentSubject: string
): { readonly reason: string; readonly topics: string[] } | undefined {
  if (!(error instanceof EnvoyApiError) || error.details.status !== 403) return undefined;
  const reason = TOPIC_REFUSALS.find((refusal) => refusal === error.reason);
  if (reason === undefined) return undefined;
  const refused = new Set(error.refused ?? []);
  const named = topics.filter(
    (topic) =>
      topic !== ownAgentSubject &&
      expandSubscriptionTopics([topic]).some((form) => refused.has(form))
  );
  return named.length === 0 ? undefined : { reason, topics: named };
}

export class NoRelaySubjectError extends Error {}

export class RegistrationStoppingError extends Error {
  override readonly name = "RegistrationStoppingError";

  constructor() {
    super("this session is stopping, so it registers nothing");
  }
}

export async function registerWithRelay<Result>({
  relay,
  relayMissing,
  ownAgentSubject,
  followed,
  subagentTopics,
  roles,
  outage,
  counts,
  send,
  answered,
  drop,
  log,
  stopping = () => false,
}: RelayRegistration<Result>): Promise<Result> {
  if (stopping()) throw new RegistrationStoppingError();
  if (relay === undefined) {
    const refused = new NoRelaySubjectError(
      `this session holds no relay subject, so the listener can give it no consumer and it can receive nothing${relayMissing === undefined ? "" : `, because its relay subject could not be opened: ${relayMissing}`}`
    );
    outage.noRelay(refused, relayMissing);
    throw refused;
  }
  const requestedTopics = () => {
    const topics = registrationTopics(ownAgentSubject, followed(), roles);
    if (subagentTopics !== undefined) topics.push(...subagentTopics());
    return topics;
  };
  let topics = requestedTopics();
  relay.setFollowed(topics);
  for (;;) {
    let result: Result;
    try {
      result = await send(topics, relay.registration());
    } catch (error) {
      const refused = refusedTopicsOf(error, topics, ownAgentSubject);
      if (refused === undefined || stopping()) {
        if (counts()) outage.refused(error);
        throw error;
      }
      drop(refused.topics, refused.reason);
      log(
        `the listener refused ${refused.topics.join(", ")} ${refusedTopicsWhy(refused.reason)} (${refused.reason}); the session no longer follows them and registers the rest`
      );
      relay.unfollow(refused.topics);
      const still = new Set(requestedTopics());
      topics = topics.filter((topic) => !refused.topics.includes(topic) && still.has(topic));
      continue;
    }
    if (counts()) outage.accepted();
    answered(result);
    return result;
  }
}
