import {
  API_CALL_RULE,
  DISPATCH_API_METHODS,
  type DispatchToolSpec,
  dispatchApiCallProblem,
} from "./shared";

export function dispatch_api() {
  return {
    name: "dispatch_api",
    order: 5900,
    example: {
      path: "/api/v2/issues/DSP-1/events?limit=200",
      expect_owner: "owner@example.org",
    },
    description:
      "Call a Dispatch HTTP API route under /api/v2 or /api/v1 with this session's credential. " +
      "List the routes of a version with `dispatch api --path /api/v2` or `dispatch api --path /api/v1`. " +
      "The command also reads /auth/whoami. " +
      "PUT /api/internal/session-moves/<session_id> and POST /api/v2/session-moves each reserve a session move. Use no query for these routes. " +
      "The command sends no other session-move request, and no other request under /api/internal. " +
      "For writes with a named command, use that command. " +
      "For an issue comment POST through a local socket, use dispatch proxy with an Idempotency-Key. " +
      "A POST under /api/v1 can send a caller-supplied Idempotency-Key. " +
      "POST /api/v2/asks/<uuid>/approval-review-corrections requires an Idempotency-Key and keyed_outcome. It accepts a query after the path. " +
      "The command sends a new Idempotency-Key for each PUT or DELETE to /api/v2 whose route reads one. " +
      "The command follows no redirects. It repeats a write after a lost answer only in keyed_outcome mode, using the same key, method, path and body. " +
      "With keyed_outcome, standard output reports created or replayed with a receipt, committed_no_receipt, in_flight, or refused with a code. " +
      "A known refusal exits 1. An uncertain response can also exit 1 without a JSON outcome. Use the same key, method, path and body when checking again. " +
      "\n\nAn ordinary HTTP 2xx response exits 0 once the complete response arrives and passes the credential check. " +
      "Dispatch JSON prints indented. " +
      "Other bodies and attachments print byte for byte. CLI warnings go to standard error. " +
      "For a historical GET, set as_of in the path or use a credential with a past time. " +
      "The `Left out at` notice lists omitted fields on standard error. " +
      "The command never cuts a successful response. For a session move it prints the status and leaves out the body. " +
      "\n\nThe command sends a session move once. For any other request, it retries OVERLOADED and EDIT_QUEUE_FULL before Dispatch runs the request. " +
      "For GET, it also retries DATABASE_BUSY and REQUEST_TIMEOUT. " +
      "It uses Retry-After and makes at most three sends for these refusals, within the command deadline. " +
      "If Dispatch says the token is no longer live, nothing ran. " +
      "\n\nA sent write may have taken effect after an in-flight timeout, a lost or partial response, or a Dispatch server error. " +
      "Read the affected record before retrying, even if you received a status. " +
      "CREDENTIAL_ECHOED suppresses a response containing the request token or proof. Check the record before retrying a write. " +
      "A request failure exits 1 and reports the Dispatch code and any hint, or just the HTTP status for other responses and a refused session move. " +
      "For a session move that the server has no route for, it adds NO_ROUTE to the status. " +
      "For SEARCH_BUSY or SEARCH_TIMEOUT on GET, it prints dispatch search's retry advice. Invalid usage exits 2. " +
      "\n\nWhen no session host runs the command, for example in GitHub Actions, use the Dispatch environment settings. " +
      "For broker authentication, set DISPATCH_SESSION_ID or use AGENT_SECRETS_SESSION as the fallback.",
    arguments: (z) => ({
      path: z
        .string({ min: 1 })
        .describe(
          'Use a route under /api/v2 or /api/v1, or /auth/whoami for a GET. Put the query after ?. For /api/v2/session-moves, use POST and no query. For /api/internal/session-moves/<session_id>, use PUT and no query. Omit the scheme and host. Use no . or .. segments. Before ?, percent-encode ", <, >, ^, `, {, | and }.'
        ),
      method: z
        .enum(DISPATCH_API_METHODS)
        .describe("Omit for GET. Use POST, PUT, PATCH or DELETE for a write.")
        .optional(),
      idempotency_key: z
        .string()
        .describe(
          "Send this existing Idempotency-Key on every attempt of a v1 POST or an approval correction."
        )
        .optional(),
      keyed_outcome: z.boolean().describe("Return a JSON outcome for a keyed POST.").optional(),
      expect_owner: z
        .string({ min: 1 })
        .describe("For a GET, first check that /auth/whoami names this person's login.")
        .optional(),
      body: z
        .string()
        .describe(
          "Pass JSON only with method. The command sends it unchanged as application/json. Use --body-file <path> or --body-file - for standard input."
        )
        .optional(),
    }),
    validation: {
      check: (value) => dispatchApiCallProblem(value) === undefined,
      message: API_CALL_RULE,
      refusal: (value) => dispatchApiCallProblem(value) ?? API_CALL_RULE,
    },
    strict: true,
  } as const satisfies DispatchToolSpec;
}
