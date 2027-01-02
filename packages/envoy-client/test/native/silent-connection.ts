import type { NatsConnection } from "@nats-io/nats-core";

export const withoutPublish = (connection: NatsConnection): NatsConnection =>
  new Proxy(connection, {
    get: (target, key) => {
      if (key === "publish") return () => {};
      const value: unknown = Reflect.get(target, key);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
