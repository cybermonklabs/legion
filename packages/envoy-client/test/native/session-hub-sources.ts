import grants from "../../../contracts/fixtures/native-session-grant.json";
import type { Grant } from "./nats-users";

export const COMMITS = {
  rights: "dc3646b10e809c0897d4b8aab490a7dd2dcd1243",
  stream: "017e202b8de0c8e360a8e55caee4396289d14c2f",
};

export const MAILBOX_STREAM = {
  subjects: ["notifications.envoy.mailbox.session.>"],
  republish: { src: "notifications.envoy.mailbox.session.>", dest: "envoy.live.session.>" },
};

export const CALLS_WITHOUT_RIGHT = ["list", "mail", "receipt", "refuse"].map(
  (verb) => `envoy.catchup.v1.${verb}.session.${grants.session_id}.${grants.context_id}`
);

export const SESSION_GRANT: Grant = {
  ...grants,
  publish: [...grants.publish, ...CALLS_WITHOUT_RIGHT],
};

export const SERVICE_GRANTS: Readonly<Record<"reads" | "fanout", Grant>> = {
  reads: {
    publish: ["_INBOX_envoy.session.*.*.catchup.>"],
    subscribe: ["envoy.catchup.v1.*.session.>"],
  },
  fanout: {
    publish: ["notifications.envoy.mailbox.>"],
    subscribe: ["_INBOX_envoy._fanout.>"],
  },
};
