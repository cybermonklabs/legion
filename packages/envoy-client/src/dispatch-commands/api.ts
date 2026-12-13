// packages/envoy-client/src/dispatch-commands/api.ts
//
// `dispatch api` (`dispatch_api` in `@legion/contracts`): one request of a route under `/api/v1`
// that no named command sends, a GET or the method `--method` names, sent through the client
// the spec commands use, so it presents the credential every spec command presents (a set
// bearer, the token files' broker token, else a token traded at the secrets broker, with a new
// DPoP proof for the request), and the answer's body printed: Dispatch's JSON indented, as every
// spec command prints it, for `jq` to read, and any other body of a 2xx as it came, byte for
// byte. An attachment (a file version, a document version read with `?download=true`) is stored
// content whatever its type, JSON included, so it is never parsed. A 2xx whose body holds a
// credential the command presented is not printed: it is refused (`DispatchCredentialEchoError`).
// The contract's rule refused a path that could leave `/api/v1` (`apiPathProblem`), and a body
// with no method (`apiCallProblem`), before this runs. The request goes through
// `DispatchClient.readRoute` or `sendRoute`, with no redirect followed and no `Idempotency-Key`,
// and is sent again only after an answer that says sending it again repeats nothing: once more
// after Dispatch answers that the token it presented is not live (Dispatch authenticated
// nothing, so nothing ran), and, once the answer's `Retry-After` passes, after a
// `429 OVERLOADED` or `429 EDIT_QUEUE_FULL` (Dispatch answers both before the request runs) or a
// GET's `503 DATABASE_BUSY` or `503 REQUEST_TIMEOUT`. It sends at most
// three times and never waits past the client's deadline. The command prints a refusal and
// exits 1. A write that may have taken effect throws `DispatchWriteUnsettledError`.
//
// A script and a job send it too: a broker token is bound to a key, so no script can send it as a
// bearer. Where no host is found, as in a GitHub Actions job, the CLI reads Dispatch from the
// environment alone (`unhostedDispatch`, host-session.ts). In a session whose AskGate reviews
// Dispatch writes, it sends only GET and Dispatch's markdown round trip (`ROUND_TRIP`), which
// write nothing. It refuses every other request and names the command that makes the write,
// which the gate reviews (`gatedWrite`, src/askgate-marker.ts), or says that no command the
// session may run makes it. The gate sits in the command itself (`sendApiCall`), under a host and
// with none. A command whose spec binds its routes is refused a write there as this command is
// (`gatedWriteRefusal`, route-tools.ts), so the refusal names none.

import type { DispatchApiMethod } from "@legion/contracts";
import { type AskgateState, askgateState } from "../askgate-marker";
import { commandName } from "../dispatch-command";
import type { DispatchClient } from "../dispatch-http";
import { SESSION_VARIABLES, sessionDirectory } from "../dispatch-session-directory";
import { ToolInputError } from "../tool-input-errors";
import { ReadCut } from "./as-of";
import {
  type DispatchToolResult,
  defined,
  optionalString,
  type SessionContext,
  stringArg,
  type ToolArguments,
} from "./context";
import { searchNotRun } from "./failures";
import { withWriteRecipients } from "./results";

/**
 * The sole non-GET request exempt from AskGate: POST to this exact path, with no query.
 * The server declares it `scopeNoWrite`: it writes nothing and reads no row
 * (packages/envoy/internal/dispatch/api/route_api_v1_markdown_round-trip+post.go).
 */
const ROUND_TRIP = "/api/v1/markdown/round-trip";

/** The requests `dispatch api` may send while AskGate reviews Dispatch writes. */
const ALLOWED_REQUESTS = `dispatch api sends only GET and POST ${ROUND_TRIP} with no query here`;

function allowedRequests(call: string): string {
  return call === "dispatch api" ? ALLOWED_REQUESTS : `${call} sends only GET here`;
}

/** Why the gate refuses a write of `call` here, as the refusal and its ledger line's AskGate mark
 *  say it: AskGate reviews the hand-written `dispatch` commands, and no write that `dispatch api`
 *  or a command whose spec binds its routes sends. */
