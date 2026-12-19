/**
 * Preloaded into every `bun test` of this package (bunfig.toml): the test process starts with no
 * variable that names a secrets broker, Dispatch, Envoy or NATS, or a credential for one. A
 * Legion pod sets them for its own session, and a test that starts a session in-process (the
 * channel server's rows, as `ses_claude`) would trade a Dispatch credential at the pod's real
 * broker under the test's session name, and send the pod's own credentials to its stand-ins.
 * CI's Bazel test environment passes none of them. A test that needs one sets it itself. A test
 * fixture's own input in those families, such as the test Postgres server in
 * DISPATCH_TEST_DATABASE_URL, names a `_TEST_` or `_E2E_` server and stays.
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
