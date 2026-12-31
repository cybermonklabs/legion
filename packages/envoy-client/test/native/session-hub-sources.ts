import type { Grant } from "./nats-users";

export const STREAM_COMMIT = "017e202b8de0c8e360a8e55caee4396289d14c2f";

export const MAILBOX_STREAM = {
  subjects: ["notifications.envoy.mailbox.session.>"],
  republish: { src: "notifications.envoy.mailbox.session.>", dest: "envoy.live.session.>" },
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
