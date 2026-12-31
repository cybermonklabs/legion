import grants from "../../../contracts/fixtures/native-session-grant.json";
import type { Grant } from "./nats-users";

/** The commit that declares the session's rights, and the one that declares the mailbox stream. */
export const COMMITS = {
  rights: "c228919e48b98a613bd20c1f9bf71bbcce8012d6",
  stream: "017e202b8de0c8e360a8e55caee4396289d14c2f",
};

/** All that the hub's test takes from the declared stream: what it stores, and where it repeats it. */
export const MAILBOX_STREAM = {
  subjects: ["notifications.envoy.mailbox.session.>"],
  republish: { src: "notifications.envoy.mailbox.session.>", dest: "envoy.live.session.>" },
};

/** The calls of session mail that the session's rights do not name yet. */
export const CALLS_WITHOUT_RIGHT = ["list", "mail", "receipt", "refuse"].map(
  (verb) => `envoy.catchup.v1.${verb}.session.${grants.session_id}.${grants.context_id}`
);

export const SESSION_GRANT: Grant = {
  ...grants,
  publish: [...grants.publish, ...CALLS_WITHOUT_RIGHT],
};

/** The parts of the services' rights that session mail needs of them. */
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
