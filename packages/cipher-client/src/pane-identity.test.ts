import { expect, test } from "bun:test";
import { machineIdentity } from "./environment";

// The wire name the broker admits a tmux pane's trade under (oauthwire.SubjectTokenTypePaneSession),
// written out so this test reads the wire and not this package's own constant.
const PANE_SESSION_TYPE = "urn:envoy:params:oauth:token-type:pane-session";

// A tmux pane holds no machine token: its trade names the registrar that registered its session and
// key, and presents nothing else for the broker to verify (INFRA-3570). The pane's key proves the
// registration, and the trade carries the session it asks for.
test("a pane identity trades its registrar's subject under the pane-session type and reads no token file", async () => {
  const registrar = "account:system:serviceaccount:legion-system:legion-daemon-exchange";
  const source = machineIdentity({
    AGENT_SECRETS_MACHINE_IDENTITY: "pane",
    AGENT_SECRETS_PANE_REGISTRAR: registrar,
  });
  expect(source).toBeDefined();
  expect(await source?.read()).toEqual({ token: registrar, tokenType: PANE_SESSION_TYPE });
});

// A pane identity that names no registrar can prove nothing, so it is refused at once, naming the
// variable, rather than trading an empty subject.
test("a pane identity with no registrar is refused, naming the variable", () => {
  expect(() => machineIdentity({ AGENT_SECRETS_MACHINE_IDENTITY: "pane" })).toThrow(
    "AGENT_SECRETS_PANE_REGISTRAR"
  );
});
