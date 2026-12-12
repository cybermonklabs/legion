import {
  ENVOY_PRESENCE_BUCKET,
  ENVOY_PRESENCE_PROTOCOL,
  type EnvoyPresence,
  encodeEnvoyPresence,
  envoyPresenceKey,
} from "@legion/contracts";
import type { NativePeriods } from "./clock";
import type { ContextInbox } from "./inbox";
import { writeKvKey } from "./kv-record";

/**
 * A client instance's presence in `envoy_presence`, put at each presence interval through the
 * session account's import: the key `envoyPresenceKey(sid, instance)` and the value
 * `encodeEnvoyPresence` writes. A client that has no instance id writes under the missing key
 * (`<sid>._`) with `instance_missing`, and no id is made up for it. The value holds no time: a
 * reader takes a presence's age from the time the server stored the entry.
 */

/** What the host tells about its session, the presence value's metadata. */
export type NativePresenceMetadata = Omit<
  EnvoyPresence,
  "protocol" | "session_id" | "client_instance_id" | "instance_missing"
> & {
  /** The client instance's stable id; absent for a client that has none. */
  readonly clientInstanceId?: string;
};

/** The KV subject of a presence key, `$KV.<bucket>.<sid>.<instance>`. */
function presenceKeySubject(sid: string, clientInstanceId: string): string {
  return `$KV.${ENVOY_PRESENCE_BUCKET}.${envoyPresenceKey(sid, clientInstanceId)}`;
}

/** The subject and value of session `sid`'s presence. It throws for metadata the contracts'
 *  codec refuses, an empty instance id among them. */
export function presenceEntry(
  sid: string,
  metadata: NativePresenceMetadata
): { readonly subject: string; readonly value: string } {
  const { clientInstanceId, ...rest } = metadata;
  if (clientInstanceId === "") throw new TypeError("a client instance id is never empty");
  const instance = clientInstanceId ?? "";
  return {
    subject: presenceKeySubject(sid, instance),
    value: encodeEnvoyPresence({
      ...rest,
      protocol: ENVOY_PRESENCE_PROTOCOL,
      session_id: sid,
      client_instance_id: instance,
      instance_missing: clientInstanceId === undefined,
    }),
  };
}

/**
 * Puts session `sid`'s presence on `inbox`, the context inbox of a connection whose grant reaches
 * the session's presence keys, and waits `requestTimeoutMs` of the inbox's clock for the
 * acknowledgement. It throws when the put was not stored.
 */
export async function putPresence(
  inbox: ContextInbox,
  sid: string,
  metadata: NativePresenceMetadata,
  periods: NativePeriods
): Promise<void> {
  const { subject, value } = presenceEntry(sid, metadata);
  const written = await writeKvKey(inbox, subject, value, periods.requestTimeoutMs);
  if (written.type !== "stored") {
    throw new Error(
      written.type === "conflict"
        ? "the presence put was refused for a last sequence it never named"
        : `the presence put failed: ${written.reason}`
    );
  }
}
