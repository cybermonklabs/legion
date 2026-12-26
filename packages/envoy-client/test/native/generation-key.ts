import { catchupGenerationKey, ENVOY_CONTEXT_RECORDS_BUCKET } from "@legion/contracts/envoy-native";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { kvStream, publishExpecting } from "./cluster";
import { START_MS } from "./session-harness";

/**
 * The generation key of envoy_context_records, which a row on the catch-up service
 * (`catchup-service.ts`) writes through a store-account connection: the service's collection pass
 * creates it no sooner than an hour after the service starts, and until then a challenge of a new
 * context carries no `generation_seen`, so a host answers every `contextIsNew` known.
 */

/** The bucket's stream, which holds each key as a message on `$KV.<bucket>.<key>`. */
const RECORDS_STREAM = kvStream(ENVOY_CONTEXT_RECORDS_BUCKET);

/** The metadata key a stream of the rig names its identity under. */
const STREAM_ID_METADATA_KEY = "envoy_stream_id";

/** How long before a minting a host requires the generation key, with room for its clock margin. */
const GENERATION_BEFORE_MINTING_MS = 2 * 60 * 60 * 1000;

/** The bucket's identity, from its stream's metadata: its generation. */
export async function recordsGeneration(connection: NatsConnection): Promise<string> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  const { config } = await jsm.streams.info(RECORDS_STREAM);
  const generation = config.metadata?.[STREAM_ID_METADATA_KEY];
  if (generation === undefined) {
    throw new Error(`${RECORDS_STREAM} carries no ${STREAM_ID_METADATA_KEY}`);
  }
  return generation;
}

/**
 * Creates the key of the bucket's current generation with an empty body, expecting it absent, as
 * storage provisions it and the service's own live tests write it, and returns the time the server
 * stored it, milliseconds since the Unix epoch: a challenge of a new context carries that time as
 * its `generation_seen`.
 */
export async function writeGenerationKey(connection: NatsConnection): Promise<number> {
  const generation = await recordsGeneration(connection);
  const ack = await publishExpecting(
    connection,
    `$KV.${ENVOY_CONTEXT_RECORDS_BUCKET}.${catchupGenerationKey(generation)}`,
    new Uint8Array(),
    { expect: { lastSubjectSequence: 0 } }
  );
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  const stored = await jsm.streams.getMessage(RECORDS_STREAM, { seq: ack.seq });
  if (stored === null) throw new Error(`${RECORDS_STREAM} holds no message at ${ack.seq}`);
  return stored.time.getTime();
}

/**
 * Where a row's driven clock starts so that a host minting the session id at that start answers
 * `contextIsNew` new over a challenge whose `generation_seen` is the generation key's time
 * `generationAt`: START_MS, or later where the key is not old enough by then.
 */
export function mintingStart(generationAt: number): number {
  return Math.max(START_MS, generationAt + GENERATION_BEFORE_MINTING_MS);
}