function gatedWhy(call: string): string {
  return `this session's AskGate reviews Dispatch writes, so ${allowedRequests(call)}`;
}

/** What the refusal says of a route no row holds: no `dispatch` command a gated session may run
 *  makes that write, since a command whose spec binds the route is refused it there too
 *  (`gatedWriteRefusal`). */
const NO_ROW = "no dispatch command this session may run makes this write";

/** A write route a `dispatch` command sends: its method, its path with each `{name}` standing for
 *  one segment, and the commands that send it. */
export interface WriteRoute {
  readonly method: DispatchApiMethod;
  readonly pattern: string;
  readonly commands: readonly string[];
}

/**
 * Each write route a hand-written `dispatch` command sends, with the commands that send it, which
 * the refusal of a gated session names, and the first of which `dispatch proxy`'s 405 for that
 * write names (dispatch-proxy.ts, `methodRefusal`): commands that session may run. A route that
 * writes nothing has a row too, naming the command that sends it: the gate refuses
 * `markdown/file-round-trip`, `related`, `delivery-rank` and `results/dry-run` all the same, and
 * lets only `markdown/round-trip`, with no query, through `dispatch api` ({@link ROUND_TRIP}). No
 * command whose spec binds its routes is named: the gate refuses each of its writes as it refuses
 * this command's (`routeCommand`), so a route only such a command sends has no row, and the refusal
 * says that no command the session may run makes it (`NO_ROW`). A write method of `DispatchClient`
 * that no hand-written command calls has no row either, `callRoute` among them, and neither has
 * `sendRoute`, which sends the route its caller names: `dispatch-api-routes.test.ts` names each
 * in its `NO_COMMAND`, and holds the table to every other write `DispatchClient` sends.
 */
