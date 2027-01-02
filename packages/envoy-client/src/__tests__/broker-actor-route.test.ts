import { expect, test } from "bun:test";
import { machineIdentity } from "@legion/cipher-client/environment";
import { brokerRouteConfigured } from "../broker-credential";

// The broker variables that Legion tells a role in an Agent Substrate actor (the daemon's
// actorstart environment; the committed start frames under
// packages/daemon/internal/runtime/actors/actorstart/testdata/start-frames hold them). The actor's
// launcher keeps the actor token for Cipher's audience at the token file, as a pod's projected
// token is kept.
const ACTOR_ROLE = {
  AGENT_SECRETS_URL: "https://cipher.legion.example:8443",
  AGENT_SECRETS_KEY_DIR: "/var/run/legion/agent-secrets",
  AGENT_SECRETS_MACHINE_IDENTITY: "oidc",
  AGENT_SECRETS_MACHINE_TOKEN_FILE: "/var/run/legion/agent-secrets-token/token",
  DISPATCH_TOKEN_BROKER: "1",
};

test("an actor role's environment gives its clients a traded broker route with the actor token", () => {
  expect(brokerRouteConfigured(ACTOR_ROLE)).toEqual({ traded: true });
  expect(machineIdentity(ACTOR_ROLE)).toBeDefined();
});

test("an actor role told only the broker and its key directory has no traded route", () => {
  const { AGENT_SECRETS_URL, AGENT_SECRETS_KEY_DIR } = ACTOR_ROLE;
  const route = brokerRouteConfigured({ AGENT_SECRETS_URL, AGENT_SECRETS_KEY_DIR });
  expect(route.traded).toBe(false);
  if (!route.traded) expect(route.gap).toContain("AGENT_SECRETS_MACHINE_IDENTITY");
});
