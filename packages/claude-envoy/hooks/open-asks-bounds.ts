/**
 * Two of the open-asks hook's three waits, which it runs one after the other: jj's own user config
 * chain for the pane's attribution overlay; then the resolution of Dispatch, which may run a `!`
 * dispatch.token command for up to envoy-client's `COMMAND_TIMEOUT_MS` (10 s); then the Dispatch
 * read of the session's open asks. Claude Code kills the hook at the `timeout` hooks.json gives
 * `open-asks`, and the session then loses its exports and its summary, so the three, after Bun's
 * start-up, must end inside it: tests/open-asks-hook.test.ts holds their sum and a start-up
 * allowance below that timeout. A module of its own so that the test can import them:
 * session-hook.ts runs the hook when it is loaded.
 *
 * That sum is the route of a `!` token credential. A broker credential (envoy-client's
 * `brokerCredential`) runs no token command: `DispatchClient` awaits the credential's headers, the
 * broker's token trade among them, before the fetch, and gives them the client's own deadline,
 * which is `OPEN_ASKS_TIMEOUT_MS` here, less the request's reserve (`credentialDeadline`). A trade
 * of this machine's device login is the detached reader's (`./detached-reader`), and the hook waits
 * on the reader's outcome within that same `OPEN_ASKS_TIMEOUT_MS`.
 */

/** The bound on resolving jj's own user config chain for the overlay. Not
 *  `JJ_CONFIG_PATH_TIMEOUT_MS`, which is the Oh My Pi lane's bound inside the 30 s that harness
 *  gives its session-start handler. A jj that never answers costs the session the export and
 *  nothing else. */
export const JJ_BASE_CHAIN_TIMEOUT_MS = 3_000

export const OPEN_ASKS_TIMEOUT_MS = 3_000

/** The variables that name a shorter jj bound and a shorter read bound than the two above, each a
 *  whole number of milliseconds from 1 to its default (`shorterInterval` in
 *  `../src/shorter-interval.ts`): tests/open-asks-hook.test.ts's rows that run the hook's waits to
 *  their ends name short ones, so each still meets its bound, sooner. */
export const JJ_BASE_CHAIN_TIMEOUT_VARIABLE = "CLAUDE_ENVOY_JJ_CHAIN_TIMEOUT_MS"
export const OPEN_ASKS_TIMEOUT_VARIABLE = "CLAUDE_ENVOY_OPEN_ASKS_TIMEOUT_MS"