export const WRITE_ROUTES: readonly WriteRoute[] = [
  { method: "POST", pattern: "/api/v1/issues", commands: ["issue"] },
  { method: "PATCH", pattern: "/api/v1/issues/{key}", commands: ["issue-update"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/status-change", commands: ["issue-update"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/claim", commands: ["claim"] },
  { method: "DELETE", pattern: "/api/v1/issues/{key}/claim", commands: ["claim"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/asks", commands: ["ask"] },
  { method: "POST", pattern: "/api/v1/artifacts/{id}/asks", commands: ["ask"] },
  { method: "PATCH", pattern: "/api/v1/asks/{id}", commands: ["edit-ask"] },
  { method: "POST", pattern: "/api/v1/asks/{id}/resolve", commands: ["resolve-ask"] },
  { method: "POST", pattern: "/api/v1/asks/{id}/answer", commands: ["answer"] },
  { method: "PUT", pattern: "/api/v1/asks/{id}/followers/{session}", commands: ["follow"] },
  { method: "DELETE", pattern: "/api/v1/asks/{id}/followers/{session}", commands: ["unfollow"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/comments", commands: ["comment", "suggest"] },
  { method: "POST", pattern: "/api/v1/artifacts/{id}/comments", commands: ["comment", "suggest"] },
  { method: "POST", pattern: "/api/v1/comments/{id}/resolve", commands: ["resolve-comment"] },
  { method: "POST", pattern: "/api/v1/comments/{id}/reopen", commands: ["reopen-comment"] },
  { method: "POST", pattern: "/api/v1/comments/{id}/accept", commands: ["accept-suggestion"] },
  { method: "POST", pattern: "/api/v1/comments/{id}/reject", commands: ["reject-suggestion"] },
  { method: "PUT", pattern: "/api/v1/comments/{id}/followers/{session}", commands: ["follow"] },
  {
    method: "DELETE",
    pattern: "/api/v1/comments/{id}/followers/{session}",
    commands: ["unfollow"],
  },
  // The author's corrections of its own comment and issue message.
  { method: "PATCH", pattern: "/api/v1/comments/{id}", commands: ["edit-comment"] },
  { method: "PUT", pattern: "/api/v2/comments/{id}/body", commands: ["edit-comment"] },
  { method: "DELETE", pattern: "/api/v1/comments/{id}", commands: ["delete-comment"] },
  { method: "PATCH", pattern: "/api/v1/messages/{id}", commands: ["edit-message"] },
  { method: "DELETE", pattern: "/api/v1/messages/{id}", commands: ["delete-message"] },
  // issue-update posts a closing reason there (`issues.ts`).
  {
    method: "POST",
    pattern: "/api/v1/issues/{key}/messages",
    commands: ["message", "issue-update"],
  },
  // A reply, and the reply's pictures.
  { method: "POST", pattern: "/api/v1/messages/{id}/reply", commands: ["message"] },
  { method: "POST", pattern: "/api/v1/agents/{session}/artifacts", commands: ["message"] },
  { method: "POST", pattern: "/api/v1/agents/{session}/messages", commands: ["send-to-agent"] },
  { method: "POST", pattern: "/api/v1/artifacts/{id}/edits", commands: ["doc-edit"] },
  { method: "PATCH", pattern: "/api/v1/artifacts/{id}", commands: ["artifact-rename"] },
  {
    method: "POST",
    pattern: "/api/v1/artifacts/{id}/approval-requests",
    commands: ["request-approval"],
  },
  { method: "POST", pattern: "/api/v1/artifacts/{id}/plan-reviews", commands: ["plan-approve"] },
  {
    method: "POST",
    pattern: "/api/v1/artifacts/{id}/versions/{number}/reviews",
    commands: ["review"],
  },
  { method: "POST", pattern: "/api/v1/issues/{key}/results", commands: ["result"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/results/dry-run", commands: ["result"] },
  { method: "POST", pattern: "/api/v1/results/{id}/retract", commands: ["result"] },
  // A CI job's result of a check of the spec files (`dispatch result --project`).
  { method: "POST", pattern: "/api/v1/projects/{key}/results", commands: ["result"] },
  { method: "POST", pattern: "/api/v1/deploys", commands: ["deploy"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/handoffs/{phase}", commands: ["handoff-write"] },
  // The reasoning nodes: a lens, its findings and risks, a constraint, a node's pointers, its
  // state and its settle, and a pre-mortem document's conversion into a lens.
  { method: "POST", pattern: "/api/v1/issues/{key}/lenses", commands: ["lens"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/nodes/{id}/findings", commands: ["finding"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/risks", commands: ["risk"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/constraints", commands: ["constraint"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/nodes/{id}/pointers", commands: ["pointer"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/nodes/{id}/state", commands: ["state"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/nodes/{id}/settle", commands: ["settle"] },
  {
    method: "POST",
    pattern: "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
    commands: ["premortem-convert"],
  },
  // The first two also carry the pictures of a comment, an ask or a message (`postWithPictures`,
  // command-context.ts).
  { method: "POST", pattern: "/api/v1/issues/{key}/artifacts", commands: ["artifact"] },
  { method: "POST", pattern: "/api/v1/projects/{key}/artifacts", commands: ["artifact"] },
  { method: "DELETE", pattern: "/api/v1/artifacts/{id}", commands: ["artifact-delete"] },
  { method: "POST", pattern: "/api/v1/artifacts/{id}/restores", commands: ["artifact-restore"] },
  { method: "POST", pattern: ROUND_TRIP, commands: ["artifact"] },
  { method: "POST", pattern: "/api/v1/markdown/file-round-trip", commands: ["artifact"] },
  { method: "POST", pattern: "/api/v1/projects", commands: ["project"] },
  {
    method: "PUT",
    pattern: "/api/v1/projects/{key}/proven-sessions",
    commands: ["project-update"],
  },
  {
    method: "DELETE",
    pattern: "/api/v1/projects/{key}/proven-sessions",
    commands: ["project-update"],
  },
  { method: "POST", pattern: "/api/v1/projects/{key}/related", commands: ["related"] },
  { method: "POST", pattern: "/api/v1/projects/{key}/delivery-rank", commands: ["delivery-rank"] },
  {
    method: "POST",
    pattern: "/api/v1/projects/{key}/architecture-sources/sync",
    commands: ["architecture-sync"],
  },
  {
    method: "POST",
    pattern: "/api/v1/projects/{key}/architecture-source/sync",
    commands: ["architecture-sync"],
  },
  {
    method: "POST",
    pattern: "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
    commands: ["architecture-sync"],
  },
  // `dispatch architecture-source --action add` saves a source and `--action remove` takes it off.
  {
    method: "PUT",
    pattern: "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
    commands: ["architecture-source"],
  },
  {
    method: "DELETE",
    pattern: "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
    commands: ["architecture-source"],
  },
  // `dispatch spec-source --action add` names a spec source and `--action remove` takes it off.
  {
    method: "PUT",
    pattern: "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
    commands: ["spec-source"],
  },
  {
    method: "DELETE",
    pattern: "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
    commands: ["spec-source"],
  },
];

/** Each row of {@link WRITE_ROUTES} in its order, with its pattern split at `/` once, here. */
const WRITE_ROUTE_SEGMENTS = WRITE_ROUTES.map((row) => ({ row, segments: row.pattern.split("/") }));

/** The row of {@link WRITE_ROUTES} that `method` on `path` (a route, without its query) matches,
 *  or undefined: each segment of the row's pattern as written, and each `{name}` one segment that
 *  is not empty. */
export function writeRoute(method: string, path: string): WriteRoute | undefined {
  const segments = path.split("/");
  return WRITE_ROUTE_SEGMENTS.find(
    (route) =>
      route.row.method === method &&
      route.segments.length === segments.length &&
      route.segments.every((part, at) =>
        part.startsWith("{") ? segments[at] !== "" : part === segments[at]
      )
  )?.row;
}

/**
 * A write refused before anything was sent, in a session whose AskGate record is live or cannot be
 * read: one `dispatch api` or a command whose spec binds its routes would send
 * (`gatedWriteRefusal`). It exits 1, and its ledger line carries AskGate's mark (`askgate`), as the
 * CLI's own refusal of a gated write carries it, so pi-envoy counts it.
 */
export class ApiGateRefusal extends Error {
  override readonly name = "ApiGateRefusal";

  constructor(
    message: string,
    readonly askgate: { readonly mode: "block"; readonly why: string }
  ) {
    super(message);
  }
}

/**
 * The refusal of a write that `tool` would send in `env`, which AskGate does not review: a write of
 * `dispatch api` (`sendApiCall`), but for {@link ROUND_TRIP}, which `sendApiCall` sends before it
 * reads any session variable or record, or a write of a command whose spec binds its routes
 * (`routeCommand`). Undefined where AskGate reviews no Dispatch write of any session `env` names.
 * Every session id of `SESSION_VARIABLES` that is set is read, host or none: an Oh My Pi session's
 * shell with DISPATCH_HOST emptied still names its session, and every session the refusal ledger
 * can be written for is one whose gate is read. A record that cannot be read counts as live. An id
 * that names no directory refuses the write too, as a usage error that names the variable to unset
 * rather than the value it holds. `instead` ends the refusal with what makes the write in the
 * command's place: `dispatch api` names the command that makes it, or says that none the session
 * may run does, and a command whose spec binds its routes, which is that command, names none. It
 * returns rather than throws, so the throw stays at the call.
 */
export function gatedWriteRefusal(
  tool: string,
  env: Readonly<Record<string, string | undefined>>,
  instead?: () => string
): Error | undefined {
  const gates: AskgateState[] = [];
  for (const variable of SESSION_VARIABLES) {
    const id = env[variable];
    if (id === undefined || id === "") continue;
    let dir: string;
    try {
      dir = sessionDirectory(env, id);
    } catch {
      return new ToolInputError(
        tool,
        [
          `${variable} holds no session id whose AskGate record can be read: an id is 1-128 letters, digits, ".", "_" or "-". Unset ${variable}, or set it to the id of your own session.`,
        ],
        { aboutAFlag: false }
      );
    }
    gates.push(askgateState(dir));
  }
  const broken = gates.find(
    (gate): gate is Extract<AskgateState, { readonly kind: "broken" }> => gate.kind === "broken"
  );
  const gated = gates.some((gate) => gate.kind === "on");
  if (!gated && broken === undefined) return undefined;
  const call = `dispatch ${commandName(tool)}`;
  const then = instead === undefined ? "" : `; ${instead()}`;
  if (gated || broken === undefined) {
    const why = gatedWhy(call);
    return new ApiGateRefusal(`${call} was not called: ${why}${then}`, { mode: "block", why });
  }
  return new ApiGateRefusal(
    `${call} was not called: AskGate's record for this session, ${broken.problem}, so whether AskGate reviews this session's Dispatch writes cannot be told, and ${allowedRequests(call)}${then}`,
    { mode: "block", why: broken.problem }
  );
}

/**
 * Sends `args`, a `dispatch_api` call the contract's schema checked, through `client`, in `env`:
 * a GET of its path through `readRoute`, or its method with its body through `sendRoute`.
 * Answers Dispatch's JSON, printed for `jq` as every command prints it, or any other 2xx's body as
 * `body`, the bytes that came (an attachment, a body that is not JSON, a bodiless 204's none),
 * which its details record by their Content-Type and their count alone.
 *
 * An answer at a cut, under a token that carries one or with `as_of` in the path, leaves fields
 * out, and its body alone does not tell a field left out from a field that does not exist. So a
 * read adds the `Left out at <cut>:` line that every read at a cut prints (`ReadCut.line`) to the
 * result's warnings, which the CLI writes to stderr: stdout stays the body alone. An answer that
 * names no cut adds no warning.
 */
export async function sendApiCall(
  args: ToolArguments,
  env: Readonly<Record<string, string | undefined>>,
  client: DispatchClient
): Promise<DispatchToolResult> {
  const path = stringArg(args, "path");
  const method = optionalString(args, "method") as DispatchApiMethod | undefined;
  // The exact round trip, with no query, writes nothing, so it is sent before any session
  // variable or AskGate record is read (`ROUND_TRIP`).
  if (method !== undefined && !(method === "POST" && path === ROUND_TRIP)) {
    const refusal = gatedWriteRefusal("dispatch_api", env, () => {
      const row = writeRoute(method, path.split("?", 1)[0] ?? "");
      if (row === undefined) return NO_ROW;
      return `make this write with ${row.commands.map((name) => `dispatch ${name}`).join(" or ")}`;
    });
    if (refusal !== undefined) throw refusal;
  }
  const cuts: ReadCut[] = [];
  const answer =
    method === undefined
      ? await client
          .readRoute(path, {
            answeredAt: (cut) => {
              cuts.push(new ReadCut(cut));
            },
            absent: (pointers) => cuts[0]?.absent(pointers),
          })
          .catch((error: unknown) => {
            throw searchNotRun(error);
          })
      : await client.sendRoute(method, path, optionalString(args, "body"));
  const warnings = cuts.map((cut) => cut.line());
  const details = { path, ...defined("method", method) };
  const warned = warnings.length === 0 ? {} : { warnings };
  if ("body" in answer) {
    const { body, type } = answer;
    return {
      text: `the answer's body as it came: ${body.byteLength} bytes (${type ?? "no Content-Type"})`,
      body,
      details: { ...details, ...defined("content_type", type), bytes: body.byteLength },
      ...warned,
    };
  }
  const result = { text: JSON.stringify(answer.payload, null, 2), details, ...warned };
  return method === undefined
    ? result
    : withWriteRecipients(result, answer.payload, { json: true });
}

/**
 * `dispatch api` under a host, as the command table runs it (`executeDispatchTool`); with none,
 * `runDispatchCli` calls `sendApiCall` itself, so the gate sits in the command, under a host and
 * with none. It names no owner, so it runs on the session's context alone.
 */
export async function apiCommand(context: SessionContext): Promise<DispatchToolResult> {
  return await sendApiCall(context.args, context.input.env ?? {}, context.newClient());
}
