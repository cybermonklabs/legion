import {
  CATCHUP_RECOVERY_METADATA_PREFIX,
  ENVOY_CONTEXT_RECORDS_BUCKET,
} from "@legion/contracts/envoy-native";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { kvStream, NOTIFICATIONS_STREAM } from "./cluster";

/**
 * States of the catch-up service's stores (`catchup-service.ts`) that a row makes through NATS
 * alone, as the service's own live tests make them: an ENVOY_NOTIFICATIONS whose recovery history
 * no reader decodes, and an envoy_context_records that refuses every write. Each takes `harness`,
 * a store-account connection, and returns the call that undoes it.
 */

/** The context records bucket's stream, which holds each key as a message on
 *  `$KV.<bucket>.<key>`. */
const RECORDS_STREAM = kvStream(ENVOY_CONTEXT_RECORDS_BUCKET);

/** Adds to ENVOY_NOTIFICATIONS' metadata a recovery entry no reader decodes, so the service's
 *  read of the stream's history fails and every registration it classifies resolves
 *  unavailable; the call it returns puts the metadata back. */
export async function failHistoryRead(harness: NatsConnection): Promise<() => Promise<void>> {
  const jsm = await jetstreamManager(harness, { checkAPI: false });
  const { metadata = {} } = (await jsm.streams.info(NOTIFICATIONS_STREAM)).config;
  await jsm.streams.update(NOTIFICATIONS_STREAM, {
    metadata: { ...metadata, [`${CATCHUP_RECOVERY_METADATA_PREFIX}invalid`]: '{"broken":true}' },
  });
  return async () => {
    await jsm.streams.update(NOTIFICATIONS_STREAM, { metadata });
  };
}

/**
 * Gives envoy_context_records' stream a byte limit just above what it holds and fills it to that
 * limit with keys `fill.<n>`, which no context names, as the service's full-bucket live tests fill
 * it: each size of filler until the stream refuses one, down to an empty body, so the bucket then
 * refuses every write. The call it returns purges those keys and takes the limit away again.
 */
export async function fillRecords(harness: NatsConnection): Promise<() => Promise<void>> {
  const jsm = await jetstreamManager(harness, { checkAPI: false });
  const js = jetstream(harness);
  const { config, state } = await jsm.streams.info(RECORDS_STREAM);
  await jsm.streams.update(RECORDS_STREAM, { ...config, max_bytes: state.bytes + (64 << 10) });
  let n = 0;
  for (const size of [4096, 512, 64, 0]) {
    for (;;) {
      n += 1;
      const stored = await js
        .publish(`$KV.${ENVOY_CONTEXT_RECORDS_BUCKET}.fill.${n}`, new Uint8Array(size))
        .then(
          () => true,
          () => false
        );
      if (!stored) break;
    }
  }
  return async () => {
    await jsm.streams.purge(RECORDS_STREAM, {
      filter: `$KV.${ENVOY_CONTEXT_RECORDS_BUCKET}.fill.>`,
    });
    await jsm.streams.update(RECORDS_STREAM, config);
  };
}
