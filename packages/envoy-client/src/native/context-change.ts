import {
  CATCHUP_VERB_TYPES,
  type CatchupAuthority,
  ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES,
  type EnvoyContextBinding,
  type EnvoyContextChangeKind,
  type EnvoyContextManifestTopic,
  type EnvoyContextPartItem,
  encodeCatchup,
  encodeCatchupAuthorityParts,
  encodeCatchupTopicText,
  encodeEnvoyContextManifest,
  encodeEnvoyContextPartRequest,
  envoyTopicDigest,
} from "@legion/contracts/envoy-native";
import type { CatchupRequestBody, ContextChangeVerb } from "./catchup-client";

/**
 * The requests of one context change (a registration, a follow, an unfollow or a retirement). A
 * change whose request body fits ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES is that one request, its
 * body the catch-up codec's. A larger change is part requests under its change id, each packed as
 * full as that bound lets it with the change's topic texts and then a registration's staged
 * authority parts (`encodeCatchupAuthorityParts`), and the change's manifest last, on the change's
 * own subject, which names a registration's `acknowledges` where its body does. Every attempt of
 * the change sends the request whose answer it lacks, so a retry after a lost answer sends that
 * request again under the same change id; a refusal that names a text or part catch-up does not
 * hold (`text_missing`, `authority_missing`) sends them all again from the first, which stores
 * each text and part again before the change commits again. A retirement's body is never past the
 * bound, so it is always one request, as its subject takes no part request.
 */

/** The kind a manifest names for each change verb, which must match its subject. */
const CHANGE_KINDS: Record<ContextChangeVerb, EnvoyContextChangeKind> = {
  register: "registration",
  follow: "follow",
  unfollow: "unfollow",
  retire: "retirement",
};

/** The refusals after which a change in parts stores every text and part again and commits again
 *  under its change id. */
const RESTORE_REFUSALS: readonly string[] = ["text_missing", "authority_missing"];

const encoder = new TextEncoder();

/** One request of a change: its body, and how many items a part request stores, which its part
 *  answer's `stored` names; 0 for the manifest and for the whole change in one request, whose
 *  answer ends the change. */
export interface ChangeRequest {
  readonly body: Uint8Array;
  readonly items: number;
}

/** What a part request of `change` adds to its items' bytes: the bytes before its first item and
 *  before each item's own. The contracts keep that layout to themselves, so they are read from two
 *  encodings of their encoder. */
function partOverhead(change: string): { readonly head: number; readonly each: number } {
  const item: EnvoyContextPartItem = {
    kind: "staged_authority_part",
    index: 0,
    bytes: new Uint8Array(1),
  };
  const one = encodeEnvoyContextPartRequest({ change, items: [item] }).length;
  const two = encodeEnvoyContextPartRequest({ change, items: [item, item] }).length;
  const each = two - one - item.bytes.length;
  return { head: one - each - item.bytes.length, each };
}

/** The part requests of change `change` and its manifest last, naming `acknowledges` where given.
 *  A topic named twice is staged once, since the manifest names each topic once. */
function stageParts(
  change: string,
  kind: EnvoyContextChangeKind,
  topics: readonly string[],
  authority: readonly Uint8Array[],
  acknowledges: EnvoyContextBinding | undefined
): ChangeRequest[] {
  const { head, each } = partOverhead(change);
  const requests: ChangeRequest[] = [];
  let items: EnvoyContextPartItem[] = [];
  let size = head;
  const flush = () => {
    requests.push({ body: encodeEnvoyContextPartRequest({ change, items }), items: items.length });
    items = [];
    size = head;
  };
  const add = (item: EnvoyContextPartItem) => {
    if (
      items.length > 0 &&
      size + each + item.bytes.length > ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES
    ) {
      flush();
    }
    items.push(item);
    size += each + item.bytes.length;
  };
  const named = new Set<string>();
  const touched: EnvoyContextManifestTopic[] = [];
  for (const topic of topics) {
    const t = envoyTopicDigest(topic);
    if (named.has(t)) continue;
    named.add(t);
    touched.push({ t, f: kind !== "unfollow" });
    add({ kind: "topic_text", index: 0, bytes: encodeCatchupTopicText(topic) });
  }
  for (const [index, bytes] of authority.entries()) {
    add({ kind: "staged_authority_part", index, bytes });
  }
  if (items.length > 0) flush();
  const manifest = encodeEnvoyContextManifest({
    change,
    kind,
    topics: touched,
    parts: authority.length,
    ...(acknowledges === undefined ? {} : { acknowledges }),
  });
  requests.push({ body: encoder.encode(manifest), items: 0 });
  return requests;
}

/** The fields of a change's request body its part requests and manifest carry: the topics of a
 *  registration, a follow or an unfollow, and a registration's authority and `acknowledges`. */
interface ChangeFields extends Partial<CatchupAuthority> {
  readonly change: string;
  readonly topics?: readonly string[];
  readonly acknowledges?: EnvoyContextBinding;
}

/** A change of one verb under its change id, and the request its next attempt sends. */
export class ContextChange<V extends ContextChangeVerb> {
  readonly verb: V;
  readonly change: string;
  private readonly session: string;
  private readonly body: CatchupRequestBody<V> & { readonly change: string };
  /** Its part requests and its manifest, once its whole body was past the bound. */
  private parts: readonly ChangeRequest[] | undefined;
  /** The part request or manifest its next attempt sends. */
  private next = 0;

  constructor(session: string, verb: V, body: CatchupRequestBody<V> & { readonly change: string }) {
    this.session = session;
    this.verb = verb;
    this.body = body;
    this.change = body.change;
  }

  /**
   * The request attempt `requestId` sends: the whole change, its body naming that request id,
   * while it fits the bound; else the part request or manifest whose answer the change lacks. It
   * throws what the contracts' encoders refuse, before anything is sent.
   */
  request(requestId: string): ChangeRequest {
    if (this.parts === undefined) {
      const [requestType] = CATCHUP_VERB_TYPES[this.verb];
      const whole = encoder.encode(
        encodeCatchup(requestType, { ...this.body, request_id: requestId } as never)
      );
      if (whole.length <= ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES) return { body: whole, items: 0 };
      const fields: ChangeFields = this.body;
      const { topics = [], scope, read_only, projects, acknowledges } = fields;
      const authority =
        scope === undefined || read_only === undefined || projects === undefined
          ? []
          : encodeCatchupAuthorityParts(this.session, { scope, read_only, projects });
      this.parts = stageParts(
        this.change,
        CHANGE_KINDS[this.verb],
        topics,
        authority,
        acknowledges
      );
    }
    return this.parts[this.next] as ChangeRequest;
  }

  /** Catch-up stored the part request sent last: the next attempt sends the next request. */
  stored(): void {
    this.next += 1;
  }

  /** Whether `refused` names a text or part catch-up does not hold, after which every request of
   *  the change goes again from the first (`again`). */
  restores(refused: string): boolean {
    return RESTORE_REFUSALS.includes(refused);
  }

  /** Sends every request again from the first. */
  again(): void {
    this.next = 0;
  }
}
