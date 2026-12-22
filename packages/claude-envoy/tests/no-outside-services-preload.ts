/**
 * A Legion pod sets broker, Dispatch, Envoy and NATS variables for its own session. An
 * in-process test session would use those credentials at the pod's real services, so this
 * package's bunfig.toml preloads their removal. Tests set the values they need themselves.
 * Names containing `_TEST_` or `_E2E_` stay as fixture inputs, such as
 * DISPATCH_TEST_DATABASE_URL.
 */
import { BROKER_VARIABLES } from "@legion/cipher-client/environment"
import { METADATA_HOST_VAR } from "@legion/cipher-client/metadata-identity"

const named: readonly string[] = [...BROKER_VARIABLES, METADATA_HOST_VAR].filter(
  (name) => name !== "HOME" && name !== "XDG_STATE_HOME",
)
const families = /^(AGENT_SECRETS|DISPATCH|ENVOY|NATS)_/
const fixtureInputs = /_(TEST|E2E)_/

for (const name of Object.keys(process.env)) {
  if ((families.test(name) && !fixtureInputs.test(name)) || named.includes(name)) {
    delete process.env[name]
  }
}
