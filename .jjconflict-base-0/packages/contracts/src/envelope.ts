import type { EXPECTS_REPLY_VALUES } from "./envelope.generated";

/**
 * What a message says about the reply it wants, as the envelope carries it: the JSON literal
 * `false` for no reply, `"optional"` for one the sender invites without waiting, `"required"` for
 * one it waits on. A message that says nothing about a reply omits the field. The literal `false`
 * replaced the old string `"none"`, so a reader asking "does this want a reply?" reads the value
 * itself rather than one word out of three. `scripts/gen-go.ts` emits the field as the
 * hand-written `contracts.ExpectsReply`, which still reads `"none"` off the wire from a plugin
 * build old enough to write it.
 */
export type ExpectsReply = (typeof EXPECTS_REPLY_VALUES)[number];

/**
 * The envelope the Envoy listener stores and delivers. A field added to it is optional, and every
 * reader of a delivered envelope takes one it does not know without refusing it: the readers in
 * `@legion/envoy-client`, claude-envoy and pi-envoy parse with a stripping or passthrough zod
 * object, and the Legion daemon with Go's `encoding/json` without `DisallowUnknownFields`. Each
 * reader has a row that reads one envelope with a field it does not know and one without it
 * (`envoy-client/src/__tests__/transport.test.ts`, `claude-envoy/tests/envelope-role-field.test.ts`,
 * `pi-envoy/extensions/envoy.test.ts`, and the daemon's `…Envelope…` tests in `internal/notify`,
 * `internal/intake` and `internal/daemon`), so a reader that refuses an unknown key fails its row.
 */
export {
  decodeEnvelope,
  type Envelope,
  EnvelopeSchema,
  EXPECTS_REPLY_VALUES,
  UnsupportedEnvelopeFormatError,
} from "./envelope.generated";

/**
 * The optional string-valued force flag in a GitHub push envelope's payload.
 * Only `"true"` identifies a rewrite; older listeners omit the field.
 */
export const GITHUB_PUSH_FORCED_FIELD = "forced";

/**
 * The shape of a dedupe key the code that sends a message mints once for it: the listener's own
 * `publish.<id>` and `agent.<session>.<id>` (`id.New`, 32 hex digits, `cmd/listener/api.go`), the
 * same two around the shared transport's idempotency key (`crypto.randomUUID`,
 * `@legion/envoy-client/transport`), and any of them behind the role arbiter's forward mark. Each
 * is repeated only by a re-send of its one message: the transport's retry of a send whose answer
 * was lost, the Legion daemon's copy of a role-lane notice (LEGION-108). `scripts/gen-go.ts` emits
 * it as `contracts.MintedDedupeKeyPattern`.
 */
export const MINTED_DEDUPE_KEY_PATTERN =
  "^(?:envoy\\.role\\.forward\\.)?(?:publish|agent\\.[^.]+)\\.(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$";

const mintedDedupeKey = new RegExp(MINTED_DEDUPE_KEY_PATTERN);

/**
 * Whether an envelope's dedupe key names its event, so a second envelope under it is that event
 * arriving again and may be dropped: every Dispatch key (the idempotency key Dispatch supplies),
 * a webhook key that is the source plus the upstream's delivery id, a GitHub CI copy key
 * `github-ci.<delivery>`, and a key minted once per message (`MINTED_DEDUPE_KEY_PATTERN`). Any other
 * key is not a dedupe key at all, because its producer can give two distinct events one: the MCP
 * bridge's content hash, the Go daemon's outbox row id, which restarts with each new store.
 * Every host decides its own dedupe by this rule. In Go, the MsgId a JetStream publish of an
 * envelope on its own topic is stored under follows it with one exception, the Go daemon's outbox
 * key (`bus.KeyNamesTheMessage`, `bus.envelopeMsgID`): a key that names its event
 * (`contracts.DedupeKeyNamesTheUpstreamEvent`), or an outbox key, gives the MsgId the key builds
 * (`bus.MsgIDKey`: for an outbox key, the key and a hash of the envelope's `payload_summary` and
 * `payload`) and the topic, so the stream stores the daemon's republish of one row once and a
 * distinct message under the key as its own; any other key gives the envelope's own `event_id` and
 * topic; and an envelope with no `event_id`, or a delivery exception, gets no MsgId.
 */
export function dedupeKeyNamesItsEvent(envelope: {
  readonly source?: string | undefined;
  readonly source_event_id?: string | undefined;
  readonly dedupe_key?: string | undefined;
}): boolean {
  const key = envelope.dedupe_key;
  if (key === undefined) return false;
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
