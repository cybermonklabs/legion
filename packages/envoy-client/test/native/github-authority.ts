import {
  ENVOY_AUTHORITY_INDEX_SUBJECT,
  ENVOY_AUTHORITY_PASS_SUBJECT,
  ENVOY_AUTHORITY_RECORD_PREFIX,
  ENVOY_CONTROL_PASS_SUBJECT,
  ENVOY_CONTROL_STREAM,
  encodeCatchup,
  repositoryAuthoritySubject,
} from "@legion/contracts/envoy-native";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { NOTIFICATIONS_STREAM, STREAM_ID_METADATA_KEY } from "./cluster";

/**
 * Catch-up sends a context a copy of a GitHub event only once the event's repository is in the
 * set of a project the context's scope permits, as fan-out's owner of partition 0 records it, and
 * only while that owner's newest authority pass covers ENVOY_NOTIFICATIONS to within 60 s of its
 * newest message. No fan-out runs on the native cluster, so a row writes those records itself, as
 * catch-up's own tests do (catchuptest.Writer): `owner`/`repo`'s authority record naming
 * `projects`, the authority index naming that record, and a pass in which each project's read
 * succeeded, covering ENVOY_NOTIFICATIONS' newest message, its leading copy on ENVOY_CONTROL first.
 * `harness` is a store-account connection.
 */
export async function storeRepositoryAuthority(
  harness: NatsConnection,
  owner: string,
  repo: string,
  projects: readonly string[]
): Promise<void> {
  const js = jetstream(harness);
  const jsm = await jetstreamManager(harness, { checkAPI: false });
  const lastOn = async (stream: string, subject: string): Promise<number> =>
    (await jsm.streams.getMessage(stream, { last_by_subj: subject }).catch(() => null))?.seq ?? 0;
  const store = async (subject: string, body: string): Promise<number> =>
    (await js.publish(subject, body)).seq;
  const identity = async (stream: string): Promise<string> => {
    const id = (await jsm.streams.info(stream)).config.metadata?.[STREAM_ID_METADATA_KEY];
    if (id === undefined) throw new Error(`${stream} carries no ${STREAM_ID_METADATA_KEY}`);
    return id;
  };

  const sorted = [...projects].sort();
  const subject = repositoryAuthoritySubject(owner, repo);
  const record = await store(
    subject,
    encodeCatchup("CatchupRepositoryAuthorityRecord", {
      predecessor_seq: await lastOn(NOTIFICATIONS_STREAM, subject),
      repositories: [{ owner, repo, projects: sorted }],
    })
  );
  const index = await store(
    ENVOY_AUTHORITY_INDEX_SUBJECT,
    encodeCatchup("CatchupAuthorityIndex", {
      keys: [{ key: subject.slice(ENVOY_AUTHORITY_RECORD_PREFIX.length), seq: record }],
    })
  );
  const { state } = await jsm.streams.info(NOTIFICATIONS_STREAM);
  const pass = {
    authority_index_seq: index,
    projects: sorted.map((project) => ({ project, outcome: "succeeded" as const })),
    control_stream_id: await identity(ENVOY_CONTROL_STREAM),
    notifications_stream_id: await identity(NOTIFICATIONS_STREAM),
    covered_seq: state.last_seq,
    covered_at: state.last_ts,
  };
  await store(
    ENVOY_CONTROL_PASS_SUBJECT,
    encodeCatchup("CatchupPassRecord", {
      ...pass,
      predecessor_seq: await lastOn(ENVOY_CONTROL_STREAM, ENVOY_CONTROL_PASS_SUBJECT),
    })
  );
  await store(
    ENVOY_AUTHORITY_PASS_SUBJECT,
    encodeCatchup("CatchupPassRecord", {
      ...pass,
      predecessor_seq: await lastOn(NOTIFICATIONS_STREAM, ENVOY_AUTHORITY_PASS_SUBJECT),
    })
  );
}
