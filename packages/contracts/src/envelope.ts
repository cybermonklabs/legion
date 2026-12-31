import { metered } from "./cost-meter";
import type { EXPECTS_REPLY_VALUES } from "./envelope.generated";

export type ExpectsReply = (typeof EXPECTS_REPLY_VALUES)[number];

export {
  decodeEnvelope,
  ENVELOPE_SOURCES,
  ENVELOPE_URGENCIES,
  type Envelope,
  EnvelopeSchema,
  EXPECTS_REPLY_VALUES,
  UnsupportedEnvelopeFormatError,
} from "./envelope.generated";

export const GITHUB_PUSH_FORCED_FIELD = "forced";

export const MINTED_DEDUPE_KEY_PATTERN =
  "^(?:envoy\\.role\\.forward\\.)?(?:publish|agent\\.[^.]+)\\.(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$";

const mintedDedupeKey = new RegExp(MINTED_DEDUPE_KEY_PATTERN);

function dedupeKeyNamesItsEventUnmetered(envelope: {
  readonly source?: string | undefined;
  readonly source_event_id?: string | undefined;
  readonly dedupe_key?: string | undefined;
}): boolean {
  const key = envelope.dedupe_key;
  if (key === undefined || envelope.source === "program") return false;
  if (envelope.source === "dispatch" || mintedDedupeKey.test(key)) return true;
  switch (envelope.source) {
    case "github":
      return (
        envelope.source_event_id !== undefined &&
        envelope.source_event_id !== "" &&
        (key === `github.${envelope.source_event_id}` ||
          key === `github-ci.${envelope.source_event_id}`)
      );
    case "slack":
      return (
        envelope.source_event_id !== undefined &&
        envelope.source_event_id !== "" &&
        key === `slack.${envelope.source_event_id}`
      );
    default:
      return false;
  }
}

export const dedupeKeyNamesItsEvent = metered("dedupeKeyNamesItsEvent", dedupeKeyNamesItsEventUnmetered);
