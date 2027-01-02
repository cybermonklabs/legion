import { randomUUID } from "node:crypto";

import { harnessPorts, withoutHarnessPort } from "./harness-ports";

/** A second Dispatch server beside the stack's, on a database of its own and with the stack's fakes. */
export function ownServerEnv(database: string) {
  const ports = harnessPorts();
  return {
    ...withoutHarnessPort("dispatch"),
    DATABASE_URL: database,
    DISPATCH_E2E_SIGNIN: "",
    DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY: randomUUID(),
    ...(ports.fakeBroker.port ? { FAKE_BROKER_PORT: String(ports.fakeBroker.port) } : {}),
    ...(ports.fakeEnvoy.port ? { FAKE_ENVOY_PORT: String(ports.fakeEnvoy.port) } : {}),
    ...(ports.fakeGithub.port ? { FAKE_GITHUB_PORT: String(ports.fakeGithub.port) } : {}),
    ...(ports.fakeModel.port ? { FAKE_MODEL_PORT: String(ports.fakeModel.port) } : {}),
  };
}
