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
