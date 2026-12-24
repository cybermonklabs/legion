import { deliverSubject } from "../src/consumer-delivery";
import type { DeliveryAnswer } from "../src/transport";

export const TEST_STREAM_ID = "stream-1";

export function consumerDelivery(
  sessionID: string,
  options: { readonly streamID?: string; readonly gap?: boolean } = {}
): DeliveryAnswer {
  return {
    mode: "consumer",
    subject: deliverSubject(sessionID),
    stream_id: options.streamID ?? TEST_STREAM_ID,
    gap: options.gap ?? false,
  };
}

const PROJECT_REFUSAL_ERRORS = {
  topic_not_in_project: "no project",
  repository_not_in_project:
    "the edge serves the GitHub events of its projects' repositories alone",
} as const;

export function projectRefusal(
  refused: readonly string[],
  reason: keyof typeof PROJECT_REFUSAL_ERRORS = "repository_not_in_project"
): { readonly error: string; readonly reason: string; readonly refused: readonly string[] } {
  return { error: PROJECT_REFUSAL_ERRORS[reason], reason, refused };
}
