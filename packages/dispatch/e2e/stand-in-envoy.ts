import {
  type DispatchEndpoint,
  decodeFanoutQuestion,
  dispatchEndpointPrefix,
  ENVOY_PRESENCE_BUCKET,
  encodeEnvoyPresence,
  encodeFanoutAnswer,
  envoyPresenceKey,
  FANOUT_QUESTION_VERSION,
  FANOUT_SLICES,
} from "@legion/contracts/envoy-native";
import { Kvm } from "@nats-io/kv";
import { connect } from "@nats-io/transport-node";

const fanoutAsk = "envoy.fanout.ask";

const sliceWithFollowers = 0;
const sliceInDoubt = 1;

export interface NativeFollower {
  readonly session: string;
  readonly title: string;
  readonly topics: readonly string[];
}

export interface StandInEnvoy {
  follow(follower: NativeFollower): Promise<void>;
  loseOneList(): void;
  silenceOneSlice(): void;
  stop(): Promise<void>;
}

function follows(topic: string, asked: string): boolean {
  return topic.endsWith(".>") ? asked.startsWith(topic.slice(0, -1)) : topic === asked;
}

/**
 * What a Dispatch server with native followers needs of Envoy to list who follows: fan-out's answers, the
 * presence records, and the listener's answers, which name nobody, so that each agent in a list came from
 * fan-out.
 */
export async function startStandInEnvoy(busUrl: string): Promise<StandInEnvoy> {
  const connection = await connect({ servers: busUrl });
  const presence = await new Kvm(connection).create(ENVOY_PRESENCE_BUCKET);
  const followers: NativeFollower[] = [];
  let inDoubt = false;
  let silent = false;

  const answer = (endpoint: DispatchEndpoint, fields: Readonly<Record<string, unknown>>) => {
    connection.subscribe(`${dispatchEndpointPrefix(endpoint)}*`, {
      callback: (error, message) => {
        if (error !== null) throw error;
        const { request_id } = message.json<{ request_id: string }>();
        message.respond(JSON.stringify({ request_id, ...fields }));
      },
    });
  };
  answer("interests_list", { interests: [], outcome: "interests" });
  answer("sessions_roles", { outcome: "roles", registered: [], unregistered: [] });
  connection.subscribe(fanoutAsk, {
    callback: (error, message) => {
      if (error !== null) throw error;
      const { topic: asked } = decodeFanoutQuestion(message.data);
      const named = followers
        .map(({ session, topics }) => ({
          session,
          topics: topics.filter((topic) => follows(topic, asked)),
        }))
        .filter(({ topics }) => topics.length > 0);
      for (let slice = 0; slice < FANOUT_SLICES; slice += 1) {
        if (silent && slice === sliceInDoubt) continue;
        message.respond(
          encodeFanoutAnswer({
            v: FANOUT_QUESTION_VERSION,
            slice,
            log_id: "log-1",
            log_seq: 1,
            followers: slice === sliceWithFollowers ? named : [],
            ...(inDoubt && slice === sliceInDoubt
              ? { incomplete: ["list_unresolved"] as const }
              : {}),
          })
        );
      }
    },
  });
  await connection.flush();

  return {
    follow: async (follower) => {
      const { session, title } = follower;
      const clientInstanceId = `${session}-process`;
      await presence.put(
        envoyPresenceKey(session, clientInstanceId),
        encodeEnvoyPresence({
          protocol: 1,
          session_id: session,
          client_instance_id: clientInstanceId,
          instance_missing: false,
          plugin: "legion-envoy",
          plugin_version: "0.0.0",
          machine_id: "e2e-native",
          host: "e2e-native",
          dir: "/work",
          title,
          capabilities: [],
        })
      );
      followers.push(follower);
    },
    loseOneList: () => {
      inDoubt = true;
    },
    silenceOneSlice: () => {
      silent = true;
    },
    stop: () => connection.close(),
  };
}
