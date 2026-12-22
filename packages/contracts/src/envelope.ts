import { z } from "zod";

const isSubject = (value: unknown): value is string =>
  typeof value === "string" && value.length > 0;

/**
 * What a message says about the reply it wants, as the envelope carries it: the JSON literal
 * `false` for no reply, `"optional"` for one the sender invites without waiting, `"required"` for
 * one it waits on. A message that says nothing about a reply omits the field. The literal `false`
 * replaced the old string `"none"`, so a reader asking "does this want a reply?" reads the value
 * itself rather than one word out of three. `scripts/gen-go.ts` emits the field as the
 * hand-written `contracts.ExpectsReply`, which still reads `"none"` off the wire from a plugin
 * build old enough to write it.
 */
export const EXPECTS_REPLY_VALUES = [false, "optional", "required"] as const;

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
export const EnvelopeSchema = z.object({
  event_id: z.string().min(1),
  source: z.enum([
    "agent",
    "human",
    "envoy",
    "github",
    "slack",
    "whatsapp",
    "ghostwispr",
    "dispatch",
  ]),
  source_event_id: z.string().min(1),
  source_session: z.string().optional(),
  /**
   * The dedupe key a sender gave the message this one reports on, set only by Envoy on its reports
   * to a sender that asked for receipts, a Legion daemon's role publish under its own session: the
   * dead letter of a kept copy of the message no session took, and the receipt that a holder's
   * session took it, sent when that session answered the frame done, for a frame the publish route
   * forwarded at once and for one a kept lane forwarded alike. Both go on the daemon's report
   * subject, `notifications.legion.<project>.reports`. `source_event_id` names that message's event,
   * which the listener assigned; this names it by the key the sender chose, so the sender finds the
   * message it published without reading the report's text. A Legion daemon's notice core maps
   * each report to its notice by it.
   */
  source_dedupe_key: z.string().min(1).optional(),
  topic: z.custom<string>(isSubject, { message: "topic must be a non-empty subject" }),
  dedupe_key: z.string().min(1),
  issued_at: z.number().int(),
  expires_at: z.number().int().optional(),
  /**
   * The Unix-millisecond time the listener kept this copy because it could not deliver it,
   * present only on a copy the listener forwards from the kept lane, so the holder it reaches can
   * judge how old the message is.
   */
  kept_at: z.number().int().optional(),
  /**
   * `mention_dedupe_keys` holds, per mentioned session id, the dedupe key that session's own
   * send of this comment went under - the key `agent.<session>.<comment>:<target>:<the mention's
   * mode>` its host claims when the mention's send lands - for every session of the comment
   * whose mention has settled: one the mention delivered to as well as one whose every attempt
   * then failed. A mention still in flight is left out, its key being one no host has claimed
   * yet: a copy carrying it would claim that key in the mention's place, and the mention's own
   * send would then be dropped at the host.
   *
   * Dispatch's outbox writes it, on a copy it keeps on a role's kept lane, and only there; both
   * forwarders of that lane read it - the handover behind the keep and the drain that hands the
   * lane to the role's next holder - and key the copy they hand a holder by that holder's own
   * entry. The holder a kept copy reaches is unknown when it is kept, and a host drops only a
   * dedupe key it has claimed itself, so one stored key shows the comment twice to every other
   * mentioned session that claims the role.
   */
  mention_dedupe_keys: z.record(z.string(), z.string()).optional(),
  /**
   * The role this message was sent for, set only on a direct send Dispatch's API made to a role's
   * holder for a route to that role. The listener takes it only from Dispatch's own caller
   * identity, and reads it to find the message when another session takes the role, so the role's
   * next holder receives it. A reader that does not know the field ignores it.
   */
  role: z.string().min(1).optional(),
  payload_summary: z.string().min(1),
  payload: z.string().optional(),
  payload_ref: z.string().optional(),
  trace_id: z.string().min(1),
  sender: z
    .object({
      session_id: z.string().min(1),
      machine: z.string().optional(),
      cwd: z.string().optional(),
      title: z.string().optional(),
      roles: z.array(z.string()).optional(),
    })
    .optional(),
  in_reply_to: z.string().min(1).optional(),
  supersedes: z.string().min(1).optional(),
  urgency: z.enum(["low", "med", "high", "blocking"]).optional(),
  expects_reply: z.literal(EXPECTS_REPLY_VALUES).optional(),
  /**
   * The `X-GitHub-Event` of the delivery a GitHub envelope stands for, on a non-CI envelope of a
   * listener that publishes GitHub's body (`ENVOY_GITHUB_BODIES`), beside exactly one of
   * `github_body` and `github_body_omitted`.
   */
  github_event: z.string().min(1).optional(),
  /** GitHub's body as GitHub sent it, a JSON text, read whole: no field of it is cut. */
  github_body: z.string().min(2).optional(),
  /**
   * The marker of a body too large for one message: why it was left out, its size in bytes, and
   * the delivery and the object it names, which a reader reads from GitHub once. The envelope
   * keeps its capped `payload`.
   */
  github_body_omitted: z
    .object({
      body_omitted: z.string().min(1),
      body_bytes: z.number().int().min(0),
      event: z.string().min(1),
      action: z.string().optional(),
      delivery: z.string().min(1),
      repository: z.string().min(1),
      object_id: z.string().optional(),
      object_name: z.string().optional(),
      number: z.string().optional(),
      head_sha: z.string().optional(),
      before: z.string().optional(),
      pusher: z.string().optional(),
      sender: z.string().optional(),
      head_subject: z.string().optional(),
    })
    .optional(),
});

export type Envelope = z.infer<typeof EnvelopeSchema>;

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
 * Every host decides its own dedupe by this rule. In Go it also decides the MsgId a JetStream
 * publish of an envelope on its own topic is stored under
 * (`contracts.DedupeKeyNamesTheUpstreamEvent`, `bus.envelopeMsgID`): the dedupe key and topic for
 * a key that names its event; otherwise the envelope's own `event_id` and topic, and no MsgId for
 * an envelope with no `event_id` or for a delivery exception.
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
