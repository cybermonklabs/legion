import { expect, test } from "bun:test";
import { machineIdentity } from "./environment";

const PANE_SESSION_TYPE = "urn:envoy:params:oauth:token-type:pane-session";

test("a pane identity trades its registrar's subject under the pane-session type and reads no token file", async () => {
  const registrar = "account:system:serviceaccount:legion-system:legion-daemon-exchange";
  const source = machineIdentity({
    AGENT_SECRETS_MACHINE_IDENTITY: "pane",
    AGENT_SECRETS_PANE_REGISTRAR: registrar,
  });
  expect(source).toBeDefined();
  expect(await source?.read()).toEqual({ token: registrar, tokenType: PANE_SESSION_TYPE });
});

test("a pane identity with no registrar is refused, naming the variable", () => {
  expect(() => machineIdentity({ AGENT_SECRETS_MACHINE_IDENTITY: "pane" })).toThrow(
    "AGENT_SECRETS_PANE_REGISTRAR"
  );
});
